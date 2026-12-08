package webserver_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/cybertec-postgresql/pgwatch/v7/pkg/webserver"
)

// recordingAuth counts calls and denies every guarded request.
type recordingAuth struct {
	mu      sync.Mutex
	logins  int
	wrapped []string
}

func (a *recordingAuth) Login(w http.ResponseWriter, _ *http.Request) {
	a.mu.Lock()
	a.logins++
	a.mu.Unlock()
	_, _ = w.Write([]byte("custom login"))
}

func (a *recordingAuth) Wrap(_ http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		a.wrapped = append(a.wrapped, r.URL.Path)
		a.mu.Unlock()
		http.Error(w, "custom denied", http.StatusTeapot)
	})
}

func serve(t *testing.T, srv *webserver.WebUIServer, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(""))
	rr := httptest.NewRecorder()
	srv.Handler.ServeHTTP(rr, req)
	return rr
}

func TestDefaultAuthenticator(t *testing.T) {
	srv, err := webserver.Init(context.Background(),
		webserver.CmdOpts{WebAddr: "localhost:8091"}, nil, nil, nil, withUI(), webserver.WithAuthenticator(nil))
	assert.NoError(t, err)

	rr := serve(t, srv, http.MethodGet, "/source")
	assert.Equal(t, http.StatusUnauthorized, rr.Code)
	assert.Equal(t, "can not find token in header\n", rr.Body.String())
	assert.NotEmpty(t, login(t, srv, "http://localhost:8091"))
}

func TestWithAuthenticator(t *testing.T) {
	ready := ReadyBool(true)
	auth := &recordingAuth{}
	hook := func(mux *http.ServeMux, basePath string, wrap func(http.HandlerFunc) http.Handler) {
		mux.Handle(basePath+"ext", wrap(func(http.ResponseWriter, *http.Request) {}))
	}
	srv, err := webserver.Init(context.Background(),
		webserver.CmdOpts{WebAddr: "localhost:8092", WebBasePath: "pgwatch"}, nil, nil, &ready,
		withUI(), webserver.WithAuthenticator(auth), webserver.WithRoutes(hook))
	assert.NoError(t, err)

	guarded := []string{"source", "source/x", "test-connect", "metric", "metric/x", "preset", "preset/x", "log", "ext"}
	for _, p := range guarded {
		rr := serve(t, srv, http.MethodGet, "/pgwatch/"+p)
		assert.Equal(t, http.StatusTeapot, rr.Code, p)
	}
	assert.Len(t, auth.wrapped, len(guarded))

	for _, p := range []string{"liveness", "readiness", ""} {
		rr := serve(t, srv, http.MethodGet, "/pgwatch/"+p)
		assert.Equal(t, http.StatusOK, rr.Code, p)
	}
	assert.Len(t, auth.wrapped, len(guarded), "open routes bypass Wrap")

	rr := serve(t, srv, http.MethodPost, "/pgwatch/login")
	assert.Equal(t, "custom login", rr.Body.String())
	assert.Equal(t, 1, auth.logins)
}
