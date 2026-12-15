package webserver_test

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"mime"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/gorilla/websocket"
	jsoniter "github.com/json-iterator/go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cybertec-postgresql/pgwatch/v7/internal/testutil"
	"github.com/cybertec-postgresql/pgwatch/v7/pkg/log"
	"github.com/cybertec-postgresql/pgwatch/v7/pkg/metrics"
	"github.com/cybertec-postgresql/pgwatch/v7/pkg/sources"
	"github.com/cybertec-postgresql/pgwatch/v7/pkg/webserver"
)

const openAPIFile = "../../api/openapi.yaml"

var errBoom = errors.New("boom")

// apiCase is one request and the status the server answers with.
type apiCase struct {
	method, path string // path is the template of the description
	url          string // the concrete path
	body         string
	noToken      bool
	notReady     bool
	failRead     bool // the readers fail
	header       map[string]string
	status       int
}

// mcpHeader is what an MCP client sends; the token is the one of newAPIServer.
func mcpHeader(kv ...string) map[string]string {
	h := map[string]string{"Authorization": "Bearer tok", "Content-Type": "application/json",
		"Accept": "application/json, text/event-stream"}
	for i := 0; i+1 < len(kv); i += 2 {
		h[kv[i]] = kv[i+1]
	}
	return h
}

func loadDoc(t *testing.T) *openapi3.T {
	t.Helper()
	doc, err := openapi3.NewLoader().LoadFromFile(openAPIFile)
	require.NoError(t, err)
	require.NoError(t, doc.Validate(context.Background()))
	return doc
}

// apiServer is a server on mock readers; a name selects the answer of a mock.
type apiServer struct {
	*httptest.Server
	ready    atomic.Bool
	failRead atomic.Bool
	token    string
}

func newAPIServer(t *testing.T, yamlSource sources.Source) *apiServer {
	t.Helper()
	ctx := log.WithLogger(context.Background(), log.Init(log.CmdOpts{LogLevel: "error"}))
	a := &apiServer{}
	srcs := sources.Sources{
		{Name: "known", Kind: sources.SourcePostgres, ConnStr: "postgresql://localhost/db", IsEnabled: true,
			Metrics: metrics.MetricIntervals{"db_stats": 60}, MetricsStandby: metrics.MetricIntervals{},
			CustomTags: map[string]string{"env": "test"}},
		yamlSource,
	}
	srw := &testutil.MockSourcesReaderWriter{
		GetSourcesFunc: func() (sources.Sources, error) {
			if a.failRead.Load() {
				return nil, errBoom
			}
			return srcs, nil
		},
		CreateSourceFunc: func(s sources.Source) error {
			return named(s.Name, map[string]error{"exists": sources.ErrSourceExists, "invalid": invalidSource})
		},
		UpdateSourceFunc: func(s sources.Source) error { return named(s.Name, map[string]error{"invalid": invalidSource}) },
		DeleteSourceFunc: func(name string) error { return named(name, nil) },
	}
	mrw := &testutil.MockMetricsReaderWriter{
		GetMetricsFunc: func() (*metrics.Metrics, error) {
			if a.failRead.Load() {
				return nil, errBoom
			}
			return &metrics.Metrics{
				MetricDefs: metrics.MetricDefs{
					"known": {SQLs: metrics.SQLs{11: "select 1", 14: "select 2"}, Gauges: []string{"*"}, Description: "d"},
					"bare":  {SQLs: metrics.SQLs{11: "select 1"}},
					"nosql": {},
				},
				PresetDefs: metrics.PresetDefs{
					"known": {Description: "d", Metrics: metrics.MetricIntervals{"known": 60}},
					"empty": {Description: "d"},
				},
			}, nil
		},
		CreateMetricFunc: func(n string, _ metrics.Metric) error {
			return named(n, map[string]error{"exists": metrics.ErrMetricExists})
		},
		UpdateMetricFunc: func(n string, _ metrics.Metric) error {
			return named(n, map[string]error{"missing": metrics.ErrMetricNotFound})
		},
		DeleteMetricFunc: func(n string) error { return named(n, nil) },
		CreatePresetFunc: func(n string, _ metrics.Preset) error {
			return named(n, map[string]error{"exists": metrics.ErrPresetExists})
		},
		UpdatePresetFunc: func(n string, _ metrics.Preset) error {
			return named(n, map[string]error{"missing": metrics.ErrPresetNotFound})
		},
		DeletePresetFunc: func(n string) error { return named(n, map[string]error{"inuse": metrics.ErrPresetInUse}) },
	}
	a.ready.Store(true)
	srv, err := webserver.Init(ctx,
		webserver.CmdOpts{WebAddr: "127.0.0.1:0", WebUser: "admin", WebPassword: "admin", WebMCPTokenFile: tokenFile(t, "tok")},
		mrw, srw, readyFunc(a.ready.Load), withUI(), webserver.WithMCPReader(nopReader{}))
	require.NoError(t, err)
	a.Server = httptest.NewServer(srv.Handler)
	t.Cleanup(a.Close)

	res, body := a.do(t, apiCase{method: http.MethodPost, url: "/login", noToken: true,
		body: `{"user":"admin","password":"admin"}`})
	require.Equal(t, http.StatusOK, res.StatusCode)
	a.token = string(body)
	return a
}

type readyFunc func() bool

func (f readyFunc) Ready() bool { return f() }

func (a *apiServer) do(t *testing.T, c apiCase) (*http.Response, []byte) {
	t.Helper()
	a.failRead.Store(c.failRead)
	a.ready.Store(!c.notReady)
	req, err := http.NewRequest(c.method, a.URL+c.url, strings.NewReader(c.body))
	require.NoError(t, err)
	if !c.noToken && a.token != "" {
		req.Header.Set("Token", a.token)
	}
	for k, v := range c.header {
		req.Header.Set(k, v)
	}
	res, err := a.Client().Do(req)
	require.NoError(t, err)
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	return res, body
}

// yamlSource reads a source with no custom_metrics from a YAML file.
func yamlSource(t *testing.T) sources.Source {
	t.Helper()
	p := filepath.Join(t.TempDir(), "sources.yaml")
	require.NoError(t, os.WriteFile(p, []byte("- name: from-yaml\n  conn_str: postgresql://localhost/db\n  preset_metrics: basic\n"), 0o600))
	rw, err := sources.NewYAMLSourcesReaderWriter(context.Background(), p)
	require.NoError(t, err)
	srcs, err := rw.GetSources()
	require.NoError(t, err)
	require.Len(t, srcs, 1)
	require.Nil(t, srcs[0].Metrics)
	return srcs[0]
}

func apiCases() []apiCase {
	const (
		src    = `{"Name":"known","Kind":"postgres"}`
		metric = `{"SQLs":{"11":"select 1"}}`
		preset = `{"Description":"d","Metrics":{"known":60}}`
	)
	cs := []apiCase{
		{method: "POST", path: "/login", url: "/login", noToken: true, body: `{"user":"admin","password":"admin"}`, status: 200},
		{method: "POST", path: "/login", url: "/login", noToken: true, body: `{"user":"admin","password":"x"}`, status: 401},
		{method: "POST", path: "/login", url: "/login", noToken: true, body: `not json`, status: 500},

		{method: "GET", path: "/source", url: "/source", status: 200},
		{method: "GET", path: "/source", url: "/source", failRead: true, status: 500},
		{method: "GET", path: "/source", url: "/source", noToken: true, status: 401},
		{method: "POST", path: "/source", url: "/source", body: src, status: 201},
		{method: "POST", path: "/source", url: "/source", body: `{"Name":"boom"}`, status: 500},
		{method: "POST", path: "/source", url: "/source", body: `{"Name":"invalid"}`, status: 400},
		{method: "GET", path: "/source/{name}", url: "/source/known", status: 200},
		{method: "GET", path: "/source/{name}", url: "/source/from-yaml", status: 200},
		{method: "GET", path: "/source/{name}", url: "/source/known", failRead: true, status: 500},
		{method: "PUT", path: "/source/{name}", url: "/source/known", body: src, status: 200},
		{method: "PUT", path: "/source/{name}", url: "/source/known", body: `{"Name":"other"}`, status: 400},
		{method: "PUT", path: "/source/{name}", url: "/source/known", body: `not json`, status: 400},
		{method: "PUT", path: "/source/{name}", url: "/source/invalid", body: `{"Name":"invalid"}`, status: 400},
		{method: "PUT", path: "/source/{name}", url: "/source/boom", body: `{"Name":"boom"}`, status: 500},
		{method: "DELETE", path: "/source/{name}", url: "/source/known", status: 200},
		{method: "DELETE", path: "/source/{name}", url: "/source/missing", status: 200},
		{method: "DELETE", path: "/source/{name}", url: "/source/boom", status: 500},
		{method: "POST", path: "/test-connect", url: "/test-connect", body: "://bad", status: 400},

		{method: "GET", path: "/metric", url: "/metric", status: 200},
		{method: "GET", path: "/metric", url: "/metric", failRead: true, status: 500},
		{method: "POST", path: "/metric", url: "/metric", body: `{"new":` + metric + `}`, status: 201},
		{method: "POST", path: "/metric", url: "/metric", body: `{"boom":` + metric + `}`, status: 500},
		{method: "POST", path: "/metric", url: "/metric", body: `not json`, status: 400},
		{method: "GET", path: "/metric/{name}", url: "/metric/known", status: 200},
		{method: "GET", path: "/metric/{name}", url: "/metric/bare", status: 200},
		{method: "GET", path: "/metric/{name}", url: "/metric/nosql", status: 200},
		{method: "GET", path: "/metric/{name}", url: "/metric/missing", status: 404},
		{method: "GET", path: "/metric/{name}", url: "/metric/known", failRead: true, status: 500},
		{method: "PUT", path: "/metric/{name}", url: "/metric/known", body: metric, status: 200},
		{method: "PUT", path: "/metric/{name}", url: "/metric/known", body: `not json`, status: 400},
		{method: "PUT", path: "/metric/{name}", url: "/metric/boom", body: metric, status: 500},
		{method: "DELETE", path: "/metric/{name}", url: "/metric/known", status: 200},
		{method: "DELETE", path: "/metric/{name}", url: "/metric/boom", status: 500},

		{method: "GET", path: "/preset", url: "/preset", status: 200},
		{method: "GET", path: "/preset", url: "/preset", failRead: true, status: 500},
		{method: "POST", path: "/preset", url: "/preset", body: `{"new":` + preset + `}`, status: 201},
		{method: "POST", path: "/preset", url: "/preset", body: `{"boom":` + preset + `}`, status: 500},
		{method: "POST", path: "/preset", url: "/preset", body: `not json`, status: 400},
		{method: "GET", path: "/preset/{name}", url: "/preset/known", status: 200},
		{method: "GET", path: "/preset/{name}", url: "/preset/empty", status: 200},
		{method: "GET", path: "/preset/{name}", url: "/preset/missing", status: 404},
		{method: "GET", path: "/preset/{name}", url: "/preset/known", failRead: true, status: 500},
		{method: "PUT", path: "/preset/{name}", url: "/preset/known", body: preset, status: 200},
		{method: "PUT", path: "/preset/{name}", url: "/preset/known", body: `not json`, status: 400},
		{method: "PUT", path: "/preset/{name}", url: "/preset/boom", body: preset, status: 500},
		{method: "DELETE", path: "/preset/{name}", url: "/preset/known", status: 200},
		{method: "DELETE", path: "/preset/{name}", url: "/preset/boom", status: 500},

		{method: "GET", path: "/log", url: "/log", status: 400},
		{method: "GET", path: "/liveness", url: "/liveness", noToken: true, status: 200},
		{method: "GET", path: "/readiness", url: "/readiness", noToken: true, status: 200},
		{method: "GET", path: "/readiness", url: "/readiness", noToken: true, notReady: true, status: 503},

		{method: "POST", path: "/mcp", url: "/mcp", noToken: true, header: mcpHeader(), body: mcpInit, status: 200},
		{method: "POST", path: "/mcp", url: "/mcp", noToken: true, header: mcpHeader(), body: `{"jsonrpc":"2.0","method":"notifications/initialized"}`, status: 202},
		{method: "POST", path: "/mcp", url: "/mcp", noToken: true, header: mcpHeader(), body: `not json`, status: 400},
		{method: "POST", path: "/mcp", url: "/mcp", noToken: true, header: mcpHeader("Accept", "application/json"), body: mcpInit, status: 400},
		{method: "POST", path: "/mcp", url: "/mcp", noToken: true, header: mcpHeader("Origin", "https://evil.example"), body: mcpInit, status: 403},
		{method: "POST", path: "/mcp", url: "/mcp", noToken: true, header: mcpHeader("Content-Type", "text/plain"), body: mcpInit, status: 415},
	}
	return append(cs, slices.Collect(maps.Values(sentinelCases()))...)
}

// sentinelCases holds a request that ends in each client error errorAnswer maps.
func sentinelCases() map[error]apiCase {
	return map[error]apiCase{
		webserver.ErrInvalidJSON:  {method: "POST", path: "/source", url: "/source", body: `not json`, status: 400},
		metrics.ErrInvalidMetric:  {method: "POST", path: "/metric", url: "/metric", body: `{}`, status: 400},
		metrics.ErrInvalidPreset:  {method: "POST", path: "/preset", url: "/preset", body: `{}`, status: 400},
		sources.ErrSourceNotFound: {method: "GET", path: "/source/{name}", url: "/source/missing", status: 404},
		metrics.ErrMetricNotFound: {method: "PUT", path: "/metric/{name}", url: "/metric/missing", body: `{"SQLs":{"11":"select 1"}}`, status: 404},
		metrics.ErrPresetNotFound: {method: "PUT", path: "/preset/{name}", url: "/preset/missing", body: `{"Metrics":{"known":60}}`, status: 404},
		sources.ErrSourceExists:   {method: "POST", path: "/source", url: "/source", body: `{"Name":"exists"}`, status: 409},
		metrics.ErrMetricExists:   {method: "POST", path: "/metric", url: "/metric", body: `{"exists":{"SQLs":{"11":"select 1"}}}`, status: 409},
		metrics.ErrPresetExists:   {method: "POST", path: "/preset", url: "/preset", body: `{"exists":{"Metrics":{"known":60}}}`, status: 409},
		metrics.ErrPresetInUse:    {method: "DELETE", path: "/preset/{name}", url: "/preset/inuse", status: 409},
	}
}

// TestOpenAPISentinels fails when errorAnswer maps an error no case provokes,
// so a new client error cannot skip the description.
func TestOpenAPISentinels(t *testing.T) {
	cases := sentinelCases()
	for _, err := range webserver.ClientErrors() {
		if err == webserver.ErrInvalidBody { // a body that cannot be read, not reachable over HTTP
			continue
		}
		assert.Contains(t, cases, err, "no case answers %q", err)
	}
}

// operations lists the (path, method) pairs of the description.
func operations(doc *openapi3.T) map[string]*openapi3.Operation {
	ops := map[string]*openapi3.Operation{}
	for p, item := range doc.Paths.Map() {
		for m, op := range item.Operations() {
			ops[m+" "+p] = op
		}
	}
	return ops
}

// guarded reports whether the operation asks for a token.
func guarded(doc *openapi3.T, op *openapi3.Operation) bool {
	sec := doc.Security
	if op.Security != nil {
		sec = *op.Security
	}
	return len(sec) > 0
}

// checkBody validates a JSON body against the schema and compares the keys it
// carries with the properties the schema declares.
func checkBody(t *testing.T, doc *openapi3.T, schema *openapi3.Schema, body []byte) {
	t.Helper()
	var v any
	require.NoError(t, jsoniter.ConfigFastest.Unmarshal(body, &v), string(body))
	assert.NoError(t, doc.ValidateSchemaJSON(schema, v), string(body))
	checkKeys(t, schema, v)
}

func checkKeys(t *testing.T, schema *openapi3.Schema, v any) {
	t.Helper()
	switch v := v.(type) {
	case []any:
		if schema.Items != nil {
			for _, e := range v {
				checkKeys(t, schema.Items.Value, e)
			}
		}
	case map[string]any:
		if len(schema.Properties) > 0 {
			assert.ElementsMatch(t, slices.Collect(maps.Keys(schema.Properties)), slices.Collect(maps.Keys(v)))
			for k, p := range schema.Properties {
				if e, ok := v[k]; ok {
					checkKeys(t, p.Value, e)
				}
			}
			return
		}
		if schema.AdditionalProperties.Schema != nil {
			for _, e := range v {
				checkKeys(t, schema.AdditionalProperties.Schema.Value, e)
			}
		}
	}
}

// TestOpenAPIDescription runs a request for every operation of the description
// and checks the answer against it.
func TestOpenAPIDescription(t *testing.T) {
	doc := loadDoc(t)
	api := newAPIServer(t, yamlSource(t))
	ops := operations(doc)
	covered := map[string]bool{}

	for _, c := range apiCases() {
		t.Run(c.method+" "+c.url+" "+strconv.Itoa(c.status), func(t *testing.T) {
			op := ops[c.method+" "+c.path]
			require.NotNil(t, op, "the description has no such operation")
			covered[c.method+" "+c.path] = true
			covered[c.method+" "+c.path+" "+strconv.Itoa(c.status)] = true

			res, body := api.do(t, c)
			assert.Equal(t, c.status, res.StatusCode, string(body))
			resp := op.Responses.Status(res.StatusCode)
			require.NotNil(t, resp, "status %d is not described", res.StatusCode)
			content := resp.Value.Content
			if len(content) == 0 {
				assert.Empty(t, body)
				return
			}
			mt, _, err := mime.ParseMediaType(res.Header.Get("Content-Type"))
			require.NoError(t, err)
			assert.Contains(t, content, mt)
			if js := content.Get("application/json"); js != nil {
				checkBody(t, doc, js.Schema.Value, body)
			}
		})
	}

	// 401 is covered by TestOpenAPIAuth; the rest needs a database or a shutdown
	// and the endpoint off is in TestMCPRoute
	skip := []string{"POST /test-connect 200", "GET /liveness 503", "POST /mcp 404"}
	for k, op := range ops {
		if k == "GET /log" { // the websocket is covered below
			continue
		}
		assert.True(t, covered[k], "no request for %s", k)
		for st := range op.Responses.Map() {
			if key := k + " " + st; st != "401" && !slices.Contains(skip, key) {
				assert.True(t, covered[key], "no request answers %s", key)
			}
		}
	}
}

func TestOpenAPIAuth(t *testing.T) {
	doc := loadDoc(t)
	api := newAPIServer(t, yamlSource(t))
	for key, op := range operations(doc) {
		m, p, _ := strings.Cut(key, " ")
		t.Run(key, func(t *testing.T) {
			res, _ := api.do(t, apiCase{method: m, url: strings.ReplaceAll(p, "{name}", "known"), noToken: true, body: "{}"})
			if guarded(doc, op) {
				assert.Equal(t, http.StatusUnauthorized, res.StatusCode)
				assert.NotNil(t, op.Responses.Status(http.StatusUnauthorized), "401 is not described")
			} else if op.Responses.Status(http.StatusUnauthorized) == nil { // login answers 401 for bad credentials
				assert.NotEqual(t, http.StatusUnauthorized, res.StatusCode)
			}
		})
	}
	t.Run("token in the query", func(t *testing.T) {
		res, err := api.Client().Get(api.URL + "/source?Token=" + url.QueryEscape(api.token))
		require.NoError(t, err)
		_ = res.Body.Close()
		assert.Equal(t, http.StatusOK, res.StatusCode)
	})
	t.Run("schemes", func(t *testing.T) {
		for _, name := range []string{"TokenHeader", "TokenQuery"} {
			s := doc.Components.SecuritySchemes[name].Value
			assert.Equal(t, "apiKey", s.Type)
			assert.Equal(t, "Token", s.Name)
		}
	})
}

func TestOpenAPILog(t *testing.T) {
	doc := loadDoc(t)
	api := newAPIServer(t, yamlSource(t))
	op := operations(doc)["GET /log"]
	require.NotNil(t, op)
	for _, st := range []int{http.StatusSwitchingProtocols, http.StatusBadRequest, http.StatusUnauthorized} {
		require.NotNil(t, op.Responses.Status(st), "status %d is not described", st)
	}
	u := "ws" + strings.TrimPrefix(api.URL, "http") + "/log"
	ws, res, err := websocket.DefaultDialer.Dial(u+"?Token="+url.QueryEscape(api.token), nil)
	require.NoError(t, err)
	assert.Equal(t, http.StatusSwitchingProtocols, res.StatusCode)
	assert.NoError(t, ws.Close())

	_, res, err = websocket.DefaultDialer.Dial(u, nil)
	require.Error(t, err)
	assert.Equal(t, http.StatusUnauthorized, res.StatusCode)
}

// registeredRoutes returns the paths Init registers on the mux, read from its source.
func registeredRoutes(t *testing.T) []string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), "webserver.go", nil, 0)
	require.NoError(t, err)
	var routes []string
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || len(call.Args) == 0 || sel.Sel.Name != "Handle" && sel.Sel.Name != "HandleFunc" {
			return true
		}
		if x, ok := sel.X.(*ast.Ident); !ok || x.Name != "mux" {
			return true
		}
		var last string // the route is the last literal: "POST "+s.basePath+"login"
		ast.Inspect(call.Args[0], func(n ast.Node) bool {
			if l, ok := n.(*ast.BasicLit); ok && l.Kind == token.STRING {
				last, _ = strconv.Unquote(l.Value)
			}
			return true
		})
		if last != "" {
			routes = append(routes, "/"+last)
		}
		return true
	})
	return routes
}

// TestOpenAPIRoutes fails when a route is registered without a description, or
// described without a route, and compares the 405 answers with the description.
func TestOpenAPIRoutes(t *testing.T) {
	doc := loadDoc(t)
	api := newAPIServer(t, yamlSource(t))

	routes := registeredRoutes(t)
	require.NotEmpty(t, routes)
	assert.ElementsMatch(t, routes, slices.Collect(maps.Keys(doc.Paths.Map())))

	// login is covered by its own cases; the probes answer any method
	skip := []string{"/login", "/liveness", "/readiness"}
	for _, p := range routes {
		if slices.Contains(skip, p) {
			continue
		}
		for _, m := range []string{"GET", "POST", "PUT", "DELETE", "PATCH"} {
			t.Run(m+" "+p, func(t *testing.T) {
				req, err := http.NewRequest(m, api.URL+strings.ReplaceAll(p, "{name}", "known"), strings.NewReader("{}"))
				require.NoError(t, err)
				req.Header.Set("Token", api.token)
				if p == "/log" { // gets past the upgrade checks, which come before the method check
					req.Header.Set("Connection", "Upgrade")
					req.Header.Set("Upgrade", "websocket")
				}
				res, err := api.Client().Do(req)
				require.NoError(t, err)
				_ = res.Body.Close()
				described := doc.Paths.Find(p).GetOperation(m) != nil
				assert.Equal(t, !described, res.StatusCode == http.StatusMethodNotAllowed, "status %d", res.StatusCode)
			})
		}
	}
}

func TestOpenAPIKinds(t *testing.T) {
	doc := loadDoc(t)
	var want []any
	for _, k := range sources.Kinds {
		want = append(want, string(k))
	}
	want = append(want, "") // a YAML source without kind
	assert.Equal(t, want, doc.Components.Schemas["Source"].Value.Properties["Kind"].Value.Enum)
}

var invalidSource = &sources.ValidationError{Field: "Kind", Message: "invalid kind"}

// named is the answer of a mock: "boom" fails, a name in errs answers its error.
func named(name string, errs map[string]error) error {
	if name == "boom" {
		return errBoom
	}
	return errs[name]
}
