package webserver

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"html/template"
	"io"
	"maps"
	"mime"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/cybertec-postgresql/pgwatch/v7/pkg/db"
	"github.com/cybertec-postgresql/pgwatch/v7/pkg/log"
	"github.com/cybertec-postgresql/pgwatch/v7/pkg/mcp"
	"github.com/cybertec-postgresql/pgwatch/v7/pkg/metrics"
	"github.com/cybertec-postgresql/pgwatch/v7/pkg/sources"
	"github.com/cybertec-postgresql/pgwatch/v7/pkg/ui"
)

type Readier interface {
	Ready() bool
}

type WebUIServer struct {
	CmdOpts
	http.Server
	log.Logger
	ctx                 context.Context
	basePath            string // computed base path with slashes
	indexHTML           []byte // pre-rendered index.html content
	uiProvider          ui.Provider
	corsOrigin          string
	authenticator       Authenticator
	routes              func(mux *http.ServeMux, basePath string, auth func(http.HandlerFunc) http.Handler)
	metricsReaderWriter metrics.ReaderWriter
	sourcesReaderWriter sources.ReaderWriter
	readyChecker        Readier
	mcpReader           mcp.Reader
	mcpTools            []mcp.Tool
}

func Init(ctx context.Context, opts CmdOpts, mrw metrics.ReaderWriter, srw sources.ReaderWriter,
	rc Readier, options ...Option) (_ *WebUIServer, err error) {
	if opts.WebDisable == WebDisableAll {
		return nil, nil
	}
	if opts.WebBasePath, err = normalizeBasePath(opts.WebBasePath); err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	s := &WebUIServer{
		Server: http.Server{
			Addr:           opts.WebAddr,
			ReadTimeout:    10 * time.Second,
			WriteTimeout:   10 * time.Second,
			MaxHeaderBytes: 1 << 20,
		},
		ctx:                 ctx,
		Logger:              log.GetLogger(ctx),
		CmdOpts:             opts,
		metricsReaderWriter: mrw,
		sourcesReaderWriter: srw,
		readyChecker:        rc,
	}

	for _, o := range options {
		o(s)
	}

	// WithCORSOrigin wins over the flag, which wins over the built-in default.
	s.corsOrigin = cmp.Or(s.corsOrigin, opts.WebCORSOrigin, DefaultCORSOrigin)

	auth := s.authenticator
	if auth == nil {
		auth = defaultAuthenticator{s}
	}

	s.basePath = "/" + opts.WebBasePath
	if opts.WebBasePath != "" {
		s.basePath += "/"
	}

	mux.Handle(s.basePath+"source", auth.Wrap(s.handleSources))
	mux.Handle(s.basePath+"source/{name}", auth.Wrap(s.handleSourceItem))
	mux.Handle(s.basePath+"test-connect", auth.Wrap(s.handleTestConnect))
	mux.Handle(s.basePath+"metric", auth.Wrap(s.handleMetrics))
	mux.Handle(s.basePath+"metric/{name}", auth.Wrap(s.handleMetricItem))
	mux.Handle(s.basePath+"preset", auth.Wrap(s.handlePresets))
	mux.Handle(s.basePath+"preset/{name}", auth.Wrap(s.handlePresetItem))
	mux.Handle(s.basePath+"log", auth.Wrap(s.serveWsLog))
	mux.HandleFunc("POST "+s.basePath+"login", auth.Login)
	mux.HandleFunc(s.basePath+"liveness", s.handleLiveness)
	mux.HandleFunc(s.basePath+"readiness", s.handleReadiness)
	mcpHandler, err := s.mcpHandler()
	if err != nil {
		return nil, err
	}
	mux.Handle(s.basePath+"mcp", mcpHandler) // own token, not the JWT

	// Extension routes are registered on their own mux so that a pattern
	// clashing with a built-in one neither panics nor takes over.
	var extMux *http.ServeMux
	if s.routes != nil {
		extMux = http.NewServeMux()
		s.routes(extMux, s.basePath, auth.Wrap)
	}

	if opts.WebDisable != WebDisableUI {
		if s.uiProvider == nil {
			return nil, errors.New("no web UI provider configured: pass webserver.WithUI() or disable the UI with --web-disable=ui")
		}
		if err = s.prepareIndexHTML(); err != nil {
			return nil, err
		}
		mux.HandleFunc(s.basePath, s.handleStatic)
	}

	s.Handler = s.corsMiddleware(s.dispatcher(mux, extMux))

	ln, err := net.Listen("tcp", s.Addr)
	if err != nil {
		return nil, err
	}

	go func() { panic(s.Serve(ln)) }()

	return s, nil
}

// mcpHandler returns the handler of the MCP route, which answers 404 unless
// both a token and a reader are set.
func (s *WebUIServer) mcpHandler() (http.Handler, error) {
	if s.WebMCPTokenFile == "" {
		return http.NotFoundHandler(), nil
	}
	b, err := os.ReadFile(s.WebMCPTokenFile)
	if err != nil {
		return nil, fmt.Errorf("cannot read --web-mcp-token-file: %w", err)
	}
	token := strings.TrimSpace(string(b))
	switch {
	case token == "":
		s.Warning("MCP endpoint is off: the token file is empty")
		return http.NotFoundHandler(), nil
	case s.mcpReader == nil:
		s.Warning("MCP endpoint is off: it needs a PostgreSQL sink")
		return http.NotFoundHandler(), nil
	}
	return mcp.New(mcp.Config{
		Token:  token,
		Tools:  append(mcp.BaseTools(s.mcpReader), s.mcpTools...),
		Logger: s.WithField("component", "mcp"),
	})
}

// normalizeBasePath strips leading and trailing slashes from the base path, so
// "pgwatch", "/pgwatch", "pgwatch/" and "/pgwatch/" all mean the same. An empty
// segment or a character outside the RFC 3986 path set is an error.
func normalizeBasePath(p string) (string, error) {
	base := strings.Trim(p, "/")
	if base == "" {
		return "", nil
	}
	for seg := range strings.SplitSeq(base, "/") {
		if seg == "" {
			return "", fmt.Errorf("invalid --web-base-path %q: empty path segment", p)
		}
		for _, r := range seg {
			if !isPathChar(r) {
				return "", fmt.Errorf("invalid --web-base-path %q: character %q is not allowed in a URL path", p, r)
			}
		}
	}
	return base, nil
}

// isPathChar reports whether r is an RFC 3986 pchar, counting '%' as the start
// of a percent-encoded octet.
func isPathChar(r rune) bool {
	return 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9' ||
		strings.ContainsRune("-._~%!$&'()*+,;=:@", r)
}

// prepareIndexHTML renders the index.html template once at startup
func (s *WebUIServer) prepareIndexHTML() error {
	tmpl, err := template.ParseFS(s.uiProvider.FS(), "index.html")
	if err != nil {
		return err
	}

	// The provider's data comes first so that the server's own keys, notably
	// BasePath, always win.
	data := map[string]any{}
	maps.Copy(data, s.uiProvider.IndexData())
	data["BasePath"] = s.WebBasePath

	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, data); err != nil {
		return err
	}

	s.indexHTML = buf.Bytes()
	return nil
}

// isSPARoute reports whether path is a client-side route of the UI and must
// therefore be answered with index.html. The provider owns the route set; a
// single "*" entry means every path that does not look like a file.
func (s *WebUIServer) isSPARoute(path string) bool {
	routes := s.uiProvider.SPARoutes()
	if len(routes) == 1 && routes[0] == "*" {
		return filepath.Ext(path) == ""
	}
	return slices.Contains(routes, path)
}

const (
	// cacheControlRevalidate makes browsers revalidate on every request, so an
	// upgrade is picked up without a hard refresh.
	cacheControlRevalidate = "no-cache"
	// cacheControlImmutable is for content-hashed files that never change.
	cacheControlImmutable = "public, max-age=31536000, immutable"
)

func (s *WebUIServer) handleStatic(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" {
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}

	// Strip base path if present
	path := strings.TrimPrefix(r.URL.Path, strings.TrimSuffix(s.basePath, "/"))

	if s.isSPARoute(path) { // is index.html
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(s.indexHTML)))
		w.Header().Set("Cache-Control", cacheControlRevalidate)
		_, _ = w.Write(s.indexHTML)
		s.Debug("index.html served")
		return
	}

	path = strings.TrimPrefix(path, "/")
	file, err := s.uiProvider.FS().Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			s.Println("file", path, "not found:", err)
			http.NotFound(w, r)
			return
		}
		s.Println("file", path, "cannot be read:", err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	defer file.Close()

	// Determine content type
	contentType := mime.TypeByExtension(filepath.Ext(path))
	w.Header().Set("Content-Type", contentType)
	if strings.HasPrefix(path, "static/") || strings.HasPrefix(path, "assets/") {
		w.Header().Set("Cache-Control", cacheControlImmutable)
	} else {
		w.Header().Set("Cache-Control", cacheControlRevalidate)
	}

	stat, err := file.Stat()
	if err == nil && stat.Size() > 0 {
		w.Header().Set("Content-Length", fmt.Sprintf("%d", stat.Size()))
	}

	n, _ := io.Copy(w, file)
	s.Debug("file", path, "copied", n, "bytes")
}

func (s *WebUIServer) handleLiveness(w http.ResponseWriter, _ *http.Request) {
	if s.ctx.Err() != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"status": "unavailable"}`))
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"status": "ok"}`))
}

func (s *WebUIServer) handleReadiness(w http.ResponseWriter, _ *http.Request) {
	if s.readyChecker.Ready() {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status": "ok"}`))
		return
	}
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = w.Write([]byte(`{"status": "busy"}`))
}

func (s *WebUIServer) handleTestConnect(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost:
		// test database connection
		p, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err := db.Ping(context.TODO(), string(p)); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
		}
	default:
		w.Header().Set("Allow", "POST")
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
}

// dispatcher routes a request to the built-in mux, falling back to the
// extension mux registered with WithRoutes. Built-in routes always win; the
// extension mux is only consulted where the built-in mux has nothing to offer
// but the catch-all static handler.
func (s *WebUIServer) dispatcher(mux, extMux *http.ServeMux) http.Handler {
	if extMux == nil {
		return mux
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// ServeMux.Handler only matches, it does not populate the request's
		// path values, so serve through the mux itself once it has won.
		if _, pattern := mux.Handler(r); pattern != "" && pattern != s.basePath {
			mux.ServeHTTP(w, r)
			return
		}
		if _, pattern := extMux.Handler(r); pattern != "" {
			extMux.ServeHTTP(w, r)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func (s *WebUIServer) corsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", s.corsOrigin)
		w.Header().Set("Access-Control-Allow-Methods", "POST, GET, OPTIONS, PUT, DELETE")
		w.Header().Set("Access-Control-Allow-Headers", "Accept, Content-Type, Content-Length, Accept-Encoding, X-CSRF-Token, Authorization, token")
		if r.Method == "OPTIONS" {
			w.WriteHeader(http.StatusOK)
			return
		}
		next.ServeHTTP(w, r)
	})
}
