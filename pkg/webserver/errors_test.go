package webserver

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sirupsen/logrus"
	logtest "github.com/sirupsen/logrus/hooks/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cybertec-postgresql/pgwatch/v7/internal/testutil"
	"github.com/cybertec-postgresql/pgwatch/v7/pkg/metrics"
	"github.com/cybertec-postgresql/pgwatch/v7/pkg/sources"
)

// errDriver looks like what pgx returns when the config database refuses a write.
var errDriver = errors.New(`ERROR: new row for relation "source" violates check constraint "source_group_check" (SQLSTATE 23514) pgconn`)

// leakMarkers must never appear in an error answer body.
var leakMarkers = []string{"ERROR:", "SQLSTATE", "jsoniter", "pgconn", "constraint"}

func assertNoLeak(t *testing.T, body string) {
	t.Helper()
	for _, m := range leakMarkers {
		assert.NotContains(t, body, m)
	}
}

func TestErrorAnswer(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		status int
		body   string
	}{
		{"invalid JSON keeps parser text out", fmt.Errorf("%w: %w", errInvalidJSON, errors.New("jsoniter: readObjectStart")), http.StatusBadRequest, "invalid JSON format"},
		{"body read failure", fmt.Errorf("%w: %w", errInvalidBody, io.ErrUnexpectedEOF), http.StatusBadRequest, "invalid request body"},
		{"empty metric map", metrics.ErrInvalidMetric, http.StatusBadRequest, "invalid metric"},
		{"empty preset map", metrics.ErrInvalidPreset, http.StatusBadRequest, "invalid preset"},
		{"validation error shows its message only", &sources.ValidationError{Field: "Group", Message: `group must match \w+`, Err: errDriver}, http.StatusBadRequest, `group must match \w+`},
		{"source not found", sources.ErrSourceNotFound, http.StatusNotFound, "source not found"},
		{"metric not found", metrics.ErrMetricNotFound, http.StatusNotFound, "metric not found"},
		{"preset not found", metrics.ErrPresetNotFound, http.StatusNotFound, "preset not found"},
		{"source exists", sources.ErrSourceExists, http.StatusConflict, "source already exists"},
		{"metric exists", metrics.ErrMetricExists, http.StatusConflict, "metric already exists"},
		{"preset exists", metrics.ErrPresetExists, http.StatusConflict, "preset already exists"},
		{"preset in use hides driver text", fmt.Errorf("%w: %w", metrics.ErrPresetInUse, errDriver), http.StatusConflict, "preset is used by a source"},
		{"unknown error", errDriver, http.StatusInternalServerError, msgStoreError},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			status, body := errorAnswer(c.err)
			assert.Equal(t, c.status, status)
			assert.Equal(t, c.body, body)
			assertNoLeak(t, body)
		})
	}
}

func TestWriteErrorLogs(t *testing.T) {
	logger, hook := logtest.NewNullLogger()
	logger.SetLevel(logrus.DebugLevel)
	s := &WebUIServer{Logger: logger}

	t.Run("5xx is logged at error level with the original error", func(t *testing.T) {
		hook.Reset()
		w := httptest.NewRecorder()
		s.writeError(w, httptest.NewRequest(http.MethodPost, "/source", nil), errDriver)

		assert.Equal(t, http.StatusInternalServerError, w.Code)
		assert.Equal(t, msgStoreError+"\n", w.Body.String())
		entry := hook.LastEntry()
		require.NotNil(t, entry)
		assert.Equal(t, logrus.ErrorLevel, entry.Level)
		assert.Equal(t, errDriver, entry.Data[logrus.ErrorKey])
		assert.Equal(t, http.MethodPost, entry.Data["method"])
		assert.Equal(t, "/source", entry.Data["path"])
		assert.Equal(t, http.StatusInternalServerError, entry.Data["status"])
	})

	t.Run("4xx is logged at debug level", func(t *testing.T) {
		hook.Reset()
		w := httptest.NewRecorder()
		s.writeError(w, httptest.NewRequest(http.MethodDelete, "/preset/basic", nil), metrics.ErrPresetInUse)

		assert.Equal(t, http.StatusConflict, w.Code)
		entry := hook.LastEntry()
		require.NotNil(t, entry)
		assert.Equal(t, logrus.DebugLevel, entry.Level)
	})

	t.Run("works without a logger on the server", func(t *testing.T) {
		w := httptest.NewRecorder()
		(&WebUIServer{}).writeError(w, httptest.NewRequest(http.MethodGet, "/source", nil), errDriver)
		assert.Equal(t, http.StatusInternalServerError, w.Code)
	})
}

// TestClientMistakesAnswer4xx drives the handlers with bodies a client can get
// wrong and checks that none of them answers 5xx or leaks internal text.
func TestClientMistakesAnswer4xx(t *testing.T) {
	validationErr := &sources.ValidationError{Field: "Group", Message: `group must match \w+`, Err: errDriver}
	srcMock := &testutil.MockSourcesReaderWriter{
		CreateSourceFunc: func(sources.Source) error { return validationErr },
		UpdateSourceFunc: func(sources.Source) error { return validationErr },
	}
	mrMock := &testutil.MockMetricsReaderWriter{
		DeletePresetFunc: func(string) error { return fmt.Errorf("%w: %w", metrics.ErrPresetInUse, errDriver) },
	}
	s := &WebUIServer{sourcesReaderWriter: srcMock, metricsReaderWriter: mrMock}

	item := func(method, path, name, body string) *http.Request {
		r := httptest.NewRequest(method, path+name, strings.NewReader(body))
		r.SetPathValue("name", name)
		return r
	}

	cases := []struct {
		name    string
		handler http.HandlerFunc
		req     *http.Request
		status  int
		body    string
	}{
		{"POST /source not json", s.handleSources, httptest.NewRequest(http.MethodPost, "/source", strings.NewReader("not json")), http.StatusBadRequest, "invalid JSON format"},
		{"POST /metric not json", s.handleMetrics, httptest.NewRequest(http.MethodPost, "/metric", strings.NewReader("not json")), http.StatusBadRequest, "invalid JSON format"},
		{"POST /preset not json", s.handlePresets, httptest.NewRequest(http.MethodPost, "/preset", strings.NewReader("not json")), http.StatusBadRequest, "invalid JSON format"},
		{"POST /metric empty map", s.handleMetrics, httptest.NewRequest(http.MethodPost, "/metric", strings.NewReader("{}")), http.StatusBadRequest, "invalid metric"},
		{"POST /preset empty map", s.handlePresets, httptest.NewRequest(http.MethodPost, "/preset", strings.NewReader("{}")), http.StatusBadRequest, "invalid preset"},
		{"PUT /source/{name} not json", s.handleSourceItem, item(http.MethodPut, "/source/", "db1", "not json"), http.StatusBadRequest, "invalid JSON format"},
		{"PUT /metric/{name} not json", s.handleMetricItem, item(http.MethodPut, "/metric/", "m1", "not json"), http.StatusBadRequest, "invalid JSON format"},
		{"PUT /preset/{name} not json", s.handlePresetItem, item(http.MethodPut, "/preset/", "p1", "not json"), http.StatusBadRequest, "invalid JSON format"},
		{"POST /source refused by the store", s.handleSources, httptest.NewRequest(http.MethodPost, "/source", strings.NewReader(`{"Name":"db1"}`)), http.StatusBadRequest, `group must match \w+`},
		{"PUT /source/{name} refused by the store", s.handleSourceItem, item(http.MethodPut, "/source/", "db1", `{"Name":"db1"}`), http.StatusBadRequest, `group must match \w+`},
		{"DELETE /preset/{name} in use", s.handlePresetItem, item(http.MethodDelete, "/preset/", "basic", ""), http.StatusConflict, "preset is used by a source"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c.handler(w, c.req)
			assert.Equal(t, c.status, w.Code)
			assert.Equal(t, c.body+"\n", w.Body.String())
			assertNoLeak(t, w.Body.String())
		})
	}
}
