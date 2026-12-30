package webserver

import (
	"bytes"
	"context"
	"embed"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/cybertec-postgresql/pgwatch/v6/internal/db"
	"github.com/cybertec-postgresql/pgwatch/v6/internal/log"
	"github.com/cybertec-postgresql/pgwatch/v6/internal/metrics"
	"github.com/cybertec-postgresql/pgwatch/v6/internal/sources"
)

//go:embed build
var buildFS embed.FS

var uiFS fs.FS

func init() {
	uiFS, _ = fs.Sub(buildFS, "build")
}

type Readier interface {
	Ready() bool
	// LastGather reports when a measurement was last stored to a sink. The zero
	// value means no measurement has been stored yet (startup in progress).
	LastGather() time.Time
}

type WebUIServer struct {
	CmdOpts
	http.Server
	log.Logger
	ctx                 context.Context
	basePath            string // computed base path with slashes
	indexHTML           []byte // pre-rendered index.html content
	metricsReaderWriter metrics.ReaderWriter
	sourcesReaderWriter sources.ReaderWriter
	readyChecker        Readier
}

func Init(ctx context.Context, opts CmdOpts, mrw metrics.ReaderWriter, srw sources.ReaderWriter, rc Readier) (_ *WebUIServer, err error) {
	if opts.WebDisable == WebDisableAll {
		return nil, nil
	}
	mux := http.NewServeMux()
	s := &WebUIServer{
		Server: http.Server{
			Addr:           opts.WebAddr,
			ReadTimeout:    10 * time.Second,
			WriteTimeout:   10 * time.Second,
			MaxHeaderBytes: 1 << 20,
			Handler:        corsMiddleware(mux),
		},
		ctx:                 ctx,
		Logger:              log.GetLogger(ctx),
		CmdOpts:             opts,
		metricsReaderWriter: mrw,
		sourcesReaderWriter: srw,
		readyChecker:        rc,
	}

	s.basePath = "/" + opts.WebBasePath
	if opts.WebBasePath != "" {
		s.basePath += "/"
	}

	mux.Handle(s.basePath+"source", NewEnsureAuth(s.handleSources))
	mux.Handle(s.basePath+"source/{name}", NewEnsureAuth(s.handleSourceItem))
	mux.Handle(s.basePath+"test-connect", NewEnsureAuth(s.handleTestConnect))
	mux.Handle(s.basePath+"metric", NewEnsureAuth(s.handleMetrics))
	mux.Handle(s.basePath+"metric/{name}", NewEnsureAuth(s.handleMetricItem))
	mux.Handle(s.basePath+"preset", NewEnsureAuth(s.handlePresets))
	mux.Handle(s.basePath+"preset/{name}", NewEnsureAuth(s.handlePresetItem))
	mux.Handle(s.basePath+"log", NewEnsureAuth(s.serveWsLog))
	mux.HandleFunc(s.basePath+"login", s.handleLogin)
	mux.HandleFunc(s.basePath+"liveness", s.handleLiveness)
	mux.HandleFunc(s.basePath+"readiness", s.handleReadiness)
	if opts.WebDisable != WebDisableUI {
		if err = s.prepareIndexHTML(); err != nil {
			return nil, err
		}
		mux.HandleFunc(s.basePath, s.handleStatic)
	}

	ln, err := net.Listen("tcp", s.Addr)
	if err != nil {
		return nil, err
	}

	go func() { panic(s.Serve(ln)) }()

	return s, nil
}

// prepareIndexHTML renders the index.html template once at startup
func (s *WebUIServer) prepareIndexHTML() error {
	tmpl, err := template.ParseFS(uiFS, "index.html")
	if err != nil {
		return err
	}

	var buf bytes.Buffer
	data := map[string]string{
		"BasePath": s.WebBasePath,
	}
	if err := tmpl.Execute(&buf, data); err != nil {
		return err
	}

	s.indexHTML = buf.Bytes()
	return nil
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

	routes := []string{"/", "/sources", "/metrics", "/presets", "/logs"}
	if slices.Contains(routes, path) { // is index.html
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(s.indexHTML)))
		w.Header().Set("Cache-Control", cacheControlRevalidate)
		_, _ = w.Write(s.indexHTML)
		s.Debug("index.html served")
		return
	}

	path = strings.TrimPrefix(path, "/")
	file, err := uiFS.Open(path)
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
	if !s.readyChecker.Ready() {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"status": "busy"}`))
		return
	}
	// Optional staleness check: when WebReadinessMaxGatherAge is set, report not
	// ready if collection has gone silent while the process stays alive. A zero
	// last-gather time means startup is still in progress, so it is not stale.
	if maxAge := s.WebReadinessMaxGatherAge; maxAge > 0 {
		if last := s.readyChecker.LastGather(); !last.IsZero() && time.Since(last) > maxAge {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"status": "stale"}`))
			return
		}
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"status": "ok"}`))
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

func corsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "http://localhost:4000") //check internal/webui/.env
		w.Header().Set("Access-Control-Allow-Methods", "POST, GET, OPTIONS, PUT, DELETE")
		w.Header().Set("Access-Control-Allow-Headers", "Accept, Content-Type, Content-Length, Accept-Encoding, X-CSRF-Token, Authorization, token")
		if r.Method == "OPTIONS" {
			w.WriteHeader(http.StatusOK)
			return
		}
		next.ServeHTTP(w, r)
	})
}
