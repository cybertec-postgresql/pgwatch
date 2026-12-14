---
description: "Task list for the read-only MCP server"
---

# Tasks: Read-only MCP server for coding agents

**Input**: [`spec/design-mcp-server.md`](../design-mcp-server.md)

**Tests**: INCLUDED, as section 6 of the specification asks.

## Format: `[ID] [P?] [Story] Description`

- **[P]**: can run in parallel (different files, no dependencies)
- **[Story]**: US1 protocol and access, US2 tools, US3 wiring and docs

---

## Phase 1: Setup

- [x] T001 Add `github.com/modelcontextprotocol/go-sdk` and `github.com/google/jsonschema-go` to `go.mod` (**CON-001**)

## Phase 2: US1 — protocol and access (`pkg/mcp`)

- [x] T002 [US1] `pkg/mcp/server.go`: `Tool`, `Config`, `New`; 404 without a token; stateless JSON Streamable HTTP handler of the SDK with `tools` capability only and the instructions of 4.3 (**REQ-001**, **REQ-005**, **REQ-006**)
- [x] T003 [US1] Bearer token check in constant time, foreign `Origin` 403, CORS headers removed, 1 MiB body cap (**REQ-002**, **REQ-004**, **REQ-201**)
- [x] T004 [US1] Per-call wrapper: argument check against the input schema, 8 s deadline, four slots, `busy` / `timeout` / `invalid_parameter` tool errors, one log line per call (**REQ-201**, **REQ-202**, **REQ-203**)
- [x] T005 [P] [US1] `pkg/mcp/server_test.go`: token, origin, CORS, method, body limit, busy and timeout with a fake `Reader`; in-process SDK client runs `initialize`, `tools/list`, `tools/call` (AC-001, AC-002, AC-007)

## Phase 3: US2 — the four tools

- [x] T006 [US2] `pkg/mcp/tools.go`: `BaseTools(r Reader)`, schemas and descriptions; argument validation of `series` and `list_metrics` (**REQ-102**, **REQ-103**, **REQ-108**)
- [x] T007 [US2] `pkg/mcp/testdata/tools.json`: committed `tools/list`; golden test (AC-003)
- [x] T008 [US2] `pkg/mcp/sink.go`: `NewSinkReader` over the sink pool, read-only transactions with a statement timeout; metric names checked against the metric tables (**SEC-001**, **SEC-002**)
- [x] T009 [US2] `list_sources` and `list_metrics` over configuration, monitored sources and the sink; gauge rule from metric definitions (**REQ-101**, **REQ-102**)
- [x] T010 [US2] `series`: bucket grid, counter rate with reset rule, gauge avg/max, 20 series per block, 40 per call, block order, `newest` (**REQ-103**…**REQ-105**, **REQ-107**)
- [x] T011 [US2] Tag cutting and `tag_text` (**REQ-106**)
- [x] T012 [P] [US2] `pkg/mcp/sink_integration_test.go` on a container sink: AC-004, AC-005, AC-006, AC-008

## Phase 4: US3 — wiring and docs

- [x] T013 [US3] `--web-mcp-token-file` / `PW_WEBMCPTOKENFILE` in `pkg/webserver/cmdopts.go`; `WithMCPReader` and `WithMCPTools` options; route `{base}mcp` outside the JWT check; 404 and one log line without a PostgreSQL sink (**REQ-003**)
- [x] T014 [US3] `sinks.PostgresWriter.Pool` and `sinks.FindPostgresWriter`; `pkg/app` builds the sink reader and forwards `WithMCPTools`
- [x] T015 [P] [US3] `pkg/webserver` tests: 404 without token, route not behind JWT, embedder tool served after the base four
- [x] T016 [P] [US3] Docs: `docs/howto/connect_coding_agent.md`, `docs/reference/cli_env.md`, `docs/reference/ports.md`, `mkdocs.yml`; data exposure note (**SEC-003**)

## Phase 5: Review of PR #1698

- [x] T017 [US2] Tool descriptions replaced word for word with the tested texts; spec 4.2 states they are part of the contract; `testdata/tools.json` regenerated
- [x] T018 [US2] `tag_text` answers `source`, `metric`, `tag`, `text`, `bytes`, `truncated`, `time`, `newest`, all required; output schema, golden file, tests and spec 4.2 updated
- [x] T019 [US2] `list_metrics` and `list_sources` read the newest sample of every requested source of one metric in one query, bounded to the last 24 hours; `TestSinkReaderLargeFleet` asserts the query count does not grow with the sources (AC-009)
- [x] T020 [US2] `SinkReader` holds at most four sink connections (`MaxConns`); `TestSinkReaderConnCap`; spec SEC-002 and the how-to say reads use the sink's credentials inside read-only transactions

---

## Decisions taken where the specification is silent

- **D-01** AC-007 originally read "five calls held open, a sixth answers busy", against REQ-201's four slots. The REQ wins; AC-007 now reads four and a fifth.
- **D-02** The base tools need a `Reader`, which `pkg/webserver` cannot build itself. `webserver.WithMCPReader(mcp.Reader)` passes it in; `pkg/app` sets it when a PostgreSQL sink exists. Without it the route answers 404.
- **D-03** A read that fails for a reason other than the three codes answers the tool error `internal` with a fixed message; the cause goes to the log only, as the REST API does.
- **D-04** A counter rate is the sum of the non-negative increases of consecutive samples that end in the bucket, divided by the sum of their intervals. A pair whose value drops is left out entirely, interval included, so a reset neither adds nor dilutes. A bucket without such a pair is null. Samples up to one hour before `from` seed the first bucket.
- **D-05** Series are ordered by the first column, descending: its mean rate over the range for a counter, its average for a gauge.
- **D-06** A metric table maps to a definition by name, else by `storage_name`. A metric without a definition has only counters, as in the Prometheus sink.
- **D-07** The client name in the log line is the `User-Agent` header: a stateless server keeps no `clientInfo` from `initialize` for later calls.
- **D-08** `tag_text` without a match in the last 24 hours answers `invalid_parameter`.
- **D-09** A cut tag value is 63 characters followed by `…`, 64 in all, as the tested `series` description says that cut values end in `…`. `tag_text` matches a value ending in `…` by the part before it against values longer than 64 characters, any other value by equality. Overrides the unmarked cut of the first version.
- **D-10** `to` is exclusive, as the tested `series` description says; the first version included a sample at `to`.
- **D-11** `list_metrics` keeps a metric silent for longer than 24 hours, with a null `newest` and no columns, rather than dropping it: a null `newest` is what tells the agent it went silent (REQ-107).
- **D-12** `list_sources` reads `newest` with the same one-query-per-metric shape as `list_metrics`.
- **D-13** Each `SinkReader` call holds one connection for its whole transaction, `series` included, so the four call slots already bound it; `MaxConns` makes the bound hold for embedders that share a reader across routes too.
