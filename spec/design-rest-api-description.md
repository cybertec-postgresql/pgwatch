---
title: "The REST API has a published description that a test keeps true"
version: 1.0
date_created: 2026-11-29
date_updated: 2026-12-15
owner: pgwatch maintainers
status: implemented
tags: [api, webserver, openapi]
---

# Introduction

The REST API of pgwatch has no machine-readable description. A client author reads
`docs/reference/rest.md`, the handlers, or a recorded answer. The JSON keys are the Go field
names of the structs (`ConnStr`, `IsEnabled`, `SQLs`), because none of them carries a `json` tag, and
nothing in the repository says so in one place or notices when a field is added.

This specification adds an OpenAPI description of the API as it is today and a test that keeps
the description and the handlers equal. It changes no route, key, status or answer, so every
existing client keeps working.

Code references are against branch `v7`.

---

## 1. Purpose & Scope

**Purpose**: a client author or an embedder reads the wire contract from one file that a test
keeps true.

**In scope**: one OpenAPI document in the repository; one test that compares it with the
handlers; the list of path names the REST API reserves; a link from the REST reference page.

**Out of scope**: renaming JSON keys or adding `json` tags (a breaking change); new routes,
fields or statuses; the shape of error answers; authentication; moving the REST routes under a
prefix; the websocket protocol beyond naming the route.

**Audience**: pgwatch maintainers; authors of API clients, generators and consoles; embedders of
`pkg/webserver`.

**Assumptions**: the routes registered in `webserver.Init` are the REST API; the UI handler is
the catch-all registered after them.

---

## 2. Definitions

| Term | Definition |
|---|---|
| **Description** | The OpenAPI 3.1 document of this specification. |
| **Wire name** | The JSON key a client sees. Today it is the Go field name. |
| **Reserved name** | The first path segment of a REST route: `login`, `source`, `test-connect`, `metric`, `preset`, `log`, `liveness`, `readiness`, `mcp`. A UI served by pgwatch should not use one as a client route. |
| **Guarded route** | A route wrapped with `NewEnsureAuth`. |

---

## 3. Requirements, Constraints & Guidelines

- **REQ-001**: The repository contains `api/openapi.yaml`, an OpenAPI 3.1 document. It lives
  outside `internal/`, so a tool that has the module on disk (a module cache, a vendor
  directory) reads it without running pgwatch.
- **REQ-002**: The description covers every route `webserver.Init` registers, with the methods
  each handler accepts, the statuses it answers, the request and response bodies, and the
  security scheme. The table in section 4 is the content to describe.
- **REQ-003**: Wire names are described as served. `sources.Source`, `metrics.Metric` and
  `metrics.Preset` keep their field names as keys; no `json` tag is added.
- **REQ-004**: Maps that can be `null` on the wire are described as nullable. A `Source` read
  from a YAML file with no `custom_metrics` marshals `Metrics` as `null`; one read from the
  configuration database marshals `{}`. A `Source` read from a YAML file with no `kind` has an
  empty `Kind`.
- **REQ-005**: The security schemes are an API key named `Token` in the header and an API key
  named `Token` in the query. Both are accepted by every guarded route; the query form exists
  for the websocket, which cannot set headers in a browser. `mcp` has a bearer token of its own,
  the content of `--web-mcp-token-file`, and is described with that scheme.
- **REQ-006**: The description is written for the empty `--web-base-path`, and says so.
- **REQ-007**: A test in `pkg/webserver` fails when the description and the handlers disagree
  (section 6). A new route, method, field or status cannot reach `v7` without a change to the
  description.
- **REQ-008**: The description names the reserved names in its `info.description`, so that an
  embedder or a UI author learns them from the document.
- **REQ-009**: `docs/reference/rest.md` links to the description and states that the file is
  authoritative where the two differ.
- **CON-001**: No behavior changes for any request.
- **CON-002**: The only new dependency is one test-only OpenAPI library. The binary gains none.
- **GUD-001**: Describe what is, including the oddities (`DELETE` of an unknown name answers
  `200`; `test-connect` takes the connection string as the raw body; the collection `GET`
  answers are JSON served as `text/plain`; `liveness` and `readiness` answer any method and are
  described as `GET`). Where the maintainers decide to change one, the description and the code
  change in one pull request.
- **GUD-002**: Keep the description hand-written. A route table generated from code would be a
  larger change than the test of REQ-007, which already prevents drift.

---

## 4. Interfaces & Data Contracts

### 4.1 Routes

All guarded routes answer `401` with a plain-text message when the token is missing, invalid or
expired. Error answers are plain text. The CORS middleware answers every `OPTIONS` request with
`200` before the mux sees it, so `OPTIONS` is not a method of any route in the description. A
method a handler does not accept answers `405`; that answer is not an operation and is not
described. `login` is registered for `POST` only, so another method falls through to the UI
handler; `liveness` and `readiness` answer any method.

| Route | Methods | Request | Success | Other statuses |
|---|---|---|---|---|
| `login` | `POST` | `{"user","password"}` | `200`, the token as `text/plain` | `401` wrong credentials; `500` body not JSON. Credentials are checked only when the server has a user or a password |
| `source` | `GET`, `POST` | `POST`: a `Source` | `GET` `200` array of `Source`; `POST` `201` | `400` invalid body or source; `409` source exists; `500` |
| `source/{name}` | `GET`, `PUT`, `DELETE` | `PUT`: a `Source` whose `Name` equals `{name}` | `GET` `200` a `Source`; `PUT` `200`; `DELETE` `200` | `404` unknown name on `GET`; `400` invalid body or name mismatch on `PUT`; `500` |
| `test-connect` | `POST` | the connection string as the raw body | `200`, empty | `400` with the connection error |
| `metric` | `GET`, `POST` | `POST`: object of name to `Metric` | `GET` `200` object of name to `Metric`; `POST` `201` | `400` invalid body or empty object; `409` metric exists; `500` |
| `metric/{name}` | `GET`, `PUT`, `DELETE` | `PUT`: a `Metric` | `200` | `404` unknown name on `GET` and `PUT`; `400` invalid body on `PUT`; `500` |
| `preset` | `GET`, `POST` | `POST`: object of name to `Preset` | `GET` `200` object of name to `Preset`; `POST` `201` | `400` invalid body or empty object; `409` preset exists; `500` |
| `preset/{name}` | `GET`, `PUT`, `DELETE` | `PUT`: a `Preset` | `200` | `404` unknown name on `GET` and `PUT`; `400` invalid body on `PUT`; `409` preset in use on `DELETE`; `500` |
| `log` | `GET` | websocket upgrade | `101`, one text frame per log line | `400` not an upgrade request |
| `liveness` | `GET` | none, no token | `200 {"status":"ok"}` | `503 {"status":"unavailable"}` |
| `readiness` | `GET` | none, no token | `200 {"status":"ok"}` | `503 {"status":"busy"}` |
| `mcp` | `POST` | a JSON-RPC 2.0 message, MCP bearer token | `200` the JSON-RPC answer; `202` empty for a notification | `400` malformed message or `Accept`; `401` token; `403` foreign `Origin`; `404` endpoint off; `415` not JSON |

### 4.2 Schemas

| Schema | Wire names and types |
|---|---|
| `Source` | `Name`, `Group`, `ConnStr`, `IncludePattern`, `ExcludePattern`, `PresetMetrics`, `PresetMetricsStandby`: string. `Kind`: one of `postgres`, `postgres-continuous-discovery`, `pgbouncer`, `pgpool`, `patroni`, `prometheus`, or empty. `IsEnabled`, `OnlyIfMaster`: boolean. `Metrics`, `MetricsStandby`: object of metric name to integer seconds, nullable. `CustomTags`: object of string to string, nullable. |
| `Metric` | `SQLs`: object of PostgreSQL version number (as a string key) to SQL text, nullable. `InitSQL`, `NodeStatus`, `StorageName`, `Description`: string. `Gauges`: array of string, nullable. `IsInstanceLevel`: boolean. |
| `Preset` | `Description`: string. `Metrics`: object of metric name to integer seconds, nullable. |

The `Kind` list is `sources.Kinds` (`pkg/sources/types.go`). Objects are closed
(`additionalProperties: false`) so that the test of REQ-007 notices a new field.

---

## 5. Acceptance Criteria

- **AC-001**: `api/openapi.yaml` is a valid OpenAPI 3.1 document.
- **AC-002**: For every `(path, method)` pair in the description, the server does not answer
  `404` or `405` to a well-formed request, and every status the server answers in the test is
  listed for that pair. Every client error `errorAnswer` maps has a request that provokes it, and
  every status the description lists has a request that answers it, except `401` (AC-005) and
  answers that need a database or a shutdown.
- **AC-003**: For every route registered by `Init` whose handler checks the method (all but
  `login`, `liveness` and `readiness`) and each of `GET`, `POST`, `PUT`, `DELETE` and `PATCH`,
  the server answers `405` exactly when the method is not in the description. A route
  registered without a description, or described without a route, fails the test.
- **AC-004**: A response body of `GET source`, `GET source/{name}`, `GET metric`, `GET preset`
  and their item routes validates against its schema and carries exactly the keys the schema
  declares, for a source with maps set and for one read from a YAML file (the nullable maps).
- **AC-005**: A guarded route answers `401` without a token, and answers with a token given
  in the header or in the query.
- **AC-006**: The existing tests of `pkg/webserver` pass unchanged.

---

## 6. Test Automation Strategy

A new `pkg/webserver/openapi_test.go`, next to `routes_test.go`:

1. Load and validate the document with a test-only OpenAPI library
   (`github.com/getkin/kin-openapi`).
2. Start the server with mock sources and metrics readers, sign in, and for every pair of the
   description send requests, assert the status is one the description lists, and validate the
   body against the schema (AC-002, AC-004).
3. Read the routes `Init` registers from the source of `webserver.go`, compare them with the
   paths of the description, and send each of the five methods to every route to compare the
   `405` answers with the description (AC-003). Reading the source keeps `Init` unchanged.
4. Send every operation without a token (AC-005).

No test needs a database: the handlers take readers and writers through interfaces.

---

## 7. Rationale & Context

### Why describe the API as it is, Go names included?

Every client, the bundled UI and every `curl` in the documentation already uses `ConnStr` and
`IsEnabled`. Adding `json` tags that spell them `conn_str` would break all of them for no gain a
client can use. The description that matches the wire is the useful one; a later renaming, if
the maintainers want it, is a new version of the description.

### Why a file and a test, not a generator?

The handlers hand-write their routes and bodies; there is no declarative table to generate from.
A file plus a test that drives the real handlers is the smallest thing that cannot silently
drift, which is the reason a description is worth publishing at all.

### Why does the module path of the file matter?

A tool that generates client types needs the file at a path it can read from the module on
disk. A file inside the module, outside `internal/`, serves that without a release step: the
commit that is pinned carries it.

### Why is the base path not a server variable?

The OpenAPI library the test uses rejects a server variable whose default is empty, and the
default of `--web-base-path` is empty. The server is `/`, and the description says that a base
path prefixes every path.

---

## 8. Dependencies & External Integrations

- `pkg/webserver/webserver.go`, `pkg/webserver/jwt.go`, `pkg/webserver/source.go`,
  `pkg/webserver/metric.go`, `pkg/webserver/wslog.go`, `pkg/sources/types.go`,
  `pkg/metrics/types.go`.
- `docs/reference/rest.md`.
- A test-only OpenAPI library, not linked into the binary.
