package pgxprom

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

var _ = Describe("Filters", func() {
	runQuery := func(c *QueryCollector, ctx context.Context, sql string, err error) {
		ctx = c.TraceQueryStart(ctx, nil, pgx.TraceQueryStartData{SQL: sql})
		c.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{Err: err})
	}

	It("supports Accept and Ignore custom filters", func() {
		c := NewQueryCollector(
			Accept(func(_ context.Context, e Event) bool {
				return strings.Contains(e.SQL, "users")
			}),
			Ignore(func(_ context.Context, e Event) bool {
				return strings.Contains(e.SQL, "DELETE")
			}),
		)

		runQuery(c, context.Background(), "-- name: ListUsers\nSELECT * FROM users", nil)
		runQuery(c, context.Background(), "-- name: DeleteUser\nDELETE FROM users", errors.New("denied"))
		runQuery(c, context.Background(), "-- name: ListOrders\nSELECT * FROM orders", nil)

		Expect(testutil.ToFloat64(c.requestTotal.With(prometheus.Labels{
			"database": "", "db_operation": "ListUsers",
		}))).To(Equal(1.0))
		Expect(testutil.CollectAndCount(c.requestTotal)).To(Equal(1))
		Expect(testutil.CollectAndCount(c.errorsTotal)).To(Equal(0))
		Expect(testutil.CollectAndCount(c.duration)).To(Equal(1))
	})

	It("supports AcceptEvent", func() {
		c := NewQueryCollector(AcceptEvent("Query"))

		runQuery(c, context.Background(), "-- name: Ping\nSELECT 1", nil)

		batch := &pgx.Batch{}
		batch.Queue("-- name: BatchOp\nSELECT 2")
		ctx := c.TraceBatchStart(context.Background(), nil, pgx.TraceBatchStartData{Batch: batch})
		c.TraceBatchQuery(ctx, nil, pgx.TraceBatchQueryData{
			SQL: "-- name: BatchOp\nSELECT 2",
			Err: errors.New("boom"),
		})
		c.TraceBatchEnd(ctx, nil, pgx.TraceBatchEndData{})

		Expect(testutil.ToFloat64(c.requestTotal.With(prometheus.Labels{
			"database": "", "db_operation": "Ping",
		}))).To(Equal(1.0))
		Expect(testutil.CollectAndCount(c.requestTotal)).To(Equal(1))
		Expect(testutil.CollectAndCount(c.errorsTotal)).To(Equal(0))
		Expect(testutil.CollectAndCount(c.duration)).To(Equal(1))
	})

	It("supports IgnoreEvent", func() {
		c := NewQueryCollector(IgnoreEvent("Query"))

		runQuery(c, context.Background(), "-- name: Skipped\nSELECT 1", errors.New("ignored"))

		batch := &pgx.Batch{}
		batch.Queue("-- name: BatchOp\nSELECT 2")
		ctx := c.TraceBatchStart(context.Background(), nil, pgx.TraceBatchStartData{Batch: batch})
		c.TraceBatchQuery(ctx, nil, pgx.TraceBatchQueryData{
			SQL: "-- name: BatchOp\nSELECT 2",
			Err: errors.New("batch err"),
		})
		c.TraceBatchEnd(ctx, nil, pgx.TraceBatchEndData{})

		Expect(testutil.ToFloat64(c.requestTotal.With(prometheus.Labels{
			"database": "", "db_operation": "BatchOp",
		}))).To(Equal(1.0))
		Expect(testutil.ToFloat64(c.errorsTotal.With(prometheus.Labels{
			"database": "", "db_operation": "BatchOp",
		}))).To(Equal(1.0))
		Expect(testutil.CollectAndCount(c.requestTotal)).To(Equal(1))
		Expect(testutil.CollectAndCount(c.duration)).To(Equal(1))
	})

	It("supports IgnoreSQLContains for queries and mixed batches", func() {
		c := NewQueryCollector(IgnoreSQLContains("SELECT 1", "pg_stat"))

		// Filtered queries are skipped from all metrics.
		runQuery(c, context.Background(), "SELECT 1", errors.New("boom"))
		runQuery(c, context.Background(), "SELECT * FROM pg_stat_activity", nil)
		// Unfiltered queries (and empty SQL) are recorded.
		runQuery(c, context.Background(), "-- name: ListUsers\nSELECT * FROM users", nil)
		runQuery(c, context.Background(), "", nil)

		// Mixed batch: only the unfiltered query is recorded.
		batch := &pgx.Batch{}
		batch.Queue("SELECT 1")
		batch.Queue("-- name: GetOrder\nSELECT * FROM orders")
		ctx := c.TraceBatchStart(context.Background(), nil, pgx.TraceBatchStartData{Batch: batch})
		c.TraceBatchQuery(ctx, nil, pgx.TraceBatchQueryData{
			SQL: "SELECT 1",
			Err: errors.New("filtered batch err"),
		})
		c.TraceBatchQuery(ctx, nil, pgx.TraceBatchQueryData{
			SQL: "-- name: GetOrder\nSELECT * FROM orders",
			Err: errors.New("real batch err"),
		})
		c.TraceBatchEnd(ctx, nil, pgx.TraceBatchEndData{})

		Expect(testutil.ToFloat64(c.requestTotal.With(prometheus.Labels{
			"database": "", "db_operation": "ListUsers",
		}))).To(Equal(1.0))
		Expect(testutil.ToFloat64(c.requestTotal.With(prometheus.Labels{
			"database": "", "db_operation": "unknown",
		}))).To(Equal(1.0))
		Expect(testutil.ToFloat64(c.requestTotal.With(prometheus.Labels{
			"database": "", "db_operation": "GetOrder",
		}))).To(Equal(1.0))
		Expect(testutil.ToFloat64(c.errorsTotal.With(prometheus.Labels{
			"database": "", "db_operation": "GetOrder",
		}))).To(Equal(1.0))
		Expect(testutil.CollectAndCount(c.errorsTotal)).To(Equal(1))
		Expect(testutil.CollectAndCount(c.duration)).To(Equal(3))
	})

	It("ignores empty substrings in IgnoreSQLContains", func() {
		c := NewQueryCollector(IgnoreSQLContains("", "SELECT 1"))

		runQuery(c, context.Background(), "-- name: Kept\nSELECT * FROM users", nil)
		runQuery(c, context.Background(), "SELECT 1", nil)

		Expect(testutil.ToFloat64(c.requestTotal.With(prometheus.Labels{
			"database": "", "db_operation": "Kept",
		}))).To(Equal(1.0))
		Expect(testutil.CollectAndCount(c.requestTotal)).To(Equal(1))
	})

	It("safely ignores nil filter functions", func() {
		c := NewQueryCollector(
			WithFilter(nil),
			Ignore(nil),
			AcceptEvent("Query"),
		)

		runQuery(c, context.Background(), "-- name: GetUser\nSELECT 1", nil)
		Expect(testutil.ToFloat64(c.requestTotal.With(prometheus.Labels{
			"database": "", "db_operation": "GetUser",
		}))).To(Equal(1.0))
	})
})
