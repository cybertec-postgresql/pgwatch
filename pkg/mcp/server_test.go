package mcp

import (
	"context"
	"encoding/json"
	"flag"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	logrustest "github.com/sirupsen/logrus/hooks/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cybertec-postgresql/pgwatch/v7/pkg/log"
)

var update = flag.Bool("update", false, "rewrite testdata/tools.json")

const testToken = "s3cret-mcp-token"

type fakeReader struct {
	series  func(ctx context.Context, q SeriesQuery) (*SeriesAnswer, error)
	gotQ    SeriesQuery
	sources []string
}

func (f *fakeReader) ListSources(context.Context) (*SourcesAnswer, error) {
	return &SourcesAnswer{Sources: []SourceInfo{{Name: "db1", Configured: true, Monitored: true, HasData: true}}}, nil
}

func (f *fakeReader) ListMetrics(_ context.Context, sources []string) (*MetricsAnswer, error) {
	f.sources = sources
	return &MetricsAnswer{Sources: []SourceMetrics{}}, nil
}

func (f *fakeReader) Series(ctx context.Context, q SeriesQuery) (*SeriesAnswer, error) {
	f.gotQ = q
	if f.series != nil {
		return f.series(ctx, q)
	}
	return &SeriesAnswer{From: q.From, To: q.To, Blocks: []Block{}}, nil
}

func (f *fakeReader) TagText(context.Context, TagTextQuery) (*TagTextAnswer, error) {
	return &TagTextAnswer{Text: "full", Time: time.Now()}, nil
}

func newTestServer(t *testing.T, r Reader, extra ...Tool) *httptest.Server {
	t.Helper()
	h, err := New(Config{Token: testToken, Tools: append(BaseTools(r), extra...), Logger: log.NewNoopLogger()})
	require.NoError(t, err)
	// stand-in for the web server's CORS middleware
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "http://localhost:4000")
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	return ts
}

type bearer struct{ token string }

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}

func connect(t *testing.T, url string) *sdk.ClientSession {
	t.Helper()
	c := sdk.NewClient(&sdk.Implementation{Name: "test-agent", Version: "1"}, nil)
	cs, err := c.Connect(t.Context(), &sdk.StreamableClientTransport{
		Endpoint:   url,
		HTTPClient: &http.Client{Transport: bearer{testToken}},
	}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

const initBody = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"curl","version":"1"}}}`

func post(t *testing.T, url, body string, hdr map[string]string) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

func TestNewWithoutToken(t *testing.T) { // AC-001
	h, err := New(Config{Tools: BaseTools(&fakeReader{})})
	require.NoError(t, err)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(initBody)))
	assert.Equal(t, http.StatusNotFound, rec.Code)
}

func TestGuard(t *testing.T) { // AC-002, REQ-001, REQ-201
	ts := newTestServer(t, &fakeReader{})
	for _, tc := range []struct {
		name   string
		hdr    map[string]string
		body   string
		status int
	}{
		{"no token", nil, initBody, http.StatusUnauthorized},
		{"web login token", map[string]string{"Token": testToken}, initBody, http.StatusUnauthorized},
		{"wrong token", map[string]string{"Authorization": "Bearer nope"}, initBody, http.StatusUnauthorized},
		{"foreign origin", map[string]string{"Authorization": "Bearer " + testToken, "Origin": "https://evil.example"}, initBody, http.StatusForbidden},
		{"own origin", map[string]string{"Authorization": "Bearer " + testToken, "Origin": ts.URL}, initBody, http.StatusOK},
		{"token", map[string]string{"Authorization": "Bearer " + testToken}, initBody, http.StatusOK},
		{"body over 1 MiB", map[string]string{"Authorization": "Bearer " + testToken},
			`{"jsonrpc":"2.0","id":1,"method":"ping","params":{"x":"` + strings.Repeat("a", maxBodyBytes) + `"}}`,
			http.StatusRequestEntityTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := post(t, ts.URL, tc.body, tc.hdr)
			assert.Equal(t, tc.status, resp.StatusCode)
			assert.Empty(t, resp.Header.Get("Access-Control-Allow-Origin"))
			assert.Empty(t, resp.Header.Get("Mcp-Session-Id"))
		})
	}

	for _, m := range []string{http.MethodGet, http.MethodDelete} {
		req, _ := http.NewRequestWithContext(t.Context(), m, ts.URL, nil)
		req.Header.Set("Authorization", "Bearer "+testToken)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		_ = resp.Body.Close()
		assert.Equal(t, http.StatusMethodNotAllowed, resp.StatusCode, m)
	}
}

func TestInitialize(t *testing.T) { // REQ-005
	ts := newTestServer(t, &fakeReader{})
	resp := post(t, ts.URL, initBody, map[string]string{"Authorization": "Bearer " + testToken})
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "application/json", resp.Header.Get("Content-Type"))
	var msg struct {
		Result struct {
			Capabilities map[string]any `json:"capabilities"`
			Instructions string         `json:"instructions"`
		} `json:"result"`
	}
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&msg))
	assert.Equal(t, Instructions, msg.Result.Instructions)
	assert.Len(t, msg.Result.Capabilities, 1)
	assert.Contains(t, msg.Result.Capabilities, "tools")
}

func TestToolsList(t *testing.T) { // AC-003, REQ-108
	cs := connect(t, newTestServer(t, &fakeReader{}).URL)
	res, err := cs.ListTools(t.Context(), nil)
	require.NoError(t, err)
	got, err := json.MarshalIndent(res.Tools, "", "  ")
	require.NoError(t, err)
	got = append(got, '\n')
	if *update {
		require.NoError(t, os.WriteFile("testdata/tools.json", got, 0o644))
	}
	want, err := os.ReadFile("testdata/tools.json")
	require.NoError(t, err)
	assert.JSONEq(t, string(want), string(got))
	for _, tool := range res.Tools {
		assert.NotNil(t, tool.InputSchema, tool.Name)
		assert.NotNil(t, tool.OutputSchema, tool.Name)
		assert.True(t, tool.Annotations.ReadOnlyHint, tool.Name)
	}
}

func callTool(t *testing.T, cs *sdk.ClientSession, name string, args any) (*sdk.CallToolResult, *Error) {
	t.Helper()
	res, err := cs.CallTool(t.Context(), &sdk.CallToolParams{Name: name, Arguments: args})
	require.NoError(t, err)
	if !res.IsError {
		return res, nil
	}
	var te Error
	require.NoError(t, json.Unmarshal([]byte(res.Content[0].(*sdk.TextContent).Text), &te))
	return res, &te
}

func TestCallTool(t *testing.T) {
	r := &fakeReader{}
	cs := connect(t, newTestServer(t, r).URL)

	res, te := callTool(t, cs, "list_sources", nil)
	require.Nil(t, te)
	b, _ := json.Marshal(res.StructuredContent)
	assert.JSONEq(t, `{"sources":[{"name":"db1","configured":true,"monitored":true,"has_data":true,"newest":null}]}`, string(b))

	_, te = callTool(t, cs, "list_metrics", map[string]any{"sources": []string{"a", "b"}})
	require.Nil(t, te)
	assert.Equal(t, []string{"a", "b"}, r.sources)

	_, te = callTool(t, cs, "series", map[string]any{
		"sources": []string{"a"}, "from": "2026-12-01T10:00:00.5+01:00", "to": "2026-12-01T10:30:00+01:00",
		"metrics": []any{map[string]any{"metric": "db_stats", "columns": []string{"xact_commit"}}}})
	require.Nil(t, te)
	assert.Equal(t, time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC), r.gotQ.From)
	assert.Equal(t, time.UTC, r.gotQ.To.Location())
}

func TestInvalidParameter(t *testing.T) { // REQ-102, REQ-103, REQ-203
	cs := connect(t, newTestServer(t, &fakeReader{}).URL)
	metric := map[string]any{"metric": "m", "columns": []string{"c"}}
	ok := map[string]any{"sources": []string{"a"}, "metrics": []any{metric},
		"from": "2026-12-01T10:00:00Z", "to": "2026-12-01T11:00:00Z"}
	with := func(k string, v any) map[string]any {
		m := map[string]any{}
		for kk, vv := range ok {
			m[kk] = vv
		}
		m[k] = v
		return m
	}
	for name, tc := range map[string]struct {
		tool string
		args any
	}{
		"repeated source":     {"list_metrics", map[string]any{"sources": []string{"a", "a"}}},
		"unknown argument":    {"list_sources", map[string]any{"x": 1}},
		"too many sources":    {"series", with("sources", []string{"1", "2", "3", "4", "5", "6", "7", "8", "9", "10", "11"})},
		"no metrics":          {"series", with("metrics", []any{})},
		"repeated metric":     {"series", with("metrics", []any{metric, metric})},
		"repeated series src": {"series", with("sources", []string{"a", "a"})},
		"too many columns":    {"series", with("metrics", []any{map[string]any{"metric": "m", "columns": []string{"1", "2", "3", "4", "5", "6", "7"}}})},
		"range too short":     {"series", with("to", "2026-12-01T10:00:30Z")},
		"range too long":      {"series", with("to", "2026-12-18T10:00:00Z")},
		"to before from":      {"series", with("to", "2026-11-30T10:00:00Z")},
		"bad time":            {"series", with("from", "yesterday")},
		"missing tag_text":    {"tag_text", map[string]any{"source": "a"}},
	} {
		t.Run(name, func(t *testing.T) {
			_, te := callTool(t, cs, tc.tool, tc.args)
			require.NotNil(t, te)
			assert.Equal(t, CodeInvalidParameter, te.Code)
		})
	}
}

func TestBusyAndTimeout(t *testing.T) { // AC-007, REQ-201
	release := make(chan struct{})
	var started sync.WaitGroup
	started.Add(maxCalls)
	hold := Tool{
		Name:   "hold",
		Input:  mustSchema(`{"type":"object"}`),
		Output: mustSchema(`{"type":"object"}`),
		Call: func(context.Context, json.RawMessage) (any, error) {
			started.Done()
			<-release
			return map[string]any{}, nil
		},
	}
	cs := connect(t, newTestServer(t, &fakeReader{}, hold).URL)

	var wg sync.WaitGroup
	for range maxCalls {
		wg.Go(func() {
			_, te := callTool(t, cs, "hold", nil)
			assert.Nil(t, te)
		})
	}
	started.Wait()
	_, te := callTool(t, cs, "list_sources", nil)
	require.NotNil(t, te)
	assert.Equal(t, CodeBusy, te.Code)
	close(release)
	wg.Wait()

	callDeadline = 100 * time.Millisecond
	t.Cleanup(func() { callDeadline = 8 * time.Second })
	slow := &fakeReader{series: func(ctx context.Context, _ SeriesQuery) (*SeriesAnswer, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	cs = connect(t, newTestServer(t, slow).URL)
	_, te = callTool(t, cs, "series", map[string]any{"sources": []string{"a"},
		"metrics": []any{map[string]any{"metric": "m", "columns": []string{"c"}}},
		"from":    "2026-12-01T10:00:00Z", "to": "2026-12-01T11:00:00Z"})
	require.NotNil(t, te)
	assert.Equal(t, CodeTimeout, te.Code)
}

func TestNewRejectsIncompleteTool(t *testing.T) {
	_, err := New(Config{Token: "x", Tools: []Tool{{Name: "t"}}})
	assert.Error(t, err)
}

func TestCutTag(t *testing.T) {
	assert.Equal(t, "ab", CutTag("a\x00\nb\u0085"))
	long := strings.Repeat("ä", 200)
	assert.Equal(t, strings.Repeat("ä", MaxTagRunes-1)+"…", CutTag(long))
	exact := strings.Repeat("a", MaxTagRunes)
	assert.Equal(t, exact, CutTag(exact))
}

func TestGrid(t *testing.T) {
	from := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		span      time.Duration
		bucket, n int
	}{
		{time.Minute, 1, 60},
		{10 * time.Minute, 10, 60},
		{61 * time.Second, 2, 31},
		{16 * 24 * time.Hour, 23040, 60},
	} {
		b, n := Grid(from, from.Add(tc.span))
		assert.Equal(t, tc.bucket, b, tc.span)
		assert.Equal(t, tc.n, n, tc.span)
		assert.LessOrEqual(t, n, MaxBuckets)
	}
}

func TestCapBytes(t *testing.T) {
	assert.Equal(t, "ab", capBytes("abä", 3))
	assert.Equal(t, "abä", capBytes("abä", 4))
}

func TestLogLine(t *testing.T) { // REQ-202
	logger, hook := logrustest.NewNullLogger()
	h, err := New(Config{Token: testToken, Tools: BaseTools(&fakeReader{}), Logger: logger})
	require.NoError(t, err)
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	cs := connect(t, ts.URL)
	_, te := callTool(t, cs, "tag_text", map[string]any{"source": "db1", "metric": "m", "tag": "query", "value": "SELECT secret"})
	require.Nil(t, te)

	e := hook.LastEntry()
	require.NotNil(t, e)
	assert.Equal(t, "tag_text", e.Data["tool"])
	assert.Equal(t, "db1", e.Data["sources"])
	assert.Equal(t, "m", e.Data["metrics"])
	assert.Equal(t, "ok", e.Data["outcome"])
	assert.NotEmpty(t, e.Data["remote"])
	assert.NotEmpty(t, e.Data["client"])
	assert.Contains(t, e.Data, "duration")
	assert.Contains(t, e.Data, "size")
	s, _ := e.String()
	assert.NotContains(t, s, "SELECT secret")
	assert.NotContains(t, s, "full")
}

func TestDescriptionsMatchSpec(t *testing.T) { // spec 4.2: descriptions are part of the contract
	spec, err := os.ReadFile("../../spec/design-mcp-server.md")
	require.NoError(t, err)
	for _, tool := range BaseTools(&fakeReader{}) {
		block := "`" + tool.Name + "`:\n\n```text\n" + tool.Description + "\n```"
		assert.Contains(t, strings.ReplaceAll(string(spec), "\r\n", "\n"), block, tool.Name)
	}
}
