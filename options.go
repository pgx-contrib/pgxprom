package pgxprom

import (
	"database/sql"
	"maps"
	"regexp"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"
)

// defaultNameRegexp is the default regular expression used to extract the
// operation name from a SQL query comment.
var defaultNameRegexp = regexp.MustCompile(`^\s*--\s+name:\s+(\w+)`)

var defaultBuckets = []float64{.001, .005, .01, .025, .05, .1, .25, .5, 1, 2.5, 10}

// PoolOption configures a [PoolCollector].
type PoolOption func(*poolConfig)

type poolConfig struct {
	namespace   string
	subsystem   string
	constLabels prometheus.Labels
}

func newPoolConfig(opts ...PoolOption) *poolConfig {
	cfg := &poolConfig{
		namespace: "pgx",
		subsystem: "pool",
	}
	for _, opt := range opts {
		if opt != nil {
			opt(cfg)
		}
	}
	return cfg
}

// WithPoolNamespace sets the Prometheus metric namespace for [PoolCollector]
// (default "pgx").
func WithPoolNamespace(ns string) PoolOption {
	return func(c *poolConfig) {
		c.namespace = ns
	}
}

// WithPoolSubsystem sets the Prometheus metric subsystem for [PoolCollector]
// (default "pool").
func WithPoolSubsystem(sub string) PoolOption {
	return func(c *poolConfig) {
		c.subsystem = sub
	}
}

// WithPoolConstLabels sets constant labels attached to all [PoolCollector]
// metrics.
func WithPoolConstLabels(labels prometheus.Labels) PoolOption {
	cloned := maps.Clone(labels)
	return func(c *poolConfig) {
		c.constLabels = maps.Clone(cloned)
	}
}

// QueryOption configures a [QueryCollector].
type QueryOption func(*queryConfig)

type queryConfig struct {
	namespace     string
	subsystem     string
	buckets       []float64
	constLabels   prometheus.Labels
	nameRegexp    *regexp.Regexp
	withQueryName bool
	withDatabase  bool
	withSQLState  bool
	ignoreErrors  []error
	filters       []Filter
}

func newQueryConfig(opts ...QueryOption) *queryConfig {
	cfg := &queryConfig{
		namespace:     "pgx",
		subsystem:     "conn",
		buckets:       slices.Clone(defaultBuckets),
		nameRegexp:    defaultNameRegexp,
		withQueryName: true,
		withDatabase:  true,
		ignoreErrors:  []error{sql.ErrNoRows, pgx.ErrNoRows},
	}
	for _, opt := range opts {
		if opt != nil {
			opt(cfg)
		}
	}
	return cfg
}

// WithNamespace sets the Prometheus metric namespace for [QueryCollector]
// (default "pgx").
func WithNamespace(ns string) QueryOption {
	return func(c *queryConfig) {
		c.namespace = ns
	}
}

// WithSubsystem sets the Prometheus metric subsystem for [QueryCollector]
// (default "conn").
func WithSubsystem(sub string) QueryOption {
	return func(c *queryConfig) {
		c.subsystem = sub
	}
}

// WithBuckets overrides the histogram buckets for request_duration_seconds.
// The provided slice is cloned. Empty or nil slices are ignored.
func WithBuckets(buckets []float64) QueryOption {
	cloned := slices.Clone(buckets)
	return func(c *queryConfig) {
		if len(cloned) > 0 {
			c.buckets = slices.Clone(cloned)
		}
	}
}

// WithConstLabels sets constant labels attached to all [QueryCollector]
// metrics.
func WithConstLabels(labels prometheus.Labels) QueryOption {
	cloned := maps.Clone(labels)
	return func(c *queryConfig) {
		c.constLabels = maps.Clone(cloned)
	}
}

// WithNameRegexp overrides the regular expression used when [WithQueryName] is
// enabled. By default, leading "-- name: <Name>" SQL comments are matched.
// Passing nil is ignored.
func WithNameRegexp(re *regexp.Regexp) QueryOption {
	return func(c *queryConfig) {
		if re != nil {
			c.nameRegexp = re
		}
	}
}

// WithQueryName enables or disables the "db_operation" label extracted from
// SQL comments matching the configured name regexp, falling back to "unknown"
// (enabled by default).
func WithQueryName(enabled bool) QueryOption {
	return func(c *queryConfig) {
		c.withQueryName = enabled
	}
}

// WithDatabase enables or disables the "database" label populated from the
// connection config (enabled by default).
func WithDatabase(enabled bool) QueryOption {
	return func(c *queryConfig) {
		c.withDatabase = enabled
	}
}

// WithSQLState enables or disables the "sqlstate" label on
// request_errors_total, populated from [*pgconn.PgError.Code] or "unknown" for
// non-PostgreSQL errors (disabled by default).
func WithSQLState(enabled bool) QueryOption {
	return func(c *queryConfig) {
		c.withSQLState = enabled
	}
}

// WithIgnoreErrors replaces the list of errors that should not increment
// request_errors_total (matched via [errors.Is]). By default, [sql.ErrNoRows]
// and [pgx.ErrNoRows] are ignored. Nil errors are skipped. Calling
// WithIgnoreErrors with no arguments disables error ignoring.
func WithIgnoreErrors(errs ...error) QueryOption {
	var filtered []error
	for _, err := range errs {
		if err != nil {
			filtered = append(filtered, err)
		}
	}
	return func(c *queryConfig) {
		c.ignoreErrors = slices.Clone(filtered)
	}
}
