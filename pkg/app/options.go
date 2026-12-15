package app

import (
	"net/http"

	"github.com/cybertec-postgresql/pgwatch/v7/pkg/mcp"
	"github.com/cybertec-postgresql/pgwatch/v7/pkg/metrics"
	"github.com/cybertec-postgresql/pgwatch/v7/pkg/sources"
	"github.com/cybertec-postgresql/pgwatch/v7/pkg/ui"
	"github.com/cybertec-postgresql/pgwatch/v7/pkg/webserver"
)

// Option configures the application before it is run.
//
// Experimental: the set of options is still growing.
type Option func(*App)

// WithUI sets the web user interface the application serves. It is forwarded
// to webserver.WithUI and is required unless the UI is disabled with
// --web-disable=ui or --web-disable=all.
func WithUI(p ui.Provider) Option {
	return func(a *App) {
		a.uiProvider = p
	}
}

// WithRoutes registers additional HTTP routes on the web server. The hook is
// forwarded to webserver.WithRoutes, so the routes sit under the same base
// path as the REST API and auth puts them behind the same JWT check.
//
// Experimental: the hook signature may still change.
func WithRoutes(fn func(mux *http.ServeMux, basePath string, auth func(http.HandlerFunc) http.Handler)) Option {
	return func(a *App) {
		a.routes = fn
	}
}

// WithMetrics wraps the metric configuration reader Run creates. Run calls fn
// once, after the schema check and before the web server and the reaper start,
// so they see only the reader fn returns. Delegate every method you do not
// change to the reader you are given. A nil fn does nothing, and the last
// option wins.
//
// Experimental: the hook signature may still change.
func WithMetrics(fn func(metrics.ReaderWriter) metrics.ReaderWriter) Option {
	return func(a *App) {
		a.wrapMetrics = fn
	}
}

// WithSources wraps the source configuration reader Run creates, like
// WithMetrics does for metrics.
//
// Experimental: the hook signature may still change.
func WithSources(fn func(sources.ReaderWriter) sources.ReaderWriter) Option {
	return func(a *App) {
		a.wrapSources = fn
	}
}

// WithAuthenticator replaces the built-in login and token check of the web
// server. It is forwarded to webserver.WithAuthenticator.
//
// Experimental: the interface may still change.
func WithAuthenticator(a webserver.Authenticator) Option {
	return func(app *App) {
		app.auth = a
	}
}

// WithMCPTools adds tools to the read-only MCP endpoint. It is forwarded to
// webserver.WithMCPTools.
//
// Experimental: the MCP endpoint is new.
func WithMCPTools(tools ...mcp.Tool) Option {
	return func(a *App) {
		a.mcpTools = append(a.mcpTools, tools...)
	}
}
