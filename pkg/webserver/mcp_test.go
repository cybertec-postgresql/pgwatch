package webserver_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cybertec-postgresql/pgwatch/v7/pkg/mcp"
	"github.com/cybertec-postgresql/pgwatch/v7/pkg/webserver"
)

var mcpSchema = jsonschema.Schema{Type: "object"}

type nopReader struct{ mcp.Reader }

func (nopReader) ListSources(context.Context) (*mcp.SourcesAnswer, error) {
	return &mcp.SourcesAnswer{Sources: []mcp.SourceInfo{}}, nil
}

func tokenFile(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "mcp-token")
	require.NoError(t, os.WriteFile(p, []byte(content), 0o600))
	return p
}

func mcpPost(srv *webserver.WebUIServer, body string, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "http://localhost/pgwatch/mcp", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rr := httptest.NewRecorder()
	srv.Handler.ServeHTTP(rr, req)
	return rr
}

const mcpInit = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`

func TestMCPRoute(t *testing.T) {
	opts := func(file string) webserver.CmdOpts {
		return webserver.CmdOpts{WebAddr: "127.0.0.1:0", WebBasePath: "pgwatch", WebDisable: webserver.WebDisableUI, WebMCPTokenFile: file}
	}
	bearer := map[string]string{"Authorization": "Bearer tok"}

	t.Run("off", func(t *testing.T) { // AC-001, REQ-003
		for name, o := range map[string]webserver.CmdOpts{
			"no token file":    opts(""),
			"empty token file": opts(tokenFile(t, " \n")),
		} {
			srv, err := webserver.Init(context.Background(), o, nil, nil, nil, webserver.WithMCPReader(nopReader{}))
			require.NoError(t, err, name)
			assert.Equal(t, http.StatusNotFound, mcpPost(srv, mcpInit, bearer).Code, name)
		}
		srv, err := webserver.Init(context.Background(), opts(tokenFile(t, "tok")), nil, nil, nil)
		require.NoError(t, err)
		assert.Equal(t, http.StatusNotFound, mcpPost(srv, mcpInit, bearer).Code, "no PostgreSQL sink")
	})

	t.Run("unreadable token file", func(t *testing.T) {
		_, err := webserver.Init(context.Background(), opts(filepath.Join(t.TempDir(), "missing")), nil, nil, nil)
		assert.ErrorContains(t, err, "web-mcp-token-file")
	})

	t.Run("on", func(t *testing.T) { // AC-002, CON-003
		extra := mcp.Tool{
			Name:   "embedder_tool",
			Input:  &mcpSchema,
			Output: &mcpSchema,
			Call:   func(context.Context, json.RawMessage) (any, error) { return map[string]any{}, nil },
		}
		srv, err := webserver.Init(context.Background(), opts(tokenFile(t, "tok\n")), nil, nil, nil,
			webserver.WithMCPReader(nopReader{}), webserver.WithMCPTools(extra))
		require.NoError(t, err)

		rr := mcpPost(srv, mcpInit, bearer)
		assert.Equal(t, http.StatusOK, rr.Code)
		assert.Empty(t, rr.Header().Get("Access-Control-Allow-Origin"))

		for _, hdr := range []map[string]string{nil, {"Token": login(t, srv, "http://localhost/pgwatch")}} {
			rr = mcpPost(srv, mcpInit, hdr)
			assert.Equal(t, http.StatusUnauthorized, rr.Code)
			assert.Empty(t, rr.Header().Get("Access-Control-Allow-Origin"))
		}
		rr = mcpPost(srv, mcpInit, map[string]string{"Authorization": "Bearer tok", "Origin": "https://evil.example"})
		assert.Equal(t, http.StatusForbidden, rr.Code)
		assert.Empty(t, rr.Header().Get("Access-Control-Allow-Origin"))

		rr = mcpPost(srv, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, bearer)
		require.Equal(t, http.StatusOK, rr.Code)
		var list struct {
			Result struct {
				Tools []struct{ Name string } `json:"tools"`
			} `json:"result"`
		}
		require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &list))
		var names []string
		for _, tool := range list.Result.Tools {
			names = append(names, tool.Name)
		}
		assert.ElementsMatch(t, []string{"list_sources", "list_metrics", "series", "tag_text", "embedder_tool"}, names)

		req := httptest.NewRequest(http.MethodOptions, "http://localhost/pgwatch/mcp", nil)
		rr = httptest.NewRecorder()
		srv.Handler.ServeHTTP(rr, req)
		assert.Equal(t, http.StatusOK, rr.Code, "preflight stays with the CORS middleware")
	})
}
