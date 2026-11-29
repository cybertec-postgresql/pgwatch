---
title: "The configuration API does not hand out stored passwords"
version: 1.0
date_created: 2026-11-29
date_updated: 2026-11-29
owner: pgwatch maintainers
status: draft
tags: [api, webserver, sources, security]
---

# Introduction

`GET /source` and `GET /source/{name}` marshal `sources.Source` as it is stored, so every
`ConnStr` comes back with its password in clear text to any holder of a token. The same string
holds the PostgreSQL password of the monitored database, the credentials of a PgBouncer or
PgPool admin console, the basic-auth userinfo of a Prometheus exporter, and the userinfo of an
etcd, Consul or ZooKeeper endpoint of a Patroni source. One token, valid for eight hours and
sent in a header or a query parameter, therefore reads the credentials of the whole fleet.

The only masking is a display helper of the bundled web UI (`MaskConnectionString.tsx`), which
hides the password behind a toggle after the browser has received it.

This specification makes passwords write-only in the REST API: a read returns the connection
string with the password replaced by a fixed placeholder, and a write that sends the placeholder
back keeps the stored password. It is controlled by one setting. With the setting off, nothing
changes, so existing clients keep working; the setting becomes the default in a later major
release, which is a breaking change described in section 7 with its migration path.

Code references are against branch `v7`. Line numbers are indicative, not contractual.

---

## 1. Purpose & Scope

**Purpose**: a holder of a REST token can configure a source without being able to read the
password of any other source, and a client that edits a source does not have to know the
password to keep it.

**In scope**: the setting; the answers of `GET source` and `GET source/{name}`; the handling of
the placeholder by `PUT source/{name}`, `POST source` and `POST test-connect`; one helper in
`pkg/sources`.

**Out of scope**: how passwords are stored in the configuration database or a YAML file
(unchanged, in clear text as the operator wrote them); encryption at rest; the `--web-user` and
`--web-password` login; roles; the secrets of the `metric` and `preset` routes (they hold none);
the text of connection errors; the log websocket.

**Audience**: pgwatch maintainers; authors of consoles and scripts on top of the REST API;
operators who give tokens to more than one person or tool.

**Assumptions**: a source's `ConnStr` is a libpq URI, a libpq keyword/value string, or (for
Prometheus and Patroni sources) a URL.

---

## 2. Definitions

| Term | Definition |
|---|---|
| **Placeholder** | The fixed text `xxxxx`. It is the text `sources.RedactURL` already writes in place of a password (`conn.go:478`). |
| **Password position** | A place in a connection string where a secret sits: the password of the userinfo of a URL; the query parameters `password` and `sslpassword` of a URL; the keywords `password` and `sslpassword` of a keyword/value string. |
| **Redacted form** | The connection string with the value at every password position replaced by the placeholder, and every other byte unchanged. In a keyword/value string the value includes its quotes. |
| **Write-only mode** | The state of the setting of REQ-001 being on. |

---

## 3. Requirements, Constraints & Guidelines

- **REQ-001**: A boolean setting `--web-write-only-passwords` (`PW_WEBWRITEONLYPASSWORDS`) in
  `webserver.CmdOpts`, default off. `webserver.Init` takes it with the other web options, so an
  embedder sets it in `CmdOpts`.
- **REQ-002**: In write-only mode `GET source` and `GET source/{name}` return every `ConnStr`
  in its redacted form. A string with no value at a password position is returned unchanged, so
  a client can tell "no password" from "a password exists".
- **REQ-003**: A `ConnStr` that cannot be parsed into the forms of the assumption is returned
  as the placeholder alone. A string whose structure is unknown is not guessed at.
- **REQ-004**: In write-only mode `PUT source/{name}` resolves the placeholder: every password
  position that holds the placeholder takes the value the stored source named in the path has at
  the same position. A position that holds anything else is a new password; a position that is
  absent is no password. A `ConnStr` that is the placeholder alone keeps the whole stored string.
- **REQ-005**: A request that resolves at least one placeholder is accepted only when the rest
  of the string is unchanged: the new
  `ConnStr`, with its password positions set to the placeholder, equals the stored one with its
  password positions set to the placeholder. Otherwise the answer is `400` with the message
  `re-enter the password when the connection string changes`, and nothing is stored. This keeps
  a token holder from sending a stored password to a host of their choosing.
- **REQ-006**: A placeholder with no stored value to resolve (the source does not exist, or has
  no value at that position) answers `400` with the message `no stored password to keep`.
- **REQ-007**: In write-only mode `POST source` answers `400` with the message
  `ConnStr contains the password placeholder` when any password position holds the placeholder.
  A new source has no stored password to keep.
- **REQ-008**: `POST test-connect` accepts an optional query parameter `source`. With it, in
  write-only mode, placeholders in the body are resolved as in REQ-004 and REQ-005 against the
  stored source of that name; an unknown name answers `404`. Without it the body is used as it
  is, so a placeholder is tried as a literal password and the connection fails.
- **REQ-009**: Stored passwords are never changed by a read, and the collector keeps using the
  stored string. Only the REST boundary sees the redacted form.
- **CON-001**: With the setting off, every answer is byte for byte what it is today.
- **CON-002**: No field, route or status code is added or changed for a request that does not
  involve the placeholder. The `Source` JSON is the same shape, with the same keys.
- **CON-003**: A password equal to the placeholder cannot be set through the REST API in
  write-only mode. This is stated in the reference page.
- **GUD-001**: The helper lives in `pkg/sources` next to `RedactURL` and has two functions: one
  that returns the redacted form of a string, one that resolves a submitted string against a
  stored one. Both are pure, so they are testable without a server. `RedactURL` stays as it is;
  it serves log lines and rewrites the URL, which this change must not do.
- **GUD-002**: Do not parse with `url.Parse` and rebuild with `String()`: it re-encodes the
  string and the `PUT` comparison of REQ-005 would then fail for strings that were never
  touched. Locate the password positions and replace those bytes only.

---

## 4. Interfaces & Data Contracts

### 4.1 The setting

```go
// pkg/webserver/cmdopts.go
WebWriteOnlyPasswords bool `long:"web-write-only-passwords" mapstructure:"web-write-only-passwords" description:"Never return stored passwords through the REST API" env:"PW_WEBWRITEONLYPASSWORDS"`
```

### 4.2 Helper (names indicative)

```go
// pkg/sources
func RedactConnStr(connStr string) string
func ResolveConnStr(submitted, stored string) (string, error) // ErrPasswordChanged, ErrNoStoredPassword
```

### 4.3 Examples

| Stored `ConnStr` | `GET` in write-only mode |
|---|---|
| `postgresql://pgwatch:secret@db1:5432/app?sslmode=require` | `postgresql://pgwatch:xxxxx@db1:5432/app?sslmode=require` |
| `postgresql://db1/app?user=pgwatch&password=secret` | `postgresql://db1/app?user=pgwatch&password=xxxxx` |
| `host=db1 user=pgwatch password='s3 cret' dbname=app` | `host=db1 user=pgwatch password=xxxxx dbname=app` |
| `host=db1 user=pgwatch dbname=app` | unchanged (no password) |
| `etcd://user:pw@etcd1:2379/service/batman` | `etcd://user:xxxxx@etcd1:2379/service/batman` |
| `not a connection string at all` | `xxxxx` |

| `PUT source/db1` body `ConnStr`, stored as in the first row | Answer |
|---|---|
| `postgresql://pgwatch:xxxxx@db1:5432/app?sslmode=require` | `200`; the stored password is kept |
| `postgresql://pgwatch:new-secret@db1:5432/app?sslmode=require` | `200`; the password is replaced |
| `postgresql://pgwatch@db1:5432/app?sslmode=require` | `200`; the password is removed |
| `postgresql://pgwatch:xxxxx@other:5432/app?sslmode=require` | `400 re-enter the password when the connection string changes` |
| `xxxxx` | `200`; the stored string is kept |

### 4.4 Handler changes

`getSourceByName` (`source.go:121`) and `GetSources` (`source.go:60`) pass each source through the
redactor when the setting is on. `updateSourceByName` (`source.go:152`) resolves the placeholder
against the stored source before `UpdateSource`. `CreateSource` rejects it. `handleTestConnect`
(`webserver.go:264`) resolves it when `source` is given.

---

## 5. Acceptance Criteria

- **AC-001**: With the setting off, `GET source` and `GET source/{name}` return the stored
  string, as today, and a `PUT` of a string containing `xxxxx` stores it.
- **AC-002**: With the setting on, no byte of any stored password appears in the body of
  `GET source` or `GET source/{name}`, for each of the six rows of section 4.3 and for a stored
  string with an escaped quote in a keyword/value password.
- **AC-003**: With the setting on, a `GET` followed by a `PUT` of the same body, with a field
  other than `ConnStr` changed, leaves the stored password intact. The reaper connects with it.
- **AC-004**: With the setting on, each row of the `PUT` table of section 4.3 gives the stated
  answer and stored result.
- **AC-005**: With the setting on, `POST source` with the placeholder in a password position
  answers `400` and stores nothing.
- **AC-006**: With the setting on, `POST test-connect?source=db1` with the redacted form of the
  stored string connects with the stored password; with another host it answers `400` with the
  message of REQ-005; with `source=nope` it answers `404`.
- **AC-007**: The existing tests of `pkg/webserver` and `pkg/sources` pass unchanged with the
  setting off.

---

## 6. Test Automation Strategy

Table tests for the two helpers in `pkg/sources`: every row of section 4.3, URL userinfo with
percent-encoded characters, `password` in the query, `sslpassword`, quoted and escaped
keyword/value passwords, multiple hosts, an empty password (`user:@host`), and unparsable input.
A property test: for any string `s`, `ResolveConnStr(RedactConnStr(s), s)` returns `s`.

Handler tests in `pkg/webserver` with the mock readers and writers of `source_test.go` for
AC-001 to AC-006, in both modes. No database is needed; the Postgres and YAML stores are not
involved.

---

## 7. Rationale & Context

### Is this breaking for REST clients?

Switched on, **yes**, for any client that reads `ConnStr` to use it: copying a source to another
instance with `GET` then `POST`, exporting the configuration, a script that connects with the
string it read, the "show password" toggle of the bundled UI (it then shows the placeholder). A
client that reads a source, changes another field and writes it back keeps working, because the
placeholder round-trips (REQ-004).

That is why the change ships behind a setting that is off: it breaks nobody who does not turn it
on, and an operator or embedder that hands tokens to more than one party can turn it on at once.

### Migration path when the default flips

The change to default-on belongs to a major release and is a separate decision of the
maintainers. When it is taken:

1. Release notes say that `GET source` no longer returns passwords and name the setting that
   restores the old answer for one major.
2. A client that needs the clear text reads it where it is stored: the `pgwatch.source` table of
   the configuration database, or the YAML file. Both are under the operator's control, unlike a
   token that several tools hold.
3. A client that creates a source from another reads the password from its own configuration
   and sends it with `POST`, which was never an operation the placeholder affects.
4. The bundled UI drops the show-password toggle in the same release; its edit form already
   sends back the source it loaded.
5. The setting is removed one major later.

### Why a placeholder and not an omitted or empty `ConnStr` password?

An omitted password is ambiguous. A source whose password lives in a `.pgpass` file has none in
its string, and a client must be able to tell that from "a password exists, you may not see it".
The placeholder keeps the string a valid connection string of the same shape, so a client that
parses it keeps parsing it, and it round-trips through a read-modify-write client with no change
on the client side.

### Why not a separate write-only field?

It changes the shape of `Source` for every reader and still leaves the question of what `ConnStr`
returns. Writing the password into the same string it lives in is what operators already do.

### Why REQ-005, the unchanged-string rule?

Without it the feature protects nothing against the holder of the token: they could `PUT` the
stored placeholder with the host changed to a server they run, and the collector would present
the stored password there, or `test-connect?source=` would do it at once. The cost is that
changing the host, port, user or any parameter requires typing the password again. That is the
usual rule for stored secrets and the right default for the narrowest change. A maintainer who wants to allow parameter edits
can compare only host, port, user and database; the set of fields is a policy choice, not a
format one.

### Why `xxxxx`?

`RedactURL` writes it in log lines already, so an operator who has seen it in a log knows what it
means. The cost is that no real password can be `xxxxx` through the API (CON-003); a choice of
eight asterisks would have the same cost and no precedent.

### Why is the setting one boolean in `CmdOpts` and not an `Option`?

`CmdOpts` is what an embedder and the command line already share, and an operator of plain
pgwatch wants the setting too. One mechanism, one flag, one environment variable.

### What this does not protect

A token holder can still create, disable, delete and repoint sources (a repointed source needs
its password typed again, REQ-005), and `test-connect` already makes pgwatch connect to any host.
Roles that separate who may read from who may write are a larger change and outside this
specification.

---

## 8. Dependencies & External Integrations

- `pkg/webserver/source.go`, `pkg/webserver/webserver.go` (`handleTestConnect`),
  `pkg/webserver/cmdopts.go`, `pkg/sources/conn.go`, `pkg/sources/types.go`.
- `docs/reference/rest.md` (the setting, the placeholder, CON-003) and
  `docs/reference/cli_env.md` (the flag).
- `internal/webui/src/pages/SourcesPage/components/SourcesGrid/components/MaskConnectionString.tsx`,
  which hides its toggle when the answer holds the placeholder.
