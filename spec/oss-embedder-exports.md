---
title: "Exports an embedder copies today"
version: 1.0
date_created: 2026-11-16
date_updated: 2026-11-29
owner: pgwatch maintainers
status: implemented
tags: [sources, reaper, cmdopts, embedding]
---

# Introduction

An embedder of `pkg/app` that reads the source configuration needs three facts the reaper
already knows. Which metric intervals a source collects, once its preset is resolved. How the
name of a discovered database is built from its source. How often sources are reread when
`--refresh` is not set. None of them is exported, so an embedder copies the logic and drifts
when OSS changes it.

This specification exports one method, one function and one constant in `pkg/sources`, and
makes OSS use them itself.

Code references are against branch `v7`. Line numbers are indicative, not contractual.

---

## 1. Purpose & Scope

**Purpose**: an embedder imports the preset resolution, the discovered name and the refresh
default instead of copying them.

**In scope**: `Source.MetricIntervals`, `ResolvedName`, `DefaultRefresh`, and their use in
`pkg/reaper/metric.go` and `pkg/sources/resolver.go`.

**Out of scope**: the inverse of `ResolvedName`; making resolved names unique; any change to
what or how often the reaper collects.

**Audience**: pgwatch maintainers and embedders of `pkg/app`.

---

## 2. Definitions

| Term | Definition |
|---|---|
| **Preset resolution** | `LoadMetrics` replaces the intervals of a source that names a preset with the preset's intervals (`metric.go:99`). |
| **Resolved name** | The name of a discovered database: `<source>_<database>`, and for Patroni `<source>[_<scope>]_<member>_<database>` (`resolver.go:423`, `:497`). |
| **Refresh** | `CmdOpts.Refresh`, seconds between two resyncs of sources and metrics, tag `default:"120"` (`cmdopts.go:6`). |
| **Embedder** | A program that builds `app.New(...)` and runs it in its own process. |

---

## 3. Requirements, Constraints & Guidelines

- **REQ-001**: `Source` gains `MetricIntervals(presets metrics.PresetDefs) (main, standby
  metrics.MetricIntervals)`. For each list: a named preset yields that preset's `Metrics`, or nil
  when `presets` lacks it; no preset yields the source's own list.
- **REQ-002**: `LoadMetrics` calls `MetricIntervals` with the new preset definitions and passes
  the result to `SetMetricIntervals`. A nil list still means "no change" (`conn.go:145`), so
  behaviour is unchanged.
- **REQ-003**: `pkg/sources` gains `ResolvedName(source string, parts ...string) string`, which
  joins its arguments with `_`. `resolver.go:424`, `:426` and `:497` use it.
- **REQ-004**: `pkg/sources` gains `const DefaultRefresh = 120 * time.Second`. A unit test fails
  when it differs from the `default` tag of `CmdOpts.Refresh`.
- **CON-001**: No change to names, intervals or the flag. Existing tests pass unchanged.
- **CON-002**: No new exported type.
- **GUD-001**: `DefaultRefresh` is for an embedder that builds `cmdopts.Options` without the
  flag parser, where `Refresh` is 0. Parsed options keep reading `Refresh`.

---

## 4. Interfaces & Data Contracts

```go
// pkg/sources
const DefaultRefresh = 120 * time.Second

func ResolvedName(source string, parts ...string) string

func (s Source) MetricIntervals(presets metrics.PresetDefs) (main, standby metrics.MetricIntervals)
```

Use by an embedder:

```go
defs, _ := metricsReader.GetMetrics()
for _, s := range srcs {
	main, standby := s.MetricIntervals(defs.PresetDefs)
	// main, standby: what the reaper collects for s
}

refresh := sources.DefaultRefresh
if opts.Sources.Refresh > 0 {
	refresh = time.Duration(opts.Sources.Refresh) * time.Second
}
```

---

## 5. Acceptance Criteria

- **AC-001**: A source with a known preset returns the preset's intervals for that list; with
  an unknown preset, nil; with no preset, its own list. Both lists are covered.
- **AC-002**: `ResolvedName("a", "b")` is `a_b`; `ResolvedName("a", "s", "m", "d")` is
  `a_s_m_d`.
- **AC-003**: Discovered sources keep the names they have today.
- **AC-004**: `DefaultRefresh` equals the `default` tag of `CmdOpts.Refresh` read by
  reflection.

---

## 6. Test Automation Strategy

Unit tests in `pkg/sources` for AC-001, AC-002 and AC-004. The existing resolver and
`LoadMetrics` tests cover AC-003 and REQ-002.

---

## 7. Rationale & Context

### Why a method on `Source`?

The rule reads only the source and the presets. `pkg/sources` already imports `pkg/metrics`,
and the reaper's lock is not needed for a pure function over a snapshot. The reaper keeps its
`ConcurrentMetricDefs`.

### Why nil for an unknown preset?

That is what `GetPresetMetrics` returns today (`metric.go:44`). The reaper keeps the current
intervals; an embedder learns that the source has no list it can trust.

### Why a constant and a test, not the tag?

A struct tag cannot name a constant. The test keeps the two in step.

### Why no inverse of `ResolvedName`?

OSS never maps a resolved name back to its source: it matches names exactly
(`conn.go:469`). An embedder that needs the parent can index sources by name, which is its own
design.

---

## 8. Dependencies & External Integrations

- `pkg/sources/types.go`, `pkg/sources/resolver.go`, `pkg/sources/cmdopts.go`,
  `pkg/reaper/metric.go`.

**Origin**: pgwatch Enterprise Edition reports the freshness of every metric against the
interval the source collects it at, and rebuilds that table at the collector's refresh rhythm.
It copies the three pieces above today.
