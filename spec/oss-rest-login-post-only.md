---
title: "The login path is left to the UI for every method but POST"
version: 1.0
date_created: 2026-11-29
date_updated: 2026-11-29
owner: pgwatch maintainers
status: implemented
tags: [api, webserver, routing]
---

# Introduction

`webserver.Init` registers `login` on the main mux for every method. A `GET` of `/login`
therefore answers `405 only POST method is allowed` and never reaches the UI handler, so a
single-page application cannot put its sign-in screen at `/login`, and a reload of that URL
shows a plain-text error.

This specification registers `login` for `POST` only. It changes no route, key or success
answer, so every existing client keeps working. A larger change that would free every bare path
is described in section 7 as an alternative, with its cost.

Code references are against branch `v7`. Line numbers are indicative, not contractual.

---

## 1. Purpose & Scope

**Purpose**: a UI served by pgwatch can own the path `/login`.

**In scope**: the registration of `login` for `POST` only; a list of the path names the REST API
reserves; a note on the REST reference page.

**Out of scope**: renaming JSON keys; new routes, fields or statuses; the shape of error
answers; authentication; moving the REST routes under a prefix (section 7).

**Audience**: pgwatch maintainers; authors of web UIs served by pgwatch; embedders of
`pkg/webserver`.

**Assumptions**: the routes registered in `webserver.Init` are the REST API; the UI handler is
the catch-all registered after them.

---

## 2. Definitions

| Term | Definition |
|---|---|
| **Reserved name** | The first path segment of a REST route: `login`, `source`, `test-connect`, `metric`, `preset`, `log`, `liveness`, `readiness`. A UI served by pgwatch should not use one as a client route, except `login`. |
| **Client route** | A path the UI answers with `index.html` (`ui.Provider.SPARoutes`). |

---

## 3. Requirements, Constraints & Guidelines

- **REQ-001**: `login` is registered for `POST` only. A request to `login` with any other method
  is answered by the next matching handler: the extension routes, then the UI handler when the
  UI is enabled.
- **REQ-002**: The same holds with `--web-base-path` set.
- **REQ-003**: `docs/reference/rest.md` states that `login` accepts `POST` only.
- **CON-001**: No behavior changes for a valid request to any route. The only changed answer is
  the one for a method other than `POST` on `login`, which was `405` and is now what the UI
  handler answers (REQ-001).
- **CON-002**: `liveness`, `readiness` and the UI handler are registered as they are; probes in
  deployed manifests keep working.
- **GUD-001**: UI authors take the reserved names of section 2 as unavailable for client routes.

---

## 4. Interfaces & Data Contracts

```go
// pkg/webserver/webserver.go, in Init
mux.HandleFunc("POST "+s.basePath+"login", s.handleLogin) // was: mux.HandleFunc(s.basePath+"login", ...)
```

`handleLogin` keeps its `default` branch for callers that use it directly. A `GET` of `/login`
now reaches `handleStatic`, which answers with `index.html` when the provider lists the path (or
lists `"*"`), and `404` otherwise. A `PUT` or `DELETE` reaches `handleStatic` and gets its
`405`, without the `Allow` header the old answer carried. An extension route registered with
`WithRoutes` for `GET login` is now reachable too, because the dispatcher consults the extension
mux whenever the built-in mux has only the catch-all.

---

## 5. Acceptance Criteria

- **AC-001**: With the UI enabled and a provider that lists `"*"`, `GET /login` answers `200`
  with `index.html`. `POST /login` with valid credentials answers `200` with a token, with wrong
  credentials `401`. The same holds with `--web-base-path` set.
- **AC-002**: With a route registered through `WithRoutes` for `GET login`, `GET /login` reaches
  it, and `POST /login` still reaches the built-in handler.
- **AC-003**: The existing tests of `pkg/webserver` pass unchanged.

---

## 6. Test Automation Strategy

Table tests in `pkg/webserver/routes_test.go`, with and without a base path: `TestLoginPostOnly`
(AC-001, AC-002) and `TestLoginGetServesUI` (AC-001). No test needs a database.

---

## 7. Rationale & Context

### Why `POST login` and not a prefix?

The collision that exists today is one path. Registering the handler for the one method it
serves frees it, in a few lines, with no client affected. Every other reserved name belongs to
a REST noun (`source`, `metric`, `preset`) or an operational probe that the bundled UI and its
users do not use as a client route, and GUD-001 tells UI authors which names to avoid.

### The breaking alternative: the REST routes move under a prefix

Moving `login`, `source`, `test-connect`, `metric`, `preset` and `log` under `api/` would free
every bare name, and a UI could use any of them. It is **breaking** for every REST client:
scripts, integrations, the bundled UI (its base URL), the development proxy, the port
reference, and every reverse-proxy rule that routes REST paths separately from the UI.
`liveness` and `readiness` would stay where they are, because deployed health probes use them.

If the maintainers prefer it, the migration path is:

1. One release serves both: `api/<route>` is the documented path; the bare path keeps working
   and answers with a `Deprecation` header and a `Link` to the new one. The bundled UI moves to
   `api/` in the same release.
2. The next major removes the bare paths. A flag that turns them off ahead of time lets an
   operator test the move.

It is not proposed here because the one concrete collision is solved without it.

### Why are the other methods of `login` answered by the UI handler?

That is what "falls through" means for a single-page application: the browser asks for the
page, the page's own code then issues the `POST`. The `405` the old answer carried helped no
client, since no client sends `GET` to a login endpoint on purpose.

---

## 8. Dependencies & External Integrations

- `pkg/webserver/webserver.go`, `pkg/webserver/jwt.go`.
- `docs/reference/rest.md`, `docs/reference/ports.md`.
