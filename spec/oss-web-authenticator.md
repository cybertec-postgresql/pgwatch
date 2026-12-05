---
title: "The embedder supplies the authenticator"
version: 1.0
date_created: 2026-11-16
date_updated: 2026-11-29
owner: pgwatch maintainers
status: implemented
tags: [webserver, app, auth, embedding]
---

# Introduction

The web server has one way to authenticate. `handleLogin` checks the single user of
`--web-user` and `--web-password` and issues an HS256 token. `NewEnsureAuth` checks that token
on every guarded route. The signing key is random and generated once per process
(`jwt.go:94`). An embedder of `pkg/webserver` or `pkg/app` cannot replace any of it.

This specification adds an `Authenticator` interface with two methods, `Login` and `Wrap`. Today's
code becomes the default implementation. An option registers another one.

Code references are against branch `v7`. Line numbers are indicative, not contractual.

---

## 1. Purpose & Scope

**Purpose**: an embedder decides how a user logs in and how a guarded route checks the request.

**In scope**: one interface, one unexported default implementation, one option on
`pkg/webserver`, one option on `pkg/app` that forwards it.

**Out of scope**: roles, users stored anywhere, single sign-on, token formats other than
today's. These belong in the embedder's own `Authenticator`. No change to the default login, its
token or its signing key. No change to which routes are guarded.

**Audience**: pgwatch maintainers and embedders of `pkg/webserver` and `pkg/app`.

---

## 2. Definitions

| Term | Definition |
|---|---|
| **Guarded route** | A route wrapped with `NewEnsureAuth` today: `source`, `source/{name}`, `test-connect`, `metric`, `metric/{name}`, `preset`, `preset/{name}` and the websocket `log` route (`webserver.go:83-90`). |
| **Open route** | `login`, `liveness`, `readiness` and the static UI handler (`webserver.go:91-93`, `:110`). |
| **Extension route** | A route added through `WithRoutes`. It is guarded only when the embedder wraps it with the `auth` function the hook receives (`webserver.go:100`). |
| **Default authenticator** | Today's `handleLogin` and `NewEnsureAuth`, unchanged. |
| **Embedder** | A program that calls `webserver.Init(...)` or `app.New(...)` in its own process. |

---

## 3. Requirements, Constraints & Guidelines

- **REQ-001**: `pkg/webserver` gains `Authenticator` with `Login(w, r)` and
  `Wrap(http.HandlerFunc) http.Handler`. `Wrap` has the signature of the `auth` argument of
  `WithRoutes`.
- **REQ-002**: `WithAuthenticator(a Authenticator) Option` sets it. Without the option, or with
  `nil`, `Init` uses the default authenticator: `Login` is `handleLogin`, `Wrap` is
  `NewEnsureAuth`.
- **REQ-003**: `Init` serves the `login` route with `Login`, wraps every guarded route with `Wrap`,
  and passes `Wrap` as the `auth` argument of the `WithRoutes` hook.
- **REQ-004**: `pkg/app` gains `WithAuthenticator`, forwarded in `webserverOptions` only when set,
  as `WithUI` and `WithRoutes` are (`app.go:141`).
- **CON-001**: Without an authenticator, behavior is unchanged byte for byte: same user check,
  same token claims and 8 hour expiry, same `Token` header or query parameter, same status codes
  and messages.
- **CON-002**: `NewEnsureAuth`, `EnsureAuth` and `IsCorrectPassword` stay exported and unchanged.
- **CON-003**: The open routes stay open. `liveness` and `readiness` are never passed to `Wrap`.
- **GUD-001**: Today `login` takes a `POST` of `{"user","password"}` and answers with the token
  as the body (`jwt.go:15-50`). Guarded routes read it from the `Token` header or query parameter
  (`jwt.go:117-123`). An authenticator that keeps this contract keeps the bundled UI working.
- **GUD-002**: The change is about 40 lines. Keep it that small.

---

## 4. Interfaces & Data Contracts

```go
// pkg/webserver
type Authenticator interface {
	Login(w http.ResponseWriter, r *http.Request) // serves the login route
	Wrap(h http.HandlerFunc) http.Handler        // guards a route
}

func WithAuthenticator(a Authenticator) Option

// pkg/app
func WithAuthenticator(a webserver.Authenticator) Option
```

Inside `Init`:

```go
auth := s.authenticator // default: handleLogin + NewEnsureAuth
mux.Handle(s.basePath+"source", auth.Wrap(s.handleSources))
// ... every other guarded route, the websocket log route included
mux.HandleFunc(s.basePath+"login", auth.Login)
s.routes(extMux, s.basePath, auth.Wrap)
```

---

## 5. Acceptance Criteria

- **AC-001**: Without `WithAuthenticator`, the existing tests in `pkg/webserver` pass unchanged,
  and a request to a guarded route without a token gets `401` with today's message.
- **AC-002**: With a recording authenticator, a request to each guarded route, the `log` route
  included, passes through its `Wrap`. A request to `liveness`, `readiness` or the static UI does
  not.
- **AC-003**: With a recording authenticator, a request to `login` is served by its `Login`, and
  `handleLogin` is not called.
- **AC-004**: An extension route wrapped with the hook's `auth` passes through the custom `Wrap`.
- **AC-005**: `app.WithAuthenticator` reaches `webserver.Init`; without it no option is forwarded.

---

## 6. Test Automation Strategy

Unit tests in `pkg/webserver` for AC-001 to AC-004, next to `TestWithRoutes` in
`routes_test.go`, with a test authenticator that counts calls and denies by default. A test in
`pkg/app` for AC-005 on `webserverOptions`.

---

## 7. Rationale & Context

### Why an interface and not two hooks?

`Login` and `Wrap` must agree on the token. One value that holds both cannot be half replaced.

### Why not export the default?

The embedder that wants today's login does not register anything. Exporting it adds API without
a user.

### Consequences

- Several replicas can share a signing key. Today each process has its own key (`jwt.go:94`), so a
  token from one replica fails on another. A custom authenticator can sign with a shared key.
- The websocket `log` route is guarded like the REST routes. A browser cannot set headers on a
  websocket, which is why the token is also accepted as the `Token` query parameter
  (`jwt.go:119-123`). A custom `Wrap` must accept it there too, or the log view stops working.
- Extension routes are guarded only when the embedder wraps them with `auth`. That stays so. With
  this change `auth` is the custom `Wrap`, so extension and built-in routes share one check.

---

## 8. Dependencies & External Integrations

- `pkg/webserver/jwt.go`, `pkg/webserver/webserver.go`, `pkg/webserver/options.go`,
  `pkg/app/options.go`, `pkg/app/app.go`.

**Origin**: an embedder that has its own users and roles brings its own authenticator and keeps the
built-in routes.
