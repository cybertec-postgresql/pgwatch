---
title: "The PostgreSQL sink layout is a public contract"
version: 1.0
date_created: 2026-11-16
date_updated: 2026-11-29
owner: pgwatch maintainers
status: implemented
tags: [sinks, postgres, schema, contract, grafana]
---

# Introduction

The bundled Grafana dashboards read the PostgreSQL sink with plain SQL. So do embedders and
users who build their own read layer. No document says which parts of the sink layout they may
rely on, or when those parts may change.

This specification documents the layout pgwatch creates today and declares it stable within a
major version. It changes no code. It adds one test that holds the layout to this document.

Code references are against branch `v7`. Line numbers are indicative, not contractual.

---

## 1. Purpose & Scope

**Purpose**: readers of the PostgreSQL sink know what they may rely on, and maintainers know
what a breaking change is.

**In scope**: the schemas, the metric tables and their columns, the `admin` tables, the two
storage types, the migration mechanism, the stability rules, one layout test.

**Out of scope**: the keys inside `data` and `tag_data`, which each metric defines; the bodies
and signatures of `admin` functions; partition and chunk names; indexes; the Prometheus and
other sinks; any code change to the sink.

**Audience**: pgwatch maintainers, dashboard authors, embedders that read the sink.

---

## 2. Definitions

| Term | Definition |
|---|---|
| **Sink** | The PostgreSQL database named by `--sink=postgresql://...`, written by `PostgresWriter` (`pkg/sinks/postgres.go`). |
| **Layout** | The objects of section 4 marked as contract. |
| **Metric table** | The top-level table `public."<metric>"`, one per metric name. |
| **Storage type** | `postgres` or `timescale`, the single row of `admin.storage_schema_type`. |
| **Reader** | Anything that queries the sink and is not the writer: dashboards, embedders, scripts. |
| **Major version** | The first number of the pgwatch version, matching the Go module path (`/v7`). |

---

## 3. Requirements, Constraints & Guidelines

- **REQ-001**: The layout of section 4 MUST stay compatible within a major version.
- **REQ-002**: These changes are breaking. They MAY only ship in a new major version, together
  with a sink migration (section 4.5) that converts existing sinks, and a release note:
  - renaming or removing the schemas `admin`, `public` or `subpartitions`;
  - changing how a metric table is named, or moving it out of `public`;
  - renaming, removing, retyping or reordering a metric table column, or changing its
    nullability;
  - adding a column to the metric tables;
  - changing the partition key or partition strategy of a metric table;
  - renaming or removing a contract `admin` table or one of its columns, retyping a column,
    making a nullable column `NOT NULL`, or changing its meaning;
  - changing the values of `admin.storage_schema_type.schema_type`, the meaning of a key in
    `admin.config`, or the table comment `pgwatch-generated-metric-lvl`.
- **REQ-003**: These changes are compatible and MAY ship in any release:
  - new metric tables;
  - new indexes, and changes to index definitions;
  - new `admin` tables, functions and procedures;
  - a new nullable column, or a column with a default, on an `admin` table;
  - new keys in `admin.config`, new rows in `admin.migration`;
  - new partitions, new partition naming, new TimescaleDB chunk or compression settings.
- **REQ-004**: A change of the layout MUST update this document and the golden layout of the
  test in section 6 in the same pull request.
- **CON-001**: A metric table column is never added within a major. The writer copies exactly
  `time, dbname, data, tag_data` (`postgres.go:28`, `:437`), so a new column would hold only
  NULLs on rows written by older collectors that share the sink.
- **GUD-001**: A reader ignores tables, columns, `admin.config` keys and `admin` objects it does
  not know.
- **GUD-002**: A reader does not assume a metric table exists. pgwatch creates one per metric on
  first use (`ensure_dummy_metrics_table`), and a user may drop it.
- **GUD-003**: A reader treats `tag_data` as possibly NULL or `{}`, and reads only the keys it
  needs from `data`.
- **GUD-004**: A reader reads `admin.storage_schema_type` to learn the storage type. It does not
  probe for the TimescaleDB extension.
- **GUD-005**: A reader filters on `dbname` and a `time` range. The index `(dbname, time)` exists
  today, but indexes are not contract.

---

## 4. Interfaces & Data Contracts

All objects are created by `pkg/sinks/sql/*.sql` on the first start against an empty database.
`init` skips all of them when the schema `admin` already exists (`postgres.go:147-155`).

### 4.1 Schemas

| Schema | Holds | Contract |
|---|---|---|
| `public` | the metric tables | yes |
| `admin` | the `admin` tables and functions | yes |
| `subpartitions` | time partitions of the metric tables, storage type `postgres` only | the schema yes, its tables no |

There is no dedicated sink schema. Metric tables live in `public` of the sink database.

### 4.2 Metric tables

One table `public."<metric>"` per metric. The table name is the metric name as is, quoted with
`%I`. It is created as `LIKE admin.metrics_template INCLUDING INDEXES` and carries the comment
`pgwatch-generated-metric-lvl`, by which `admin.get_top_level_metric_tables()` finds it.

| Column | Type | Null | Default | Content |
|---|---|---|---|---|
| `time` | `timestamptz` | NOT NULL | | measurement time, from the row `epoch_ns` |
| `dbname` | `text` | NOT NULL | | source name |
| `data` | `jsonb` | NOT NULL | | the measurement row, minus `tag_` columns |
| `tag_data` | `jsonb` | NULL | | source custom tags plus `tag_` columns, prefix removed |

The writer always sends a JSON object for `tag_data`, `{}` when there are no tags
(`postgres.go:334-353`). The column itself stays nullable.

Storage type `postgres`: the table is `PARTITION BY RANGE (time)`. Partitions are
`subpartitions."<metric>_YYYYMMDD"`, or `_YYYYMMDD_HH24` for periods under one day, with the
comment `pgwatch-generated-metric-time-lvl` (`ensure_partition_postgres.sql`). The period is
`--partition-interval`, at least one hour.

Storage type `timescale`: the table is a hypertable on `time`, chunk interval from
`admin.config`, compressed with `compress_segmentby = 'dbname'` (`ensure_partition_timescale.sql`).

### 4.3 `admin` tables

| Table | Columns | Purpose |
|---|---|---|
| `storage_schema_type` | `schema_type text NOT NULL` (`postgres` or `timescale`), `initialized_on timestamptz NOT NULL` | one row: the storage type, fixed at creation from the presence of `timescaledb` |
| `all_distinct_dbname_metrics` | `dbname text NOT NULL`, `metric text NOT NULL`, `created_on timestamptz NOT NULL`; PK `(dbname, metric)` | which source has data for which metric; feeds every Grafana source drop-down; kept by the writer and by `admin.maintain_unique_sources()` |
| `config` | `key text PK`, `value text NOT NULL`, `created_on timestamptz NOT NULL`, `last_modified_on timestamptz` | sink settings; keys today: `timescale_chunk_interval`, `timescale_compress_interval` |
| `metrics_template` | the four columns of 4.2, `CHECK (false)` | template for new metric tables; never holds rows |
| `migration` | `id bigint PK`, `version text NOT NULL` | applied sink migrations (section 4.5) |

All five are contract (`admin_schema.sql:23-92`).

### 4.4 Other objects created

Not contract, listed so a reader is not surprised: the extension `btree_gin`, the unique index
`admin.max_one_row`, the trigger `config_modified` and its function `trg_config_modified()`,
which is created unqualified and so lands in the first schema of `search_path`, and the `admin`
functions and procedures.

### 4.5 Migrations

Sink migrations are the list `getMigrations()` in `postgres.go`, run by `pgx-migrator` with
the table `admin.migration`. A fresh sink seeds all rows as applied (`admin_schema.sql:89-103`).
`pgwatch config upgrade` applies missing ones. The writer refuses to start on an outdated sink
with `ErrNeedsMigration`. `SinkSchemaID()` returns the 5-digit prefix of the last migration, and the version output
prints it.

---

## 5. Acceptance Criteria

- **AC-001**: On an empty PostgreSQL database, after `NewPostgresSinkMigrator`, the schemas,
  `admin` tables and their columns (name, type, nullability, primary key) equal the golden
  layout of section 4.
- **AC-002**: After `EnsureMetricDummy("layout_probe")`, `public.layout_probe` exists with the
  four columns of 4.2, in that order, with those types and nullability, the comment
  `pgwatch-generated-metric-lvl`, and range partitioning on `time`.
- **AC-003**: AC-001 and AC-002 hold on a database with TimescaleDB, with
  `schema_type = 'timescale'` and `public.layout_probe` a hypertable on `time`.
- **AC-004**: A sink bootstrapped empty and then upgraded by `Migrate()` passes AC-001.
- **AC-005**: A change to the layout that does not update the golden layout fails the test.

---

## 6. Test Automation Strategy

One integration test file, `pkg/sinks/postgres_layout_test.go`, with the existing
`testutil.SetupPostgresContainer()` and the TimescaleDB container used by the migration tests.
The golden layout is a Go literal in the test. The test reads `pg_attribute`, `pg_constraint`, `pg_description`, `pg_get_partkeydef()` and
`timescaledb_information.dimensions`, and compares.
It checks only contract objects, so REQ-003 changes do not fail it.

---

## 7. Rationale & Context

### Why declare it now?

The layout has already been changed in place, by `01409 Switch to time-only partitioning`, with
a migration. Readers learned of it from the release. A written contract tells them which changes
need a major and which do not.

### Why no new columns on metric tables, even nullable?

Several collectors of different versions may write to one sink. An old collector writes only
four columns, so the new one is NULL on its rows, and a reader cannot tell old data from absent
data. A new attribute belongs in `data` or `tag_data`, which need no schema change.

### Why are functions, indexes and partition names not contract?

They are how the writer manages storage. `drop_all_metric_tables` became a procedure in
`01474` and partition names changed in `01409`; neither should have needed a major. Readers
query the metric tables, not their partitions.

### Why unqualified names in dashboards still work

The writer copies into an unqualified identifier (`postgres.go:437`) and the dashboards query
`FROM db_stats`. Both rely on `public` in `search_path`. The contract names `public`
explicitly, so readers SHOULD qualify.

---

## 8. Dependencies & External Integrations

- `pkg/sinks/postgres.go`, `pkg/sinks/sql/admin_schema.sql`, `admin_functions.sql`,
  `ensure_partition_postgres.sql`, `ensure_partition_timescale.sql`.
- `grafana/postgres/v12`, `grafana/postgres/v13`: read the metric tables and
  `admin.all_distinct_dbname_metrics`.
- `github.com/cybertec-postgresql/pgx-migrator`, TimescaleDB (optional).

**Origin**: pgwatch Enterprise Edition reads the PostgreSQL sink directly for its own views and
needs to know which parts of the layout are stable across pgwatch releases.
