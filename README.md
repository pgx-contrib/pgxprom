# pgxprom

[![CI](https://github.com/pgx-contrib/pgxprom/actions/workflows/ci.yml/badge.svg)](https://github.com/pgx-contrib/pgxprom/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/pgx-contrib/pgxprom?include_prereleases)](https://github.com/pgx-contrib/pgxprom/releases)
[![Go Reference](https://pkg.go.dev/badge/github.com/pgx-contrib/pgxprom.svg)](https://pkg.go.dev/github.com/pgx-contrib/pgxprom)
[![License](https://img.shields.io/github/license/pgx-contrib/pgxprom)](LICENSE)
[![Go](https://img.shields.io/badge/Go-1.26-00ADD8?logo=go&logoColor=white)](https://go.dev)
[![pgx](https://img.shields.io/badge/pgx-v5-blue)](https://github.com/jackc/pgx)
[![Prometheus](https://img.shields.io/badge/Prometheus-enabled-e6522c?logo=prometheus&logoColor=white)](https://prometheus.io)

Prometheus instrumentation for [pgx v5](https://github.com/jackc/pgx). Provides
two collectors configured via functional options (`With*`, `Accept*`, `Ignore*`):
`PoolCollector` exposes connection pool metrics, and `QueryCollector` records
per-query request counts, error counts, and latency histograms as Prometheus
metrics.

## Installation

```bash
go get github.com/pgx-contrib/pgxprom
```

## Usage

### PoolCollector

`PoolCollector` implements `prometheus.Collector` and exposes connection pool
statistics for one or more `pgxpool.Pool` instances.

```go
config, err := pgxpool.ParseConfig(os.Getenv("PGX_DATABASE_URL"))
if err != nil {
    panic(err)
}

pool, err := pgxpool.NewWithConfig(context.Background(), config)
if err != nil {
    panic(err)
}

collector := pgxprom.NewPoolCollector(
    pgxprom.WithPoolConstLabels(prometheus.Labels{"service": "billing"}),
)
// register the pool with the collector
collector.Add(pool)
// register the collector with Prometheus
if err := prometheus.Register(collector); err != nil {
    panic(err)
}
```

To stop tracking a pool (e.g. on graceful shutdown):

```go
collector.Remove(pool)
```

Available `PoolOption`s:

| Option | Default | Controls |
|---|---|---|
| `WithPoolNamespace(string)` | `"pgx"` | Metric namespace |
| `WithPoolSubsystem(string)` | `"pool"` | Metric subsystem |
| `WithPoolConstLabels(prometheus.Labels)` | `nil` | Constant labels attached to all pool metrics |

### QueryCollector

`QueryCollector` implements both `pgx.QueryTracer` (and `pgx.BatchTracer`) and
`prometheus.Collector`. Attach it to `ConnConfig.Tracer` to record metrics for
every query and batch operation.

```go
config, err := pgxpool.ParseConfig(os.Getenv("PGX_DATABASE_URL"))
if err != nil {
    panic(err)
}

collector := pgxprom.NewQueryCollector(
    pgxprom.WithSQLState(true),
    pgxprom.WithIgnoreErrors(pgx.ErrNoRows),
    pgxprom.IgnoreSQLContains("SELECT 1"),
)
// register with Prometheus
if err := prometheus.Register(collector); err != nil {
    panic(err)
}
// attach as the pgx tracer
config.ConnConfig.Tracer = collector

pool, err := pgxpool.NewWithConfig(context.Background(), config)
if err != nil {
    panic(err)
}
defer pool.Close()

rows, err := pool.Query(context.Background(), "SELECT * FROM customer")
if err != nil {
    panic(err)
}
defer rows.Close()
```

Available `QueryOption`s:

| Option | Default | Controls |
|---|---|---|
| `WithNamespace(string)` | `"pgx"` | Metric namespace |
| `WithSubsystem(string)` | `"conn"` | Metric subsystem |
| `WithBuckets([]float64)` | `{.001, .005, .01, .025, .05, .1, .25, .5, 1, 2.5, 10}` | Histogram buckets for `request_duration_seconds` (`nil` or empty slices are ignored) |
| `WithConstLabels(prometheus.Labels)` | `nil` | Constant labels attached to all query metrics |
| `WithNameRegexp(*regexp.Regexp)` | `^\s*--\s+name:\s+(\w+)` | Custom SQL comment name extractor (`nil` is ignored) |
| `WithQueryName(bool)` | `true` | `db_operation` label extracted from SQL comments (fallback `"unknown"`) |
| `WithDatabase(bool)` | `true` | `database` label from connection config |
| `WithSQLState(bool)` | `false` | `sqlstate` label on `request_errors_total` from `*pgconn.PgError` (fallback `"unknown"`) |
| `WithIgnoreErrors(...error)` | `sql.ErrNoRows, pgx.ErrNoRows` | Replaces the list of errors (matched via `errors.Is`) excluded from `request_errors_total`; pass no args to disable |

### Filtering events

Filter options compose directly in `pgxprom.NewQueryCollector` and skip matching
queries or batch queries from counters and histograms:

```go
collector := pgxprom.NewQueryCollector(
    pgxprom.IgnoreEvent("BatchQuery"),
    pgxprom.IgnoreSQLContains("SELECT 1", "pg_stat"),
)
```

Built-in filter options: `WithFilter`, `Accept`, `Ignore`, `AcceptEvent`,
`IgnoreEvent`, `IgnoreSQLContains`.

Event message names: `"Query"`, `"BatchQuery"`.

### Named queries

Prefix any SQL string with `-- name: <Identifier>` to set a low-cardinality
`db_operation` label instead of `unknown`:

```go
rows, err := pool.Query(ctx,
    "-- name: ListActiveCustomers\nSELECT * FROM customer WHERE active = true",
)
```

This records the metric with `db_operation="ListActiveCustomers"`.

## Metrics reference

### PoolCollector — `pgx_pool_*`

All pool metrics carry a single `database` label (the database name from the
connection config).

| Metric | Type | Description |
|--------|------|-------------|
| `pgx_pool_acquired_connections` | Gauge | Number of connections currently acquired from the pool |
| `pgx_pool_canceled_acquires_total` | Counter | Acquire attempts that were canceled |
| `pgx_pool_constructing_connections` | Gauge | Connections currently being constructed |
| `pgx_pool_empty_acquires_total` | Counter | Acquire attempts that waited on an empty pool |
| `pgx_pool_idle_connections` | Gauge | Idle connections in the pool |
| `pgx_pool_max_connections` | Gauge | Maximum connections allowed in the pool |
| `pgx_pool_total_connections` | Gauge | Total connections in the pool |
| `pgx_pool_new_connections_total` | Counter | New connections created |
| `pgx_pool_max_lifetime_destroys_total` | Counter | Connections destroyed due to MaxLifetime |
| `pgx_pool_max_idle_destroys_total` | Counter | Connections destroyed due to MaxIdleTime |

### QueryCollector — `pgx_conn_*`

By default, all query metrics carry two labels (plus `sqlstate` on
`request_errors_total` when `WithSQLState(true)` is enabled):

| Label | Description |
|-------|-------------|
| `database` | Database name from the connection config (`WithDatabase`) |
| `db_operation` | Name extracted from `-- name: <Identifier>` comment, `"unknown"` fallback, or `"batch"` for `TraceBatchEnd` errors (`WithQueryName`) |
| `sqlstate` | PostgreSQL SQLSTATE code from `*pgconn.PgError`, or `unknown` (`WithSQLState`, errors only) |

| Metric | Type | Description |
|--------|------|-------------|
| `pgx_conn_requests_total` | Counter | Total database requests |
| `pgx_conn_request_errors_total` | Counter | Total database request errors |
| `pgx_conn_request_duration_seconds` | Histogram | Request latency in seconds |

## Development

### DevContainer

Open in VS Code with the Dev Containers extension. The environment provides Go,
PostgreSQL 18, and Nix automatically.

```
PGX_DATABASE_URL=postgres://vscode@postgres:5432/pgxprom?sslmode=disable
```

### Nix

```bash
nix develop          # enter shell with Go
go tool ginkgo run -r
```

### Run tests

```bash
# Unit tests only (no database required)
go tool ginkgo run -r

# With integration tests
export PGX_DATABASE_URL="postgres://localhost/pgxprom?sslmode=disable"
go tool ginkgo run -r
```

## License

[MIT](LICENSE)
