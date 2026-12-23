package pgxprom

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/prometheus/client_golang/prometheus"
)

type ctxKey int

const (
	traceQueryKey ctxKey = iota
	traceBatchKey
)

type traceQueryData struct {
	startedAt time.Time
	database  string
	opName    string
}

type traceBatchData struct {
	startedAt time.Time
	database  string
}

var (
	_ pgx.QueryTracer      = (*QueryCollector)(nil)
	_ pgx.BatchTracer      = (*QueryCollector)(nil)
	_ prometheus.Collector = (*QueryCollector)(nil)
)

// QueryCollector is a Prometheus query collector for pgx metrics.
type QueryCollector struct {
	config       *queryConfig
	requestTotal *prometheus.CounterVec
	errorsTotal  *prometheus.CounterVec
	duration     *prometheus.HistogramVec
}

// NewQueryCollector returns a new [QueryCollector] configured with the given options.
func NewQueryCollector(opts ...QueryOption) *QueryCollector {
	cfg := newQueryConfig(opts...)

	var baseLabels []string
	if cfg.withDatabase {
		baseLabels = append(baseLabels, "database")
	}
	if cfg.withQueryName {
		baseLabels = append(baseLabels, "db_operation")
	}

	errorLabels := slices.Clone(baseLabels)
	if cfg.withSQLState {
		errorLabels = append(errorLabels, "sqlstate")
	}

	return &QueryCollector{
		config: cfg,
		requestTotal: prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Namespace:   cfg.namespace,
				Subsystem:   cfg.subsystem,
				Name:        "requests_total",
				Help:        "Total number of database requests.",
				ConstLabels: cfg.constLabels,
			},
			baseLabels,
		),
		errorsTotal: prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Namespace:   cfg.namespace,
				Subsystem:   cfg.subsystem,
				Name:        "request_errors_total",
				Help:        "Total number of database request errors.",
				ConstLabels: cfg.constLabels,
			},
			errorLabels,
		),
		duration: prometheus.NewHistogramVec(
			prometheus.HistogramOpts{
				Namespace:   cfg.namespace,
				Subsystem:   cfg.subsystem,
				Name:        "request_duration_seconds",
				Help:        "Time taken to complete a database request.",
				Buckets:     cfg.buckets,
				ConstLabels: cfg.constLabels,
			},
			baseLabels,
		),
	}
}

// Collect implements [prometheus.Collector].
func (q *QueryCollector) Collect(metrics chan<- prometheus.Metric) {
	q.requestTotal.Collect(metrics)
	q.errorsTotal.Collect(metrics)
	q.duration.Collect(metrics)
}

// Describe implements [prometheus.Collector].
func (q *QueryCollector) Describe(descs chan<- *prometheus.Desc) {
	q.requestTotal.Describe(descs)
	q.errorsTotal.Describe(descs)
	q.duration.Describe(descs)
}

// TraceQueryStart implements [pgx.QueryTracer].
func (q *QueryCollector) TraceQueryStart(ctx context.Context, conn *pgx.Conn, args pgx.TraceQueryStartData) context.Context {
	if !q.shouldRecord(ctx, Event{Message: "Query", SQL: args.SQL}) {
		return context.WithValue(ctx, traceQueryKey, (*traceQueryData)(nil))
	}

	var database string
	if q.config.withDatabase {
		database = databaseName(conn)
	}

	var opName string
	if q.config.withQueryName {
		opName = q.name(args.SQL)
	}

	q.requestTotal.WithLabelValues(q.baseLabelValues(database, opName)...).Inc()

	return context.WithValue(ctx, traceQueryKey, &traceQueryData{
		startedAt: time.Now(),
		database:  database,
		opName:    opName,
	})
}

// TraceQueryEnd implements [pgx.QueryTracer].
func (q *QueryCollector) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, args pgx.TraceQueryEndData) {
	data, ok := ctx.Value(traceQueryKey).(*traceQueryData)
	if !ok || data == nil {
		return
	}

	if args.Err != nil && !q.isIgnoredError(args.Err) {
		q.errorsTotal.WithLabelValues(q.errorLabelValues(data.database, data.opName, args.Err)...).Inc()
	}

	q.duration.WithLabelValues(q.baseLabelValues(data.database, data.opName)...).Observe(time.Since(data.startedAt).Seconds())
}

// TraceBatchStart implements [pgx.BatchTracer].
func (q *QueryCollector) TraceBatchStart(ctx context.Context, conn *pgx.Conn, args pgx.TraceBatchStartData) context.Context {
	if args.Batch == nil {
		return ctx
	}

	var database string
	if q.config.withDatabase {
		database = databaseName(conn)
	}

	return context.WithValue(ctx, traceBatchKey, &traceBatchData{
		startedAt: time.Now(),
		database:  database,
	})
}

// TraceBatchQuery implements [pgx.BatchTracer].
func (q *QueryCollector) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	if !q.shouldRecord(ctx, Event{Message: "BatchQuery", SQL: data.SQL}) {
		return
	}

	batchData, _ := ctx.Value(traceBatchKey).(*traceBatchData)

	var database string
	if q.config.withDatabase {
		if batchData != nil {
			database = batchData.database
		} else {
			database = databaseName(conn)
		}
	}

	var opName string
	if q.config.withQueryName {
		opName = q.name(data.SQL)
	}

	baseLabels := q.baseLabelValues(database, opName)
	q.requestTotal.WithLabelValues(baseLabels...).Inc()

	if data.Err != nil && !q.isIgnoredError(data.Err) {
		q.errorsTotal.WithLabelValues(q.errorLabelValues(database, opName, data.Err)...).Inc()
	}

	var elapsed float64
	if !data.ReadStartTime.IsZero() {
		elapsed = time.Since(data.ReadStartTime).Seconds()
	} else if batchData != nil {
		elapsed = time.Since(batchData.startedAt).Seconds()
	}
	q.duration.WithLabelValues(baseLabels...).Observe(elapsed)
}

// TraceBatchEnd implements [pgx.BatchTracer].
func (q *QueryCollector) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchEndData) {
	if data.Err == nil || q.isIgnoredError(data.Err) {
		return
	}

	if !q.shouldRecord(ctx, Event{Message: "BatchQuery"}) {
		return
	}

	var database string
	if q.config.withDatabase {
		if batchData, ok := ctx.Value(traceBatchKey).(*traceBatchData); ok && batchData != nil {
			database = batchData.database
		} else {
			database = databaseName(conn)
		}
	}

	q.errorsTotal.WithLabelValues(q.errorLabelValues(database, "batch", data.Err)...).Inc()
}

func (q *QueryCollector) shouldRecord(ctx context.Context, event Event) bool {
	for _, filter := range q.config.filters {
		if !filter(ctx, event) {
			return false
		}
	}
	return true
}

func (q *QueryCollector) isIgnoredError(err error) bool {
	for _, target := range q.config.ignoreErrors {
		if errors.Is(err, target) {
			return true
		}
	}
	return false
}

func (q *QueryCollector) baseLabelValues(database, opName string) []string {
	vals := make([]string, 0, 2)
	if q.config.withDatabase {
		vals = append(vals, database)
	}
	if q.config.withQueryName {
		vals = append(vals, opName)
	}
	return vals
}

func (q *QueryCollector) errorLabelValues(database, opName string, err error) []string {
	vals := make([]string, 0, 3)
	if q.config.withDatabase {
		vals = append(vals, database)
	}
	if q.config.withQueryName {
		vals = append(vals, opName)
	}
	if q.config.withSQLState {
		vals = append(vals, sqlState(err))
	}
	return vals
}

func (q *QueryCollector) name(v string) string {
	if match := q.config.nameRegexp.FindStringSubmatch(v); len(match) >= 2 && match[1] != "" {
		return match[1]
	}

	return "unknown"
}

func databaseName(conn *pgx.Conn) string {
	if conn != nil && conn.Config() != nil {
		return conn.Config().Database
	}
	return ""
}

func sqlState(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code != "" {
		return pgErr.Code
	}
	return "unknown"
}
