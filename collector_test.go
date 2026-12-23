package pgxprom

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"regexp"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

// newPool creates a pool from PGX_DATABASE_URL, optionally attaching a tracer.
func newPool(tracer pgx.QueryTracer) (*pgxpool.Pool, string) {
	config, err := pgxpool.ParseConfig(os.Getenv("PGX_DATABASE_URL"))
	Expect(err).NotTo(HaveOccurred())
	if tracer != nil {
		config.ConnConfig.Tracer = tracer
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	Expect(err).NotTo(HaveOccurred())
	return pool, config.ConnConfig.Database
}

var _ = Describe("PoolCollector", func() {
	// -------------------------------------------------------------------------
	Describe("NewPoolCollector", func() {
		It("returns a non-nil collector", func() {
			Expect(NewPoolCollector()).NotTo(BeNil())
		})

		It("Describe sends 10 descriptors", func() {
			ch := make(chan *prometheus.Desc, 20)
			NewPoolCollector().Describe(ch)
			close(ch)
			Expect(ch).To(HaveLen(10))
		})

		It("registers on a fresh registry without error", func() {
			Expect(prometheus.NewRegistry().Register(NewPoolCollector())).To(Succeed())
		})

		It("supports custom namespace, subsystem, and const labels", func() {
			constLabels := prometheus.Labels{"env": "prod"}
			collector := NewPoolCollector(
				nil,
				WithPoolNamespace("myapp"),
				WithPoolSubsystem("dbpool"),
				WithPoolConstLabels(constLabels),
			)
			// Mutating caller map must not affect collector.
			constLabels["env"] = "mutated"

			ch := make(chan *prometheus.Desc, 20)
			collector.Describe(ch)
			close(ch)
			Expect(ch).To(HaveLen(10))

			for desc := range ch {
				Expect(desc.String()).To(ContainSubstring("myapp_dbpool_"))
				Expect(desc.String()).To(ContainSubstring(`env="prod"`))
			}
		})

		It("Collect emits zero metrics when no pools are registered", func() {
			reg := prometheus.NewRegistry()
			Expect(reg.Register(NewPoolCollector())).To(Succeed())

			count, err := testutil.GatherAndCount(reg)
			Expect(err).NotTo(HaveOccurred())
			Expect(count).To(Equal(0))
		})

		It("Add, Collect, and Remove track pool metrics with custom options", func() {
			cfg, err := pgxpool.ParseConfig("postgres://user@localhost:5432/testdb")
			Expect(err).NotTo(HaveOccurred())
			pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
			Expect(err).NotTo(HaveOccurred())
			defer pool.Close()

			collector := NewPoolCollector(
				WithPoolNamespace("custom"),
				WithPoolSubsystem("db"),
				WithPoolConstLabels(prometheus.Labels{"env": "test"}),
			)
			collector.Add(pool)

			reg := prometheus.NewRegistry()
			Expect(reg.Register(collector)).To(Succeed())

			count, err := testutil.GatherAndCount(reg)
			Expect(err).NotTo(HaveOccurred())
			Expect(count).To(Equal(10))

			collector.Remove(pool)
			count, err = testutil.GatherAndCount(reg)
			Expect(err).NotTo(HaveOccurred())
			Expect(count).To(Equal(0))
		})

		It("ignores nil pools and deduplicates identical pool pointers", func() {
			cfg, err := pgxpool.ParseConfig("postgres://user@localhost:5432/dedupdb")
			Expect(err).NotTo(HaveOccurred())
			pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
			Expect(err).NotTo(HaveOccurred())
			defer pool.Close()

			collector := NewPoolCollector()
			collector.Add(nil)
			collector.Add(pool)
			collector.Add(pool)
			collector.Remove(nil)

			reg := prometheus.NewRegistry()
			Expect(reg.Register(collector)).To(Succeed())

			count, err := testutil.GatherAndCount(reg)
			Expect(err).NotTo(HaveOccurred())
			Expect(count).To(Equal(10))

			// Verify acquired_connections metric name and help text.
			families, err := reg.Gather()
			Expect(err).NotTo(HaveOccurred())
			var foundAcquired bool
			for _, mf := range families {
				if mf.GetName() == "pgx_pool_acquired_connections" {
					foundAcquired = true
					Expect(mf.GetHelp()).To(Equal("Number of connections currently acquired from the pool."))
				}
			}
			Expect(foundAcquired).To(BeTrue())
		})

		It("supports concurrent Add, Remove, and Collect safely", func() {
			cfg, err := pgxpool.ParseConfig("postgres://user@localhost:5432/racedb")
			Expect(err).NotTo(HaveOccurred())
			pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
			Expect(err).NotTo(HaveOccurred())
			defer pool.Close()

			collector := NewPoolCollector()
			reg := prometheus.NewRegistry()
			Expect(reg.Register(collector)).To(Succeed())

			var wg sync.WaitGroup
			for range 8 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for range 50 {
						collector.Add(pool)
						_, _ = reg.Gather()
						collector.Remove(pool)
					}
				}()
			}
			wg.Wait()
		})
	})

	// -------------------------------------------------------------------------
	Describe("Integration", Ordered, func() {
		var (
			pool      *pgxpool.Pool
			collector *PoolCollector
			reg       *prometheus.Registry
		)

		BeforeAll(func() {
			if os.Getenv("PGX_DATABASE_URL") == "" {
				Skip("PGX_DATABASE_URL not set")
			}

			pool, _ = newPool(nil)

			collector = NewPoolCollector()
			collector.Add(pool)

			reg = prometheus.NewRegistry()
			Expect(reg.Register(collector)).To(Succeed())
		})

		AfterAll(func() {
			if pool != nil {
				pool.Close()
			}
		})

		It("Collect emits one metric per descriptor (10 total)", func() {
			count, err := testutil.GatherAndCount(reg)
			Expect(err).NotTo(HaveOccurred())
			Expect(count).To(Equal(10))
		})

		It("emits pgx_pool_max_connections with the database label", func() {
			count, err := testutil.GatherAndCount(reg, "pgx_pool_max_connections")
			Expect(err).NotTo(HaveOccurred())
			Expect(count).To(Equal(1))
		})

		It("emits pgx_pool_total_connections gauge", func() {
			count, err := testutil.GatherAndCount(reg, "pgx_pool_total_connections")
			Expect(err).NotTo(HaveOccurred())
			Expect(count).To(Equal(1))
		})

		It("Remove stops emitting metrics for the pool", func() {
			collector.Remove(pool)
			defer collector.Add(pool)

			count, err := testutil.GatherAndCount(reg, "pgx_pool_max_connections")
			Expect(err).NotTo(HaveOccurred())
			Expect(count).To(Equal(0))
		})
	})
})

var _ = Describe("QueryCollector", func() {
	// -------------------------------------------------------------------------
	Describe("NewQueryCollector", func() {
		It("returns a non-nil collector", func() {
			Expect(NewQueryCollector()).NotTo(BeNil())
		})

		It("Describe sends 3 descriptors", func() {
			ch := make(chan *prometheus.Desc, 10)
			NewQueryCollector().Describe(ch)
			close(ch)
			Expect(ch).To(HaveLen(3))
		})

		It("registers on a fresh registry without error", func() {
			Expect(prometheus.NewRegistry().Register(NewQueryCollector())).To(Succeed())
		})

		It("supports custom namespace, subsystem, buckets, and const labels", func() {
			buckets := []float64{0.01, 0.1, 1.0}
			constLabels := prometheus.Labels{"service": "billing"}
			collector := NewQueryCollector(
				nil,
				WithNamespace("myapp"),
				WithSubsystem("sql"),
				WithBuckets(buckets),
				WithConstLabels(constLabels),
			)
			// Mutating caller inputs must not affect collector.
			buckets[0] = 999
			constLabels["service"] = "mutated"

			Expect(collector.config.buckets).To(Equal([]float64{0.01, 0.1, 1.0}))

			reg := prometheus.NewRegistry()
			Expect(reg.Register(collector)).To(Succeed())

			ctx := collector.TraceQueryStart(context.Background(), nil, pgx.TraceQueryStartData{
				SQL: "-- name: GetInvoice\nSELECT 1",
			})
			collector.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{})

			families, err := reg.Gather()
			Expect(err).NotTo(HaveOccurred())

			names := make([]string, 0, len(families))
			for _, mf := range families {
				names = append(names, mf.GetName())
				for _, m := range mf.GetMetric() {
					var foundConst bool
					for _, lp := range m.GetLabel() {
						if lp.GetName() == "service" && lp.GetValue() == "billing" {
							foundConst = true
						}
					}
					Expect(foundConst).To(BeTrue())
				}
			}
			Expect(names).To(ContainElements("myapp_sql_requests_total", "myapp_sql_request_duration_seconds"))
		})

		It("ignores nil or empty buckets", func() {
			c1 := NewQueryCollector(WithBuckets(nil))
			c2 := NewQueryCollector(WithBuckets([]float64{}))
			Expect(c1.config.buckets).To(Equal(defaultBuckets))
			Expect(c2.config.buckets).To(Equal(defaultBuckets))
		})

		It("supports disabling database and query name labels", func() {
			collector := NewQueryCollector(
				WithDatabase(false),
				WithQueryName(false),
			)

			reg := prometheus.NewRegistry()
			Expect(reg.Register(collector)).To(Succeed())

			ctx := collector.TraceQueryStart(context.Background(), nil, pgx.TraceQueryStartData{
				SQL: "-- name: FindUser\nSELECT 1",
			})
			collector.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{
				Err: errors.New("boom"),
			})

			Expect(testutil.ToFloat64(collector.requestTotal.WithLabelValues())).To(Equal(1.0))
			Expect(testutil.ToFloat64(collector.errorsTotal.WithLabelValues())).To(Equal(1.0))
			Expect(testutil.CollectAndCount(collector.duration)).To(Equal(1))
		})

		It("supports WithSQLState for PgError and non-PgError", func() {
			collector := NewQueryCollector(WithSQLState(true))

			ctx1 := collector.TraceQueryStart(context.Background(), nil, pgx.TraceQueryStartData{
				SQL: "-- name: DivZero\nSELECT 1/0",
			})
			collector.TraceQueryEnd(ctx1, nil, pgx.TraceQueryEndData{
				Err: &pgconn.PgError{Code: "22012"},
			})

			ctx2 := collector.TraceQueryStart(context.Background(), nil, pgx.TraceQueryStartData{
				SQL: "-- name: UniqueConflict\nINSERT INTO t VALUES (1)",
			})
			collector.TraceQueryEnd(ctx2, nil, pgx.TraceQueryEndData{
				Err: fmt.Errorf("insert failed: %w", &pgconn.PgError{Code: "23505"}),
			})

			ctx3 := collector.TraceQueryStart(context.Background(), nil, pgx.TraceQueryStartData{
				SQL: "SELECT 1",
			})
			collector.TraceQueryEnd(ctx3, nil, pgx.TraceQueryEndData{
				Err: errors.New("network error"),
			})

			ctx4 := collector.TraceQueryStart(context.Background(), nil, pgx.TraceQueryStartData{
				SQL: "SELECT 1",
			})
			collector.TraceQueryEnd(ctx4, nil, pgx.TraceQueryEndData{
				Err: &pgconn.PgError{Code: ""},
			})

			Expect(testutil.ToFloat64(collector.errorsTotal.With(prometheus.Labels{
				"database":     "",
				"db_operation": "DivZero",
				"sqlstate":     "22012",
			}))).To(Equal(1.0))
			Expect(testutil.ToFloat64(collector.errorsTotal.With(prometheus.Labels{
				"database":     "",
				"db_operation": "UniqueConflict",
				"sqlstate":     "23505",
			}))).To(Equal(1.0))
			Expect(testutil.ToFloat64(collector.errorsTotal.With(prometheus.Labels{
				"database":     "",
				"db_operation": "unknown",
				"sqlstate":     "unknown",
			}))).To(Equal(2.0))
		})

		It("ignores sql.ErrNoRows and pgx.ErrNoRows by default", func() {
			collector := NewQueryCollector()

			for _, err := range []error{
				pgx.ErrNoRows,
				fmt.Errorf("wrapped: %w", pgx.ErrNoRows),
				sql.ErrNoRows,
			} {
				ctx := collector.TraceQueryStart(context.Background(), nil, pgx.TraceQueryStartData{
					SQL: "-- name: FindUser\nSELECT 1",
				})
				collector.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{Err: err})
			}

			labels := prometheus.Labels{"database": "", "db_operation": "FindUser"}
			Expect(testutil.ToFloat64(collector.requestTotal.With(labels))).To(Equal(3.0))
			Expect(testutil.CollectAndCount(collector.errorsTotal)).To(Equal(0))
		})

		It("replaces ignored errors with WithIgnoreErrors and disables ignoring when empty", func() {
			customErr := errors.New("custom ignorable")

			// Replacing with customErr means pgx.ErrNoRows is no longer ignored.
			collector := NewQueryCollector(
				WithIgnoreErrors(pgx.ErrNoRows),
				WithIgnoreErrors(customErr, nil),
			)

			// Ignored custom error on query: skips error counter.
			ctx := collector.TraceQueryStart(context.Background(), nil, pgx.TraceQueryStartData{
				SQL: "-- name: GetUser\nSELECT 1",
			})
			collector.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{
				Err: fmt.Errorf("wrapped: %w", customErr),
			})

			// Previously default pgx.ErrNoRows is now recorded as an error.
			ctx = collector.TraceQueryStart(context.Background(), nil, pgx.TraceQueryStartData{
				SQL: "-- name: GetUser\nSELECT 1",
			})
			collector.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{
				Err: pgx.ErrNoRows,
			})

			// Ignored error on batch query: counts request & duration, skips error counter.
			collector.TraceBatchQuery(context.Background(), nil, pgx.TraceBatchQueryData{
				SQL: "-- name: GetUser\nSELECT 1",
				Err: customErr,
			})
			// Nil error on batch query: counts request & duration, no error.
			collector.TraceBatchQuery(context.Background(), nil, pgx.TraceBatchQueryData{
				SQL: "-- name: GetUser\nSELECT 1",
			})
			// Non-ignored error on batch query: increments error counter.
			collector.TraceBatchQuery(context.Background(), nil, pgx.TraceBatchQueryData{
				SQL: "-- name: GetUser\nSELECT 1",
				Err: errors.New("batch boom"),
			})

			labels := prometheus.Labels{"database": "", "db_operation": "GetUser"}
			Expect(testutil.ToFloat64(collector.requestTotal.With(labels))).To(Equal(5.0))
			Expect(testutil.ToFloat64(collector.errorsTotal.With(labels))).To(Equal(2.0))
			Expect(testutil.CollectAndCount(collector.duration)).To(Equal(1))

			// Calling WithIgnoreErrors() with no arguments disables error ignoring.
			strict := NewQueryCollector(WithIgnoreErrors())
			ctx = strict.TraceQueryStart(context.Background(), nil, pgx.TraceQueryStartData{
				SQL: "-- name: StrictGet\nSELECT 1",
			})
			strict.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{Err: pgx.ErrNoRows})
			Expect(testutil.ToFloat64(strict.errorsTotal.With(prometheus.Labels{
				"database": "", "db_operation": "StrictGet",
			}))).To(Equal(1.0))
		})

		It("records per-query batch counts and durations without over-counting unexecuted queries", func() {
			collector := NewQueryCollector()
			reg := prometheus.NewRegistry()
			Expect(reg.Register(collector)).To(Succeed())

			batch := &pgx.Batch{}
			batch.Queue("-- name: Op1\nSELECT 1")
			batch.Queue("-- name: Op2\nSELECT 2")
			batch.Queue("-- name: Op3\nSELECT 3")

			ctx := collector.TraceBatchStart(context.Background(), nil, pgx.TraceBatchStartData{Batch: batch})

			// Op1 executed with explicit ReadStartTime.
			collector.TraceBatchQuery(ctx, nil, pgx.TraceBatchQueryData{
				SQL:           "-- name: Op1\nSELECT 1",
				ReadStartTime: time.Now().Add(-10 * time.Millisecond),
			})
			// Op2 executed without ReadStartTime (falls back to batch startedAt), fails and aborts batch.
			collector.TraceBatchQuery(ctx, nil, pgx.TraceBatchQueryData{
				SQL: "-- name: Op2\nSELECT 2",
				Err: errors.New("aborted"),
			})
			// Op3 is never executed due to early abort.
			collector.TraceBatchEnd(ctx, nil, pgx.TraceBatchEndData{})

			Expect(testutil.ToFloat64(collector.requestTotal.With(prometheus.Labels{
				"database": "", "db_operation": "Op1",
			}))).To(Equal(1.0))
			Expect(testutil.ToFloat64(collector.requestTotal.With(prometheus.Labels{
				"database": "", "db_operation": "Op2",
			}))).To(Equal(1.0))
			// Only 2 request series and 2 duration series (Op3 was never executed).
			Expect(testutil.CollectAndCount(collector.requestTotal)).To(Equal(2))
			Expect(testutil.CollectAndCount(collector.duration)).To(Equal(2))

			// Verify each histogram observed exactly 1 sample (TraceBatchEnd did not re-observe).
			families, err := reg.Gather()
			Expect(err).NotTo(HaveOccurred())
			for _, mf := range families {
				if mf.GetName() == "pgx_conn_request_duration_seconds" {
					for _, m := range mf.GetMetric() {
						Expect(m.GetHistogram().GetSampleCount()).To(Equal(uint64(1)))
					}
				}
			}
		})

		It("records TraceBatchEnd errors unless ignored or filtered", func() {
			collector := NewQueryCollector(WithSQLState(true))

			batch := &pgx.Batch{}
			batch.Queue("SELECT 1")
			ctx := collector.TraceBatchStart(context.Background(), nil, pgx.TraceBatchStartData{Batch: batch})

			// Ignored error in TraceBatchEnd is skipped.
			collector.TraceBatchEnd(ctx, nil, pgx.TraceBatchEndData{Err: pgx.ErrNoRows})
			Expect(testutil.CollectAndCount(collector.errorsTotal)).To(Equal(0))

			// Non-ignored error in TraceBatchEnd is recorded with db_operation="batch".
			collector.TraceBatchEnd(ctx, nil, pgx.TraceBatchEndData{Err: &pgconn.PgError{Code: "08006"}})
			Expect(testutil.ToFloat64(collector.errorsTotal.With(prometheus.Labels{
				"database":     "",
				"db_operation": "batch",
				"sqlstate":     "08006",
			}))).To(Equal(1.0))

			// Filtered batch events skip TraceBatchEnd errors too.
			filtered := NewQueryCollector(IgnoreEvent("BatchQuery"))
			filtered.TraceBatchEnd(context.Background(), nil, pgx.TraceBatchEndData{Err: errors.New("conn closed")})
			Expect(testutil.CollectAndCount(filtered.errorsTotal)).To(Equal(0))
		})

		It("isolates nested filtered queries from outer traceQueryData", func() {
			collector := NewQueryCollector(IgnoreSQLContains("SELECT 1"))
			reg := prometheus.NewRegistry()
			Expect(reg.Register(collector)).To(Succeed())

			outerCtx := collector.TraceQueryStart(context.Background(), nil, pgx.TraceQueryStartData{
				SQL: "-- name: OuterOp\nSELECT * FROM users",
			})
			// Nested filtered query derives from outerCtx.
			innerCtx := collector.TraceQueryStart(outerCtx, nil, pgx.TraceQueryStartData{
				SQL: "SELECT 1",
			})
			// Ending the filtered inner query with an error must NOT record against OuterOp.
			collector.TraceQueryEnd(innerCtx, nil, pgx.TraceQueryEndData{
				Err: errors.New("inner error"),
			})

			Expect(testutil.CollectAndCount(collector.errorsTotal)).To(Equal(0))
			Expect(testutil.CollectAndCount(collector.duration)).To(Equal(0))

			// Ending the outer query records its duration once without error.
			collector.TraceQueryEnd(outerCtx, nil, pgx.TraceQueryEndData{})
			Expect(testutil.ToFloat64(collector.requestTotal.With(prometheus.Labels{
				"database": "", "db_operation": "OuterOp",
			}))).To(Equal(1.0))
			Expect(testutil.CollectAndCount(collector.errorsTotal)).To(Equal(0))

			families, err := reg.Gather()
			Expect(err).NotTo(HaveOccurred())
			for _, mf := range families {
				if mf.GetName() == "pgx_conn_request_duration_seconds" {
					Expect(mf.GetMetric()).To(HaveLen(1))
					Expect(mf.GetMetric()[0].GetHistogram().GetSampleCount()).To(Equal(uint64(1)))
				}
			}
		})

		It("supports concurrent QueryCollector tracing and scraping safely", func() {
			collector := NewQueryCollector(WithSQLState(true))
			reg := prometheus.NewRegistry()
			Expect(reg.Register(collector)).To(Succeed())

			var wg sync.WaitGroup
			for i := range 8 {
				wg.Add(1)
				go func(id int) {
					defer wg.Done()
					for range 50 {
						ctx := collector.TraceQueryStart(context.Background(), nil, pgx.TraceQueryStartData{
							SQL: fmt.Sprintf("-- name: Op%d\nSELECT 1", id),
						})
						collector.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{})

						b := &pgx.Batch{}
						b.Queue("-- name: BatchOp\nSELECT 1")
						bctx := collector.TraceBatchStart(context.Background(), nil, pgx.TraceBatchStartData{Batch: b})
						collector.TraceBatchQuery(bctx, nil, pgx.TraceBatchQueryData{
							SQL:           "-- name: BatchOp\nSELECT 1",
							ReadStartTime: time.Now(),
						})
						collector.TraceBatchEnd(bctx, nil, pgx.TraceBatchEndData{})

						_, _ = reg.Gather()
					}
				}(i)
			}
			wg.Wait()
		})

		It("handles missing context state and nil batch safely", func() {
			collector := NewQueryCollector()

			Expect(func() {
				collector.TraceQueryEnd(context.Background(), nil, pgx.TraceQueryEndData{})
				ctx := collector.TraceBatchStart(context.Background(), nil, pgx.TraceBatchStartData{Batch: nil})
				collector.TraceBatchEnd(ctx, nil, pgx.TraceBatchEndData{})
			}).NotTo(Panic())

			Expect(testutil.CollectAndCount(collector.requestTotal)).To(Equal(0))
			Expect(testutil.CollectAndCount(collector.duration)).To(Equal(0))
		})
	})

	// -------------------------------------------------------------------------
	Describe("name", func() {
		q := NewQueryCollector()

		DescribeTable("extracts operation name from SQL",
			func(sql, expected string) {
				Expect(q.name(sql)).To(Equal(expected))
			},
			Entry("-- name: comment", "-- name: FindUser\nSELECT 1", "FindUser"),
			Entry("leading whitespace before -- name:", "  \n\t-- name: IndentedQuery\nSELECT 1", "IndentedQuery"),
			Entry("plain SQL falls back to unknown", "SELECT * FROM users", "unknown"),
			Entry("empty string falls back to unknown", "", "unknown"),
			Entry("missing space after --", "--name: Foo\nSELECT 1", "unknown"),
			Entry("missing space after colon", "-- name:Foo\nSELECT 1", "unknown"),
			Entry("underscore in identifier", "-- name: get_user\nSELECT 1", "get_user"),
			Entry("digit in identifier", "-- name: query2\nSELECT 1", "query2"),
		)

		It("supports custom WithNameRegexp and ignores nil", func() {
			custom := NewQueryCollector(
				WithNameRegexp(regexp.MustCompile(`/\*\s*op:\s*(\w+)\s*\*/`)),
				WithNameRegexp(nil),
			)
			Expect(custom.name("/* op: CreateOrder */ INSERT INTO orders VALUES (1)")).To(Equal("CreateOrder"))
			Expect(custom.name("-- name: FindUser\nSELECT 1")).To(Equal("unknown"))
		})
	})

	// -------------------------------------------------------------------------
	Describe("TraceQueryStart / TraceQueryEnd", Ordered, func() {
		var (
			pool      *pgxpool.Pool
			collector *QueryCollector
			dbName    string
		)

		BeforeAll(func() {
			if os.Getenv("PGX_DATABASE_URL") == "" {
				Skip("PGX_DATABASE_URL not set")
			}

			collector = NewQueryCollector()
			pool, dbName = newPool(collector)
		})

		AfterAll(func() {
			if pool != nil {
				pool.Close()
			}
		})

		It("increments requests_total on each query", func() {
			labels := prometheus.Labels{"database": dbName, "db_operation": "unknown"}
			before := testutil.ToFloat64(collector.requestTotal.With(labels))

			rows, err := pool.Query(context.Background(), "SELECT 1")
			Expect(err).NotTo(HaveOccurred())
			rows.Close()

			Expect(testutil.ToFloat64(collector.requestTotal.With(labels))).To(Equal(before + 1))
		})

		It("uses -- name: comment as the db_operation label value", func() {
			labels := prometheus.Labels{"database": dbName, "db_operation": "GetOne"}
			before := testutil.ToFloat64(collector.requestTotal.With(labels))

			rows, err := pool.Query(context.Background(), "-- name: GetOne\nSELECT 1")
			Expect(err).NotTo(HaveOccurred())
			rows.Close()

			Expect(testutil.ToFloat64(collector.requestTotal.With(labels))).To(Equal(before + 1))
		})

		It("increments request_errors_total on a query error", func() {
			labels := prometheus.Labels{"database": dbName, "db_operation": "unknown"}
			before := testutil.ToFloat64(collector.errorsTotal.With(labels))

			var val int
			err := pool.QueryRow(context.Background(), "SELECT 1/0").Scan(&val)
			Expect(err).To(HaveOccurred())

			Expect(testutil.ToFloat64(collector.errorsTotal.With(labels))).To(Equal(before + 1))
		})

		It("observes request_duration_seconds after a query", func() {
			rows, err := pool.Query(context.Background(), "SELECT 1")
			Expect(err).NotTo(HaveOccurred())
			rows.Close()

			Expect(testutil.CollectAndCount(collector.duration)).To(BeNumerically(">", 0))
		})
	})

	// -------------------------------------------------------------------------
	Describe("TraceBatchStart / TraceBatchQuery / TraceBatchEnd", Ordered, func() {
		var (
			pool      *pgxpool.Pool
			collector *QueryCollector
			dbName    string
		)

		BeforeAll(func() {
			if os.Getenv("PGX_DATABASE_URL") == "" {
				Skip("PGX_DATABASE_URL not set")
			}

			collector = NewQueryCollector()
			pool, dbName = newPool(collector)
		})

		AfterAll(func() {
			if pool != nil {
				pool.Close()
			}
		})

		It("increments requests_total for each queued query in the batch", func() {
			labels1 := prometheus.Labels{"database": dbName, "db_operation": "unknown"}
			labels2 := prometheus.Labels{"database": dbName, "db_operation": "BatchItem"}
			before1 := testutil.ToFloat64(collector.requestTotal.With(labels1))
			before2 := testutil.ToFloat64(collector.requestTotal.With(labels2))

			batch := &pgx.Batch{}
			batch.Queue("SELECT 1")
			batch.Queue("-- name: BatchItem\nSELECT 2")

			results := pool.SendBatch(context.Background(), batch)
			_, err := results.Exec()
			Expect(err).NotTo(HaveOccurred())
			_, err = results.Exec()
			Expect(err).NotTo(HaveOccurred())
			Expect(results.Close()).To(Succeed())

			Expect(testutil.ToFloat64(collector.requestTotal.With(labels1))).To(Equal(before1 + 1))
			Expect(testutil.ToFloat64(collector.requestTotal.With(labels2))).To(Equal(before2 + 1))
		})

		It("observes request_duration_seconds for each query in the batch", func() {
			batch := &pgx.Batch{}
			batch.Queue("SELECT 1")
			batch.Queue("SELECT 2")

			results := pool.SendBatch(context.Background(), batch)
			_, err := results.Exec()
			Expect(err).NotTo(HaveOccurred())
			_, err = results.Exec()
			Expect(err).NotTo(HaveOccurred())
			Expect(results.Close()).To(Succeed())

			Expect(testutil.CollectAndCount(collector.duration)).To(BeNumerically(">", 0))
		})

		It("increments request_errors_total for a failing batch query", func() {
			labels := prometheus.Labels{"database": dbName, "db_operation": "unknown"}
			before := testutil.ToFloat64(collector.errorsTotal.With(labels))

			batch := &pgx.Batch{}
			batch.Queue("SELECT 1/0")

			results := pool.SendBatch(context.Background(), batch)
			_, err := results.Exec()
			Expect(err).To(HaveOccurred())
			_ = results.Close()

			Expect(testutil.ToFloat64(collector.errorsTotal.With(labels))).To(Equal(before + 1))
		})
	})
})
