---
title: "The embedder wraps the configuration readers"
version: 1.0
date_created: 2026-11-16
date_updated: 2026-11-29
owner: pgwatch maintainers
status: implemented
tags: [app, metrics, sources, embedding]
---

# Introduction

`App.Run` creates the configuration readers itself. It calls `opts.InitConfigReaders` and then
hands `opts.MetricsReaderWriter` and `opts.SourcesReaderWriter` to the web server and, through
the shared `*cmdopts.Options`, to the reaper. An embedder of `pkg/app` cannot put anything
between them and their users. It can only edit the configuration behind them.

This specification adds two options, `app.WithMetrics` and `app.WithSources`. Each takes a
function that wraps the reader `Run` created. `Run` applies them once, before the web server and
the reaper use the readers.

Code references are against branch `v7`. Line numbers are indicative, not contractual.

---

## 1. Purpose & Scope

**Purpose**: an embedder sees, and may change, every read and write of the metric and source
configuration, whatever the configuration kind.

**In scope**: two options in `pkg/app/options.go`, two fields on `App`, one step in `App.Run`.

**Out of scope**: wrapping the sink writer; the `config`, `metric` and `source` commands of
`cmdopts`, which do not go through `App`; changes to the `metrics` and `sources` interfaces.

**Audience**: pgwatch maintainers and embedders of `pkg/app`.

---

## 2. Definitions

| Term | Definition |
|---|---|
| **Configuration readers** | `opts.MetricsReaderWriter` (`metrics.ReaderWriter`) and `opts.SourcesReaderWriter` (`sources.ReaderWriter`), set by `InitConfigReaders` (`cmdoptions.go:187`). |
| **Wrapper** | A function that takes the reader `Run` created and returns the reader everyone uses. |
| **Embedder** | A program that builds `app.New(...)` and runs it in its own process. |

---

## 3. Requirements, Constraints & Guidelines

- **REQ-001**: `WithMetrics(fn func(metrics.ReaderWriter) metrics.ReaderWriter) Option` and
  `WithSources(fn func(sources.ReaderWriter) sources.ReaderWriter) Option` store `fn` on `App`,
  like `WithUI` and `WithRoutes` do (`options.go:17`, `:28`).
- **REQ-002**: `Run` replaces `opts.MetricsReaderWriter` with `fn(opts.MetricsReaderWriter)`,
  and the same for sources, after the schema check (`app.go:113`) and before `webserver.Init`
  (`app.go:127`). The web server and the reaper then hold only the wrapped readers, so the
  wrapper sees every read and write, web UI and REST API edits included.
- **REQ-003**: A nil `fn` means no wrap. With no option given, `Run` behaves as today.
- **REQ-004**: An option given twice keeps the last `fn`, as `WithUI` and `WithRoutes` do. An
  embedder that needs two wrappers composes them in one function.
- **REQ-005**: After `Run` has wrapped them, `Options()` returns the wrapped readers.
- **CON-001**: The wrap happens after the schema check, not right after `InitConfigReaders`.
  `NeedsSchemaUpgrade` finds the PostgreSQL readers by a type assertion to `db.Migrator`
  (`cmdoptions.go:216`, `:222`); a wrapper would hide it and skip the check.
- **CON-002**: `Run` does not check what `fn` returns. Returning nil is a programming error of
  the embedder.
- **GUD-001**: A wrapper delegates every method it does not change to the reader it wraps.

---

## 4. Interfaces & Data Contracts

```go
// pkg/app
func WithMetrics(fn func(metrics.ReaderWriter) metrics.ReaderWriter) Option
func WithSources(fn func(sources.ReaderWriter) sources.ReaderWriter) Option
```

In `Run`, between the schema check and `webserver.Init`:

```go
if a.wrapMetrics != nil {
	a.opts.MetricsReaderWriter = a.wrapMetrics(a.opts.MetricsReaderWriter)
}
if a.wrapSources != nil {
	a.opts.SourcesReaderWriter = a.wrapSources(a.opts.SourcesReaderWriter)
}
```

Use by an embedder:

```go
type extraMetrics struct{ metrics.ReaderWriter }

func (e extraMetrics) GetMetrics() (*metrics.Metrics, error) {
	m, err := e.ReaderWriter.GetMetrics()
	// add own definitions to m
	return m, err
}

a, _ := app.New(ctx, opts, app.WithMetrics(func(rw metrics.ReaderWriter) metrics.ReaderWriter {
	return extraMetrics{rw}
}))
```

---

## 5. Acceptance Criteria

- **AC-001**: With `WithSources` given a wrapper that counts `GetSources` calls, the counter is
  above zero once `Ready()` is true.
- **AC-002**: With both options, `Options().MetricsReaderWriter` and
  `Options().SourcesReaderWriter` are the wrapped readers once `Ready()` is true.
- **AC-003**: The wrapper functions run after the `needsUpgrade` seam, and not at all when `Run`
  stops with `ExitCodeConfigError` or `ExitCodeUpgradeError`.
- **AC-004**: `WithMetrics(nil)` and `WithSources(nil)` leave the readers `InitConfigReaders`
  created.
- **AC-005**: Given twice, only the second wrapper runs.
- **AC-006**: The existing `pkg/app` tests pass unchanged.

---

## 6. Test Automation Strategy

Unit tests in `pkg/app/app_test.go`, with `newOptions` (YAML sources, built-in metrics, file
sink, web server off) and the `needsUpgrade` seam. No database needed.

---

## 7. Rationale & Context

### Why a function and not a reader?

The embedder needs the reader `Run` created, which does not exist when `New` is called. A
function gets it at the right moment.

### Why after the schema check?

The schema check works on the readers `cmdopts` created. Forwarding `db.Migrator` through every
wrapper would put the burden on each embedder. Nothing reads the configuration between the two
steps, so wrapping later loses nothing.

### Why replace the fields on `opts`?

The reaper embeds `*cmdopts.Options` (`reaper.go:53`) and reads both fields on every refresh
(`metric.go:80`, `reaper.go:381`). The web server copies them at `webserver.Init`
(`webserver.go:66`). Replacing the fields once, before both, reaches both with one change.

### Why last wins?

It matches the existing options. Chaining would be a new rule for one pair of options.

---

## 8. Dependencies & External Integrations

- `pkg/app/options.go`, `pkg/app/app.go`.

**Origin**: an embedder that adds its own metric definitions and per-source metric lists has to
rewrite the configuration every few minutes, which races user edits. With these options it adds
them at read time and strips them on write, and YAML configurations get them too.
