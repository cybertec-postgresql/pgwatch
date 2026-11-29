package webserver

import (
	"errors"
	"net/http"

	"github.com/cybertec-postgresql/pgwatch/v7/pkg/log"
	"github.com/cybertec-postgresql/pgwatch/v7/pkg/metrics"
	"github.com/cybertec-postgresql/pgwatch/v7/pkg/sources"
)

var (
	errInvalidBody = errors.New("invalid request body")
	errInvalidJSON = errors.New("invalid JSON format")
)

// msgStoreError is the body of every 500 answer. The real error goes to the log
// only, so no driver, schema or parser text reaches the client.
const msgStoreError = "configuration store error"

// clientErrors maps the sentinel errors a client can cause to their status.
// The body of the answer is the text of the sentinel, not of the wrapped error.
var clientErrors = []struct {
	err    error
	status int
}{
	{errInvalidBody, http.StatusBadRequest},
	{errInvalidJSON, http.StatusBadRequest},
	{metrics.ErrInvalidMetric, http.StatusBadRequest},
	{metrics.ErrInvalidPreset, http.StatusBadRequest},
	{errPlaceholderInConnStr, http.StatusBadRequest},
	{sources.ErrPasswordChanged, http.StatusBadRequest},
	{sources.ErrNoStoredPassword, http.StatusBadRequest},
	{sources.ErrSourceNotFound, http.StatusNotFound},
	{metrics.ErrMetricNotFound, http.StatusNotFound},
	{metrics.ErrPresetNotFound, http.StatusNotFound},
	{sources.ErrSourceExists, http.StatusConflict},
	{metrics.ErrMetricExists, http.StatusConflict},
	{metrics.ErrPresetExists, http.StatusConflict},
	{metrics.ErrPresetInUse, http.StatusConflict},
}

// errorAnswer returns the status and the body to send for err.
func errorAnswer(err error) (status int, msg string) {
	if vErr, ok := errors.AsType[*sources.ValidationError](err); ok {
		return http.StatusBadRequest, vErr.Message
	}
	for _, ce := range clientErrors {
		if errors.Is(err, ce.err) {
			return ce.status, ce.err.Error()
		}
	}
	return http.StatusInternalServerError, msgStoreError
}

// writeError answers the request with the status and safe message for err and
// logs the full error: at error level for 5xx, at debug level for 4xx.
func (s *WebUIServer) writeError(w http.ResponseWriter, r *http.Request, err error) {
	status, msg := errorAnswer(err)
	logger := s.Logger
	if logger == nil {
		logger = log.GetLogger(r.Context())
	}
	l := logger.WithError(err).WithField("method", r.Method).WithField("path", r.URL.Path).WithField("status", status)
	if status >= http.StatusInternalServerError {
		l.Error("configuration request failed")
	} else {
		l.Debug("configuration request rejected")
	}
	http.Error(w, msg, status)
}
