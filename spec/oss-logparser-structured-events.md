---
title: "The log parser emits selected structured events"
version: 0.2
date_created: 2026-10-23
date_updated: 2026-11-29
owner: pgwatch maintainers
status: draft
tags: [reaper, logparser, metrics, logs, checkpoints, deadlocks, auto_explain]
---

# Introduction

Message-pattern counts (`server_log_patterns`) say how often each kind of log event happens.
Some events carry structure that a count cannot hold: a deadlock report names the processes, the
locks and the statements in the cycle; an `auto_explain` record holds a whole plan; a checkpoint
or autovacuum record holds the numbers of buffers, WAL files and removed tuples. This
specification emits a small set of such events as measurements of their own.

The set is delivered one event kind at a time. The first slice is the checkpoint and
restartpoint completion record: it is numeric only, so it carries no privacy question, and it
sets the shape the other kinds follow. The remaining kinds stay candidates, ranked when they are
scheduled.

Code references are against branch `v7` at commit `cfeb28a88f`. Line numbers are indicative,
not contractual.

---

## 1. Purpose & Scope

**Purpose**: name the structured log events worth extracting and the rules any extraction must
follow, and define the first one.

**In scope, first slice**:

- **Checkpoint and restartpoint completions** (`log_checkpoints = on`): buffers written, WAL files
  added, removed and recycled, write, sync and total times, synced files, distance and estimate,
  as numeric columns, one row per completed checkpoint.

**In scope, later slices** (candidates, to be ranked when scheduled):

- **Autovacuum completions**: pages and tuples removed, as numeric columns.
- **Deadlock reports** (`40P01` with its `DETAIL`): the number of processes, the lock modes and
  relation identifiers of the cycle, and the statements as masked templates.
- **`auto_explain` plans**: duration, the plan in JSON when `auto_explain.log_format = json`,
  and the statement as a masked template.
- **Temporary files**: size per statement template.

**Out of scope**: raw log lines; any value from `DETAIL`, `CONTEXT` or a statement that is not
masked by the `pglogwatch` template rules; events not listed above.

**Audience**: pgwatch maintainers.

**Assumptions**: `server_log_patterns` exists, and the `pglogwatch` template helper with it.

---

## 2. Definitions

| Term | Definition |
|---|---|
| **Structured event** | A log record, possibly with its `DETAIL`, from which named fields are extracted into a measurement of their own. |

---

## 3. Requirements, Constraints & Guidelines

- **REQ-001**: Each event kind is its own special metric, enabled per source like any other.
- **REQ-002**: Every statement text in an event is stored only as a `pglogwatch` template.
- **REQ-003**: Plans are stored only when the server logs them as JSON; text plans are not
  parsed.
- **REQ-004**: An event is recognised by its English message. A server whose `lc_messages` is
  another language yields no rows of a kind whose text it translates.
- **REQ-005**: A metric of this kind can be enabled without `server_log_event_counts` and
  without `server_log_patterns`, and the other way round.
- **CON-001**: The number of event rows per interval is capped per kind, as pattern rows are.
- **GUD-001**: Extraction runs in the existing parser loop; no second read of the log.

---

## 4. Interfaces & Data Contracts

### 4.1 `server_log_checkpoints`

One row per `checkpoint complete` or `restartpoint complete` record, whatever its database:
checkpoints belong to the instance. The row time is the record's timestamp, or the time of
parsing when the log line has none.

| Column | Type | Meaning |
|---|---|---|
| `tag_kind` | text | `checkpoint` or `restartpoint` |
| `buffers_written` | int | Buffers written |
| `buffers_pct` | float | Share of shared buffers written, in percent |
| `slru_buffers_written` | int | SLRU buffers written; null before PostgreSQL 17 |
| `wal_added`, `wal_removed`, `wal_recycled` | int | WAL files added, removed and recycled |
| `write_ms`, `sync_ms`, `total_ms` | float | Write, sync and total time in milliseconds |
| `sync_files` | int | Files synced |
| `sync_longest_ms`, `sync_average_ms` | float | Longest and average sync time of a file, in milliseconds |
| `distance_kb`, `estimate_kb` | int | Distance and estimate, in kilobytes |

A record that does not match the message of any supported server version yields no row.

At most 100 rows are held between sends; a record past the cap is dropped.

---

## 5. Acceptance Criteria

- **AC-001**: For each event kind, a fixture log yields the documented columns, and a privacy
  fixture yields no literal.
- **AC-002**: Checkpoint and restartpoint records of PostgreSQL 14, 15 and 17 yield one row each
  in `stderr`, `csvlog` and `jsonlog` formats, with the documented values.
- **AC-003**: With only `server_log_checkpoints` configured, the parser starts and sends no
  `server_log_event_counts` and no `server_log_patterns` row.
- **AC-004**: A checkpoint record with an unrelated message, or a translated one, yields no row.
- **AC-005**: More than 100 records in one interval yield 100 rows.
- **AC-006**: An interval with no checkpoint sends nothing.

---

## 6. Test Automation Strategy

Fixture logs per kind and format through the parser's `consume`, as for `server_log_patterns`.

---

## 7. Rationale & Context

### Why separate from pattern counts?

Pattern counts are cheap, bounded and useful on every server. Structured events need a parser
per kind, carry more data per record and raise their own privacy questions (deadlock reports
quote whole statements). Shipping them together would delay the part that is ready.

### Why checkpoints first?

The record has fixed numeric fields and no statement text, so it needs neither masking nor a
decision on how much of a `DETAIL` to keep. The other kinds reuse its plumbing: a per-kind
metric, a bounded buffer, a send at the metric's own interval.

### Why one row per event and not a sum per interval?

A sum hides the one checkpoint that took minutes. Checkpoints are rare, so the row count is
small and the cap is a safety net.

---

## 8. Dependencies & External Integrations

- `pkg/reaper/logparser_stream.go` (the parser loop).
- The `pglogwatch` template helper.
- PostgreSQL `log_checkpoints`; for later slices `auto_explain` (`log_format`), `log_lock_waits`,
  `log_autovacuum_min_duration`, `log_temp_files`.
