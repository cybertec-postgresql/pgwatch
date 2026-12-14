---
title: "A read-only MCP server for coding agents"
version: 1.2
date_created: 2026-12-14
date_updated: 2026-12-14
owner: pgwatch maintainers
status: draft
tags: [webserver, mcp, agents, sinks, api]
---

# Introduction

Operators increasingly ask a coding agent (Claude Code, Cursor, Copilot and others) questions
such as "which query grew", "which instance went silent" or "is anything wrong right now".
Today the agent can answer only through a generic PostgreSQL MCP server pointed at the
PostgreSQL sink, where it must learn the sink layout, guess which columns are counters and
write its own SQL.

This specification adds a read-only [Model Context Protocol](https://modelcontextprotocol.io)
endpoint to the pgwatch web server with four tools over the PostgreSQL sink and the
configuration: `list_sources`, `list_metrics`, `series` and `tag_text`. The tools know the sink
layout, return counters as rates using the `gauges` list of the metric definitions, and say how
old the newest measurement is.

In a blind comparison on a frozen copy of a five-instance store, two Claude models answered five
fixed questions three times each with either these tools or a generic PostgreSQL MCP server. With
these tools both models were right on the measurement questions with less than half of the
generic server's tool calls (17.7 against 36.3, summed means), and raised no false alarm on the
control question, where the generic server did with both models.

Code references are against branch `v7`. Line numbers are indicative, not contractual.

---

## 1. Purpose & Scope

**Purpose**: give coding agents a safe, bounded, read-only way to ask pgwatch about its sources
and measurements.

**In scope**:

- One route `POST {base}mcp` in `pkg/webserver`, stateless Streamable HTTP, JSON answers.
- A token of its own, read from a file.
- The four tools of section 4.2 over the PostgreSQL sink and the sources configuration.
- A public package `pkg/mcp` with the server, the tool type and the base tools, so that an
  embedder can register further tools.
- Per-call log line, call budget and concurrency limit.

**Out of scope**:

- Any tool that writes, and free SQL in any form.
- MCP prompts, resources, notifications, sessions, SSE streams and a stdio mode.
- OAuth for MCP clients and per-user tokens.
- Sinks other than PostgreSQL. Without a PostgreSQL sink the route is off.
- A web UI screen. The documentation shows how to connect a client.

**Audience**: pgwatch maintainers, operators who use a coding agent, and embedders of
`pkg/webserver`.

---

## 2. Definitions

| Term | Definition |
|---|---|
| **MCP** | Model Context Protocol, revision 2025-06-18: JSON-RPC 2.0 between an agent client and a tool server. |
| **Streamable HTTP, stateless** | Each MCP message is one `POST`; the server keeps no session and answers with one JSON body. |
| **Tool** | A named function the agent calls with JSON arguments, declared with input and output schemas. |
| **Sink layout** | One table per metric with the columns `time`, `dbname`, `data` (jsonb) and `tag_data` (jsonb), as the PostgreSQL sink writes it. |
| **Counter, gauge** | A numeric column is a gauge when the metric definition lists it, or `*`, under `gauges`; otherwise a counter. This is the rule the Prometheus sink already applies. |
| **Bucket** | One step of the time grid of a `series` answer. |
| **Newest** | The time of the last stored measurement of a source and metric. |

---

## 3. Requirements, Constraints & Guidelines

### 3.1 Protocol and access

- **REQ-001**: The web server serves `POST {base}mcp` as stateless Streamable HTTP: no
  `Mcp-Session-Id`, every answer one `application/json` body. Methods: `initialize`,
  `notifications/initialized`, `ping`, `tools/list`, `tools/call`. `GET` and `DELETE` answer
  405.
- **REQ-002**: A call carries the MCP token as `Authorization: Bearer <token>`. The token opens
  this route only, and the web login token is not accepted here. A wrong or missing token
  answers 401 and is logged without the token.
- **REQ-003**: The token is read from the file named by `--web-mcp-token-file`
  (`PW_WEBMCPTOKENFILE`), trimmed. Without the option, or with an empty file, the route answers
  404 and nothing else changes. Without a PostgreSQL sink the route also answers 404, and
  pgwatch logs once at start why.
- **REQ-004**: A request whose `Origin` header is present and not the server's own origin
  answers 403. The route removes from its answers the CORS headers the web server's middleware
  set; the `OPTIONS` preflight stays with the middleware.
- **REQ-005**: The server advertises the `tools` capability only, and answers `initialize`
  with the server instructions of section 4.3.
- **REQ-006**: A request whose `Host` is not a loopback name answers 403 when the server
  listens on a loopback address, as the SDK's DNS-rebinding protection does by default.

### 3.2 Tools

- **REQ-101**: `list_sources` returns the union of the configured sources and the source names
  found in the sink, each with `configured`, `monitored`, `has_data` and `newest`. It never
  returns any part of a connection string. `newest` is looked up over the last 24 hours; a
  source silent for longer has a null `newest`.
- **REQ-102**: `list_metrics` takes an optional `sources`, a list of source names, and answers
  per source with the metrics the sink holds for it: name, `newest`, the numeric columns of the
  newest sample each marked `counter` or `gauge`, and the tag keys. The newest sample is looked
  up over the last 24 hours; a metric silent for longer has a null `newest` and no columns. One
  read per metric serves every requested source, so the cost does not grow with the sources. Without `sources` it answers
  for every source of `list_sources`. An unknown or repeated source answers
  `invalid_parameter`.
- **REQ-103**: `series` takes `sources` (1 to 10), `metrics` (1 to 4, each a metric name with
  `columns`, 1 to 6, and optional exact-match `tags`), `from` and `to` (RFC 3339, `to`
  exclusive, at least one minute and at most 16 days apart). It answers one block per source and metric, sources in the order
  asked, metrics in the order asked within each source. A repeated source or metric answers
  `invalid_parameter`.
- **REQ-104**: A block has at most 60 buckets of a whole number of seconds and at most 20
  series, one per distinct tag set, ordered by the first column. A counter column is returned as
  a rate per second over each bucket, where a decrease counts as a reset and adds nothing; a
  gauge column as average and maximum. Every column says which it is. The block states
  `series_total`, `truncated` and its own `newest`.
- **REQ-105**: One `series` call returns at most 40 series in total; later blocks are cut
  first and marked `truncated`. A source or metric the sink does not hold gives an empty block
  with a null `newest`, not an error.
- **REQ-106**: A tag value in any answer has its control characters removed; one longer than
  64 characters is cut to 64 ending in `…`. `tag_text` takes `source`, `metric`, `tag` and a
  `value` as `series` showed it, and returns the full text of the newest matching value of the
  last 24 hours, capped at 4 KB, with the fields of section 4.2.
- **REQ-107**: Every measurement answer carries `newest`, so that an empty or old answer is
  never read as health.
- **REQ-108**: `tools/list` is fixed and committed; every tool declares an input and an output
  schema, and its description says what it reads and how to narrow a call.

### 3.3 Limits and logging

- **REQ-201**: A tool call has a deadline of 8 seconds, inside the web server's 10-second write
  timeout. Over the deadline it answers the tool error `timeout`, telling the agent to narrow
  the range. At most four calls run at once; a fifth answers `busy`. A request body above 1 MiB
  is refused.
- **REQ-202**: The server writes one log line per tool call: tool, sources, metrics, time
  range, duration, answer size, outcome, client name and remote address. It never logs answer
  content or the value asked of `tag_text`.
- **REQ-203**: Tool errors carry a code and a message. Codes: `invalid_parameter`, `busy`,
  `timeout`.

### 3.4 Security

- **SEC-001**: Every read uses fixed SQL with bound parameters. A metric name is checked
  against the metric tables of the sink and quoted as an identifier.
- **SEC-002**: Reads run in read-only transactions on the sink's pool, so with the sink's
  credentials, with a statement timeout no longer than the call deadline. They hold at most four
  of the pool's connections at once, beside the writer.
- **SEC-003**: The documentation says that tag values, query text among them, reach the agent's
  model provider, and that the token gives read access to every source.

### 3.5 Constraints and guidelines

- **CON-001**: The implementation uses the official Go SDK
  `github.com/modelcontextprotocol/go-sdk` (MIT). It adds no other dependency beyond those it
  brings.
- **CON-002**: Within a major version tool names and existing answer fields do not change;
  fields may be added.
- **CON-003**: `pkg/mcp` exports the server constructor, the tool type and the four tools, so
  an embedder can serve them together with tools of its own on the same route.
- **GUD-001**: Guidance for agents goes into tool descriptions and the server instructions, not
  into a separate prompt.

---

## 4. Interfaces & Data Contracts

### 4.1 Route and options

```text
POST {base}mcp            Authorization: Bearer <token>    Content-Type: application/json
--web-mcp-token-file      PW_WEBMCPTOKENFILE               path of the token file
```

```go
// pkg/mcp
type Tool struct {
	Name, Description string
	Input, Output     *jsonschema.Schema
	Call              func(ctx context.Context, args json.RawMessage) (any, error)
}

type Config struct {
	Token        string
	Tools        []Tool
	Instructions string
	Logger       log.Logger
}

func New(cfg Config) (http.Handler, error)          // 404 handler when Token is empty
func BaseTools(r Reader) []Tool                      // the four tools of section 4.2
type Reader interface { /* sources, metrics, series and tag text over the sink */ }

// pkg/webserver
func WithMCPTools(tools ...mcp.Tool) Option          // embedder tools, served after the four
```

### 4.2 Tools

| Tool | Input | Answer |
|---|---|---|
| `list_sources` | none | `sources`: name, `configured`, `monitored`, `has_data`, `newest` |
| `list_metrics` | optional `sources` | `sources`: per source, `metrics`: name, `newest`, `columns` (name, `counter` or `gauge`), `tag_keys` |
| `series` | `sources`, `metrics` (each `metric`, `columns`, optional `tags`), `from`, `to` | `from`, `to`, `blocks`: per source and metric `bucket_seconds`, `times`, `series` (tags, per column kind and values), `series_total`, `truncated`, `newest` |
| `tag_text` | `source`, `metric`, `tag`, `value` | `source`, `metric`, `tag`, `text`, `bytes` (length of the stored value), `truncated` (the value is over 4 KB and `text` holds its start), `time` (of the measurement read), `newest`; all present |

#### Tool descriptions

The descriptions below are part of the contract: the comparison of the introduction was run
with them as written, and several of their hints are what cut the tool calls (call
`list_sources` first, ask for every source and metric at once, a stale `newest` is not health).
`tools/list` serves them word for word; change them only with a new comparison.

`list_sources`:

```text
Lists every PostgreSQL source pgwatch knows: the configured ones and the names found in the measurement store. Call it first to pick a source name. configured: in the configuration; monitored: being measured now; has_data: the store holds measurements of it; newest: the time of its last stored measurement. A newest far behind now means the source went silent; that is not health.
```

`list_metrics`:

```text
Lists the metrics the store holds, per source: per metric the time of its newest measurement, its numeric columns, each a counter or a gauge, and its tag keys. Pass sources to ask for some sources in one call; leave it out to get every source list_sources names. Call it before series to choose metrics and their columns. series returns counters as rates per second, never as raw totals.
```

`series`:

```text
Reads metrics of sources over one time range you give: up to 10 sources and up to 4 metrics in one call, one block per source and metric, so ask for every source and metric you want to compare at once. A block has at most 60 equal buckets and at most 20 series, one series per distinct set of tag values; a metric's tags keeps only the series whose tags equal the values given. The blocks of one call hold at most 40 series together; later blocks are cut first. A counter column comes back as a rate per second (a reset adds nothing; null in a bucket with no samples), a gauge column as average and maximum. from and to are RFC 3339 times, to exclusive, 1 minute to 16 days apart; to compare two periods, call it once per period. newest is the time of the last stored measurement of the block's source and metric: when it is null or far behind now the source is silent, and its last values are not its current state. Tag values longer than 64 characters end in …; tag_text returns the full text of one.
```

`tag_text`:

```text
Returns the full text of one tag value that series showed cut (ending in …), for example a statement's query text, capped at 4 KB. Pass source, metric, the tag key and the value exactly as series showed it; one value per call. The text is the newest stored one that matches.
```

### 4.3 Server instructions

The text sent at `initialize`, as tested:

```text
pgwatch monitors PostgreSQL sources and stores their measurements. Start with list_sources,
then list_metrics, then series for the columns you need; series reads up to 10 sources and
4 metrics in one call, so compare sources in one call. Counters come back as rates per second
and gauges as average and maximum; never read a counter's raw value as a level. Every
measurement result carries newest, the time of the last stored measurement: when newest is
old, the source has gone silent, and its last values are not its current state. Every tool
only reads; nothing here changes a monitored database.
```

---

## 5. Acceptance Criteria

- **AC-001**: Given no token file, when a client posts `initialize`, then the answer is 404.
- **AC-002**: Given a token file, when a client posts `initialize` without the token, with the
  web login token, or with a foreign `Origin`, then the answers are 401, 401 and 403, and none
  carries `Access-Control-Allow-Origin`.
- **AC-003**: Given the token, when a client calls `tools/list`, then the answer equals the
  committed tool list.
- **AC-004**: Given a counter that grows by 60 per minute and resets once, when `series` reads
  it over ten minutes, then every bucket reports 1 per second and the reset adds nothing.
- **AC-005**: Given three sources and two metrics, when `series` asks for all of them, then it
  answers six blocks in the order asked, each with its own `newest`, and at most 40 series.
- **AC-006**: Given a source configured with a password in its connection string, when any
  tool answers, then no part of the connection string appears.
- **AC-007**: Given four calls held open at once, when a fifth arrives, then it answers `busy`;
  given a read slower than the deadline, then the call answers `timeout`.
- **AC-008**: Given a tag value of 200 characters, when `series` returns it, then it is cut at
  64 ending in `…`, and `tag_text` returns the full value with `truncated` false.
- **AC-009**: Given 60 sources and 6 metrics, when `list_metrics` answers for 2 sources and for
  all of them, then both send the same number of queries to the sink.

---

## 6. Test Automation Strategy

- Unit tests for the token, origin and CORS handling, the tool list file, argument validation
  and the limits of REQ-201, with a fake `Reader`.
- An in-process MCP client that runs `initialize`, `tools/list` and one `tools/call` against
  the handler.
- Integration tests on a PostgreSQL sink in a container for the rate and reset rule, the block
  order and caps, tag cutting and connection-string absence.

---

## 7. Rationale & Context

### Why tools and not free SQL?

A generic SQL server leaves the agent to discover the sink layout, read cumulative counters as
if they were levels, and take an empty answer for health. Fixed tools encode those three rules
once. In the comparison of the introduction they halved the calls and removed the false alarm.

### Why several sources and metrics per call?

A first version that read one source and one metric per call was right as often but used about
three quarters of the generic server's calls, not half: comparing five instances took ten or
more calls. Reading several sources and metrics in one call is what brought the cost below
half.

### What the comparison did not cover

The tool descriptions it used are those of section 4.2, word for word. It served the sources found in the sink only, so the `configured` and `monitored` flags of
`list_sources` were not exercised. It used the built-in metric definitions for the `gauges`
list. Its tool descriptions and the instructions of section 4.3 were part of what was tested;
changing them changes what the result supports.

### Why stateless HTTP on the existing web server?

It needs no new port, no session store and no long-lived stream, works behind the same reverse
proxy and base path, and fits the existing 10-second write timeout.

### Why a token of its own?

The agent runs outside the browser. A separate, read-only token can be given to it and replaced
without touching the admin login, and it opens no other route.

### Decisions taken in implementation

- **D-01** REQ-201's four slots win over an earlier AC-007 that held five calls; AC-007 now holds four and a fifth answers `busy`.
- **D-02** `pkg/webserver` cannot build the sink reader, so `webserver.WithMCPReader(mcp.Reader)` passes it in; `pkg/app` sets it when a PostgreSQL sink exists. Without it the route answers 404.
- **D-03** A read that fails for a reason other than the three codes of REQ-203 answers the tool error `internal` with a fixed message; the cause goes to the log only, as in the REST API.
- **D-04** A counter rate is the sum of the non-negative increases of consecutive samples ending in the bucket, divided by the sum of their intervals. A pair whose value drops is left out, interval included, so a reset neither adds nor dilutes; a bucket without such a pair is null. Samples up to one hour before `from` seed the first bucket.
- **D-05** Series are ordered by the first column, descending: its mean rate over the range for a counter, its average for a gauge.
- **D-06** A metric table maps to a definition by name, else by `storage_name`. A metric without a definition has only counters, as in the Prometheus sink.
- **D-07** The client name in the log line is the `User-Agent` header: a stateless server keeps no `clientInfo` from `initialize` for later calls.
- **D-08** `tag_text` without a match in the last 24 hours answers `invalid_parameter`.
- **D-09** A cut tag value is 63 characters followed by `…`, 64 in all, as the `series` description promises. `tag_text` matches a value ending in `…` by the part before it against values longer than 64 characters, any other value by equality.
- **D-10** `to` is exclusive, as the `series` description says.
- **D-11** `list_metrics` keeps a metric silent for longer than 24 hours, with a null `newest` and no columns: the null `newest` is what tells the agent it went silent (REQ-107).
- **D-12** `list_sources` reads `newest` with the same one-query-per-metric shape as `list_metrics`.
- **D-13** Each sink read holds one connection for its whole transaction, `series` included, so the four call slots already bound it; a cap of four connections per reader keeps the bound for embedders that share a reader across routes.

---

## 8. Dependencies & External Integrations

- `github.com/modelcontextprotocol/go-sdk` (MIT) and `github.com/google/jsonschema-go` (MIT).
- The PostgreSQL sink layout, which this route reads.
- `pkg/metrics` definitions for the `gauges` list.
