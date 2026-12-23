package pgxprom

import (
	"slices"
	"sync"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
)

var _ prometheus.Collector = (*PoolCollector)(nil)

// PoolCollector is a Prometheus pool collector for pgx metrics.
type PoolCollector struct {
	mu                       sync.RWMutex
	acquireConns             *prometheus.Desc
	canceledAcquiresTotal    *prometheus.Desc
	constructingConns        *prometheus.Desc
	emptyAcquiresTotal       *prometheus.Desc
	idleConns                *prometheus.Desc
	maxConns                 *prometheus.Desc
	totalConns               *prometheus.Desc
	newConnectionsTotal      *prometheus.Desc
	maxLifetimeDestroysTotal *prometheus.Desc
	maxIdleDestroysTotal     *prometheus.Desc
	pools                    []*pgxpool.Pool
}

// NewPoolCollector returns a new [PoolCollector] configured with the given options.
func NewPoolCollector(opts ...PoolOption) *PoolCollector {
	cfg := newPoolConfig(opts...)
	labels := []string{"database"}

	fqdn := func(v string) string {
		return prometheus.BuildFQName(cfg.namespace, cfg.subsystem, v)
	}

	return &PoolCollector{
		acquireConns: prometheus.NewDesc(fqdn("acquire_connections"),
			"Number of connections currently in the process of being acquired.", labels, cfg.constLabels),
		canceledAcquiresTotal: prometheus.NewDesc(fqdn("canceled_acquires_total"),
			"Total number of connection acquires that were canceled.", labels, cfg.constLabels),
		constructingConns: prometheus.NewDesc(fqdn("constructing_connections"),
			"Number of connections currently in the process of being constructed.", labels, cfg.constLabels),
		emptyAcquiresTotal: prometheus.NewDesc(fqdn("empty_acquires_total"),
			"Total number of connection acquires that waited on an empty pool.", labels, cfg.constLabels),
		idleConns: prometheus.NewDesc(fqdn("idle_connections"),
			"Number of idle connections in the pool.", labels, cfg.constLabels),
		maxConns: prometheus.NewDesc(fqdn("max_connections"),
			"Maximum number of connections allowed in the pool.", labels, cfg.constLabels),
		totalConns: prometheus.NewDesc(fqdn("total_connections"),
			"Total number of connections in the pool.", labels, cfg.constLabels),
		newConnectionsTotal: prometheus.NewDesc(fqdn("new_connections_total"),
			"Total number of new connections created.", labels, cfg.constLabels),
		maxLifetimeDestroysTotal: prometheus.NewDesc(fqdn("max_lifetime_destroys_total"),
			"Total number of connections destroyed due to MaxLifetime.", labels, cfg.constLabels),
		maxIdleDestroysTotal: prometheus.NewDesc(fqdn("max_idle_destroys_total"),
			"Total number of connections destroyed due to MaxIdleTime.", labels, cfg.constLabels),
	}
}

// Add appends the pool to the collector.
func (p *PoolCollector) Add(pool *pgxpool.Pool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pools = append(p.pools, pool)
}

// Remove removes the pool from the collector.
func (p *PoolCollector) Remove(pool *pgxpool.Pool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pools = slices.DeleteFunc(p.pools, func(elem *pgxpool.Pool) bool {
		return pool == elem
	})
}

// Describe implements [prometheus.Collector].
func (p *PoolCollector) Describe(descs chan<- *prometheus.Desc) {
	descs <- p.acquireConns
	descs <- p.canceledAcquiresTotal
	descs <- p.constructingConns
	descs <- p.emptyAcquiresTotal
	descs <- p.idleConns
	descs <- p.maxConns
	descs <- p.totalConns
	descs <- p.newConnectionsTotal
	descs <- p.maxLifetimeDestroysTotal
	descs <- p.maxIdleDestroysTotal
}

// Collect implements [prometheus.Collector].
func (p *PoolCollector) Collect(metrics chan<- prometheus.Metric) {
	p.mu.RLock()
	defer p.mu.RUnlock()

	for _, pool := range p.pools {
		var (
			stats  = pool.Stat()
			labels = []string{pool.Config().ConnConfig.Database}
		)

		metrics <- prometheus.MustNewConstMetric(p.acquireConns, prometheus.GaugeValue, float64(stats.AcquiredConns()), labels...)
		metrics <- prometheus.MustNewConstMetric(p.canceledAcquiresTotal, prometheus.CounterValue, float64(stats.CanceledAcquireCount()), labels...)
		metrics <- prometheus.MustNewConstMetric(p.constructingConns, prometheus.GaugeValue, float64(stats.ConstructingConns()), labels...)
		metrics <- prometheus.MustNewConstMetric(p.emptyAcquiresTotal, prometheus.CounterValue, float64(stats.EmptyAcquireCount()), labels...)
		metrics <- prometheus.MustNewConstMetric(p.idleConns, prometheus.GaugeValue, float64(stats.IdleConns()), labels...)
		metrics <- prometheus.MustNewConstMetric(p.maxConns, prometheus.GaugeValue, float64(stats.MaxConns()), labels...)
		metrics <- prometheus.MustNewConstMetric(p.totalConns, prometheus.GaugeValue, float64(stats.TotalConns()), labels...)
		metrics <- prometheus.MustNewConstMetric(p.newConnectionsTotal, prometheus.CounterValue, float64(stats.NewConnsCount()), labels...)
		metrics <- prometheus.MustNewConstMetric(p.maxLifetimeDestroysTotal, prometheus.CounterValue, float64(stats.MaxLifetimeDestroyCount()), labels...)
		metrics <- prometheus.MustNewConstMetric(p.maxIdleDestroysTotal, prometheus.CounterValue, float64(stats.MaxIdleDestroyCount()), labels...)
	}
}
