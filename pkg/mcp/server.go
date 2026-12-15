package mcp

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sirupsen/logrus"

	"github.com/cybertec-postgresql/pgwatch/v7/pkg/log"
)

// Tool is a read-only function served to the agent. Call gets the arguments
// already checked against Input and returns the structured answer, which must
// marshal to a JSON object. Return an *Error to answer with a tool error code.
//
// Experimental: the type may still change.
type Tool struct {
	Name, Description string
	Input, Output     *jsonschema.Schema
	Call              func(ctx context.Context, args json.RawMessage) (any, error)
}

// Config configures the handler New returns.
type Config struct {
	Token        string // bearer token; empty turns the route off
	Tools        []Tool
	Instructions string // sent at initialize; Instructions if empty
	Logger       log.Logger
	Version      string // server version reported at initialize
}

// Tool error codes.
const (
	CodeInvalidParameter = "invalid_parameter"
	CodeBusy             = "busy"
	CodeTimeout          = "timeout"
	CodeInternal         = "internal"
)

// Error is a tool error: the call is answered, with IsError set and the code
// and message as content.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

// InvalidParameter returns an invalid_parameter tool error.
func InvalidParameter(format string, args ...any) *Error {
	return &Error{Code: CodeInvalidParameter, Message: fmt.Sprintf(format, args...)}
}

const (
	maxCalls     = 4
	maxBodyBytes = 1 << 20
)

var callDeadline = 8 * time.Second // a variable for tests

// New returns the handler of the MCP route: stateless Streamable HTTP with JSON
// answers, guarded by the bearer token. Without a token it answers 404.
func New(cfg Config) (http.Handler, error) {
	if cfg.Token == "" {
		return http.NotFoundHandler(), nil
	}
	if cfg.Logger == nil {
		cfg.Logger = logrus.StandardLogger()
	}
	if cfg.Instructions == "" {
		cfg.Instructions = Instructions
	}
	srv := sdk.NewServer(
		&sdk.Implementation{Name: "pgwatch", Version: cmpOr(cfg.Version, "unknown")},
		&sdk.ServerOptions{
			Instructions: cfg.Instructions,
			Capabilities: &sdk.ServerCapabilities{Tools: &sdk.ToolCapabilities{}},
		})
	slots := make(chan struct{}, maxCalls)
	for _, t := range cfg.Tools {
		if t.Input == nil || t.Output == nil || t.Call == nil {
			return nil, fmt.Errorf("tool %q: input schema, output schema and call are required", t.Name)
		}
		in, err := t.Input.Resolve(nil)
		if err != nil {
			return nil, fmt.Errorf("tool %q: %w", t.Name, err)
		}
		srv.AddTool(&sdk.Tool{
			Name:         t.Name,
			Description:  t.Description,
			InputSchema:  t.Input,
			OutputSchema: t.Output,
			Annotations:  &sdk.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: new(false)},
		}, (&call{tool: t, input: in, slots: slots, logger: cfg.Logger}).handle)
	}
	h := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return srv },
		&sdk.StreamableHTTPOptions{Stateless: true, JSONResponse: true, MaxRequestBodyBytes: maxBodyBytes})
	return &guard{token: []byte(cfg.Token), next: h, logger: cfg.Logger}, nil
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

type ctxKey struct{}

// guard checks origin and token before the SDK sees the request, and removes
// the CORS headers the web server's middleware has set.
type guard struct {
	token  []byte
	next   http.Handler
	logger log.Logger
}

func (g *guard) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	for k := range w.Header() {
		if strings.HasPrefix(k, "Access-Control-") {
			w.Header().Del(k)
		}
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	if o := r.Header.Get("Origin"); o != "" && !sameOrigin(o, r) {
		g.logger.WithField("remote", r.RemoteAddr).WithField("origin", o).Warning("MCP request from a foreign origin refused")
		http.Error(w, "Forbidden: foreign origin", http.StatusForbidden)
		return
	}
	t, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || subtle.ConstantTimeCompare([]byte(strings.TrimSpace(t)), g.token) != 1 {
		g.logger.WithField("remote", r.RemoteAddr).Warning("MCP request without a valid token refused")
		w.Header().Set("WWW-Authenticate", "Bearer")
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	g.next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, r.RemoteAddr)))
}

// sameOrigin reports whether origin names the host the request was sent to.
// The scheme is not compared, as a TLS-terminating proxy hides it.
func sameOrigin(origin string, r *http.Request) bool {
	u, err := url.Parse(origin)
	return err == nil && u.Host != "" && strings.EqualFold(u.Host, r.Host)
}

// call runs one tool under the shared concurrency limit and the call deadline,
// and writes the log line.
type call struct {
	tool   Tool
	input  *jsonschema.Resolved
	slots  chan struct{}
	logger log.Logger
}

func (c *call) handle(ctx context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
	start := time.Now()
	args := req.Params.Arguments
	if len(args) == 0 || string(args) == "null" {
		args = json.RawMessage("{}")
	}
	l := c.logger.WithField("tool", c.tool.Name).WithFields(logFields(args))
	if req.Extra != nil && req.Extra.Header != nil {
		l = l.WithField("client", clientName(req))
	}
	if ra, ok := ctx.Value(ctxKey{}).(string); ok {
		l = l.WithField("remote", ra)
	}

	ans, err := c.run(ctx, args)
	res := &sdk.CallToolResult{}
	var size int
	if err == nil {
		b, _ := json.Marshal(ans)
		size = len(b)
		res.StructuredContent = json.RawMessage(b)
		res.Content = []sdk.Content{&sdk.TextContent{Text: string(b)}}
	} else {
		te, ok := errors.AsType[*Error](err)
		if !ok {
			l = l.WithError(err)
			te = &Error{Code: CodeInternal, Message: "reading the measurements failed; see the pgwatch log"}
		}
		b, _ := json.Marshal(te)
		res.IsError = true
		res.Content = []sdk.Content{&sdk.TextContent{Text: string(b)}}
		l = l.WithField("outcome", te.Code)
	}
	l = l.WithField("duration", time.Since(start).Round(time.Millisecond)).WithField("size", size)
	if err == nil {
		l.WithField("outcome", "ok").Info("MCP tool call")
	} else {
		l.Warning("MCP tool call")
	}
	return res, nil
}

func (c *call) run(ctx context.Context, args json.RawMessage) (any, error) {
	var inst any
	if err := json.Unmarshal(args, &inst); err != nil {
		return nil, InvalidParameter("arguments are not valid JSON")
	}
	if err := c.input.Validate(inst); err != nil {
		return nil, InvalidParameter("%v", err)
	}
	select {
	case c.slots <- struct{}{}:
		defer func() { <-c.slots }()
	default:
		return nil, &Error{Code: CodeBusy, Message: "four calls are already running; retry when one has answered"}
	}
	ctx, cancel := context.WithTimeout(ctx, callDeadline)
	defer cancel()
	ans, err := c.tool.Call(ctx, args)
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return nil, &Error{Code: CodeTimeout, Message: "the call ran over 8 seconds; narrow the time range or ask for fewer sources, metrics or columns"}
	}
	return ans, err
}

func clientName(req *sdk.CallToolRequest) string {
	if req.Session != nil {
		if p := req.Session.InitializeParams(); p != nil && p.ClientInfo != nil && p.ClientInfo.Name != "" {
			return p.ClientInfo.Name
		}
	}
	return req.Extra.Header.Get("User-Agent")
}

// logFields picks what the log line tells of the arguments: sources, metrics
// and time range, never a tag value.
func logFields(args json.RawMessage) logrus.Fields {
	var a struct {
		Source  string          `json:"source"`
		Sources []string        `json:"sources"`
		Metric  string          `json:"metric"`
		Metrics json.RawMessage `json:"metrics"`
		From    string          `json:"from"`
		To      string          `json:"to"`
	}
	f := logrus.Fields{}
	if json.Unmarshal(args, &a) != nil {
		return f
	}
	if a.Source != "" {
		a.Sources = append(a.Sources, a.Source)
	}
	if len(a.Sources) > 0 {
		f["sources"] = strings.Join(a.Sources, ",")
	}
	var ms []struct {
		Metric string `json:"metric"`
	}
	_ = json.Unmarshal(a.Metrics, &ms)
	names := []string{}
	if a.Metric != "" {
		names = append(names, a.Metric)
	}
	for _, m := range ms {
		names = append(names, m.Metric)
	}
	if len(names) > 0 {
		f["metrics"] = strings.Join(names, ",")
	}
	if a.From != "" || a.To != "" {
		f["range"] = a.From + "/" + a.To
	}
	return f
}
