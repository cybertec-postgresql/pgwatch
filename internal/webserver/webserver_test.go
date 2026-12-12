package webserver

import (
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"strings"
	"testing"
	"time"

	"github.com/cybertec-postgresql/pgwatch/v6/internal/metrics"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
)

type mockFS struct {
	OpenFunc func(name string) (fs.File, error)
}

func (m mockFS) Open(name string) (fs.File, error) {
	return m.OpenFunc(name)
}

func TestServer_handleStatic(t *testing.T) {
	tempFile := path.Join(t.TempDir(), "file.ext")
	assert.NoError(t, os.WriteFile(tempFile, []byte(`{"foo": {"bar": 1}}`), 0644))

	indexHTML := []byte(`<!DOCTYPE html><html><head><script>window.__PGWATCH_BASE_PATH__='';</script></head><body>{"foo": {"bar": 1}}</body></html>`)

	// Save original uiFS and restore after test
	origUIFS := uiFS
	defer func() { uiFS = origUIFS }()

	uiFS = mockFS{
		OpenFunc: func(name string) (fs.File, error) {
			switch name {
			case "index.html", "static/file.ext":
				return os.Open(tempFile)
			case "badfile.ext":
				return nil, fs.ErrInvalid
			default:
				return nil, fs.ErrNotExist
			}
		},
	}

	ts := &WebUIServer{
		Logger:    logrus.StandardLogger(),
		indexHTML: indexHTML,
	}

	t.Run("not GET", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodPost, "/static/file.ext", nil)
		w := httptest.NewRecorder()
		ts.handleStatic(w, r)
		resp := w.Result()
		defer resp.Body.Close()
		assert.Equal(t, http.StatusMethodNotAllowed, resp.StatusCode)
		body, _ := io.ReadAll(resp.Body)
		assert.Equal(t, "Method Not Allowed\n", string(body))
	})

	t.Run("some static file", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/static/file.ext", nil)
		w := httptest.NewRecorder()
		ts.handleStatic(w, r)
		resp := w.Result()
		defer resp.Body.Close()
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		body, _ := io.ReadAll(resp.Body)
		var got map[string]metrics.Metric
		assert.NoError(t, json.Unmarshal(body, &got))
		assert.Contains(t, got, "foo")
	})

	t.Run("predefined route", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/metrics", nil)
		w := httptest.NewRecorder()
		ts.handleStatic(w, r)
		resp := w.Result()
		defer resp.Body.Close()
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Equal(t, "text/html; charset=utf-8", resp.Header.Get("Content-Type"))
		body, _ := io.ReadAll(resp.Body)
		bodyStr := string(body)
		assert.Contains(t, bodyStr, "<!DOCTYPE html>")
		assert.Contains(t, bodyStr, "window.__PGWATCH_BASE_PATH__")
	})

	t.Run("file not found", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/static/notfound.ext", nil)
		w := httptest.NewRecorder()
		ts.handleStatic(w, r)
		resp := w.Result()
		defer resp.Body.Close()
		assert.Equal(t, http.StatusNotFound, resp.StatusCode)
		body, _ := io.ReadAll(resp.Body)
		assert.Equal(t, "404 page not found\n", string(body))
	})

	t.Run("file cannot be read", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/badfile.ext", nil)
		w := httptest.NewRecorder()
		ts.handleStatic(w, r)
		resp := w.Result()
		defer resp.Body.Close()
		assert.Equal(t, http.StatusInternalServerError, resp.StatusCode)
	})
}

func TestServer_handleStaticCacheControl(t *testing.T) {
	origUIFS := uiFS
	defer func() { uiFS = origUIFS }()

	tempFile := path.Join(t.TempDir(), "file.ext")
	assert.NoError(t, os.WriteFile(tempFile, []byte("content"), 0644))
	uiFS = mockFS{
		OpenFunc: func(name string) (fs.File, error) {
			switch name {
			case "static/app.js", "assets/index-abc123.js", "favicon.ico":
				return os.Open(tempFile)
			default:
				return nil, fs.ErrNotExist
			}
		},
	}

	const (
		revalidate = "no-cache"
		immutable  = "public, max-age=31536000, immutable"
	)
	tests := []struct {
		name     string
		basePath string
		url      string
		want     string
	}{
		{"SPA route", "/", "/sources", revalidate},
		{"root", "/", "/", revalidate},
		{"static file", "/", "/static/app.js", immutable},
		{"assets file", "/", "/assets/index-abc123.js", immutable},
		{"other root file", "/", "/favicon.ico", revalidate},
		{"SPA route with base path", "/pgwatch/", "/pgwatch/metrics", revalidate},
		{"assets file with base path", "/pgwatch/", "/pgwatch/assets/index-abc123.js", immutable},
		{"other root file with base path", "/pgwatch/", "/pgwatch/favicon.ico", revalidate},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ts := &WebUIServer{
				Logger:    logrus.StandardLogger(),
				basePath:  tt.basePath,
				indexHTML: []byte("<html></html>"),
			}
			w := httptest.NewRecorder()
			ts.handleStatic(w, httptest.NewRequest(http.MethodGet, tt.url, nil))
			resp := w.Result()
			defer resp.Body.Close()
			assert.Equal(t, http.StatusOK, resp.StatusCode)
			assert.Equal(t, tt.want, resp.Header.Get("Cache-Control"))
		})
	}
}

type fakeReadier struct {
	ready bool
	last  time.Time
}

func (f fakeReadier) Ready() bool           { return f.ready }
func (f fakeReadier) LastGather() time.Time { return f.last }

func TestServer_handleReadiness(t *testing.T) {
	const maxAge = 100 * time.Millisecond
	now := time.Now()
	tests := []struct {
		name     string
		maxAge   time.Duration
		ready    bool
		last     time.Time
		wantCode int
		wantBody string
	}{
		{"not ready", 0, false, now, http.StatusServiceUnavailable, `{"status": "busy"}`},
		{"disabled is always ok when ready", 0, true, now.Add(-time.Hour), http.StatusOK, `{"status": "ok"}`},
		{"enabled and fresh", maxAge, true, now, http.StatusOK, `{"status": "ok"}`},
		{"enabled and stale", maxAge, true, now.Add(-time.Hour), http.StatusServiceUnavailable, `{"status": "stale"}`},
		{"enabled before first gather", maxAge, true, time.Time{}, http.StatusOK, `{"status": "ok"}`},
		{"enabled but not ready", maxAge, false, time.Time{}, http.StatusServiceUnavailable, `{"status": "busy"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ts := &WebUIServer{
				Logger:       logrus.StandardLogger(),
				readyChecker: fakeReadier{ready: tt.ready, last: tt.last},
			}
			ts.WebReadinessMaxGatherAge = tt.maxAge
			w := httptest.NewRecorder()
			ts.handleReadiness(w, httptest.NewRequest(http.MethodGet, "/readiness", nil))
			resp := w.Result()
			defer resp.Body.Close()
			assert.Equal(t, tt.wantCode, resp.StatusCode)
			body, _ := io.ReadAll(resp.Body)
			assert.Equal(t, tt.wantBody, string(body))
		})
	}
}

func TestServer_handleTestConnect(t *testing.T) {
	ts := &WebUIServer{
		Logger: logrus.StandardLogger(),
	}

	t.Run("POST", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodPost, "/testconnect", strings.NewReader("bad connection string"))
		w := httptest.NewRecorder()
		ts.handleTestConnect(w, r)
		resp := w.Result()
		defer resp.Body.Close()
		assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
	})

	t.Run("failed reader", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodPost, "/testconnect", &errorReader{})
		w := httptest.NewRecorder()
		ts.handleTestConnect(w, r)
		resp := w.Result()
		defer resp.Body.Close()
		assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
	})

	t.Run("GET", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/testconnect", nil)
		w := httptest.NewRecorder()
		ts.handleTestConnect(w, r)
		resp := w.Result()
		defer resp.Body.Close()
		assert.Equal(t, http.StatusMethodNotAllowed, resp.StatusCode)
		body, _ := io.ReadAll(resp.Body)
		assert.Equal(t, "Method Not Allowed\n", string(body))
	})
}
