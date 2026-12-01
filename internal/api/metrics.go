package api

import (
	"log/slog"
	"net/http"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"ledge/internal/ledger"
)

var reqSeq atomic.Uint64

type metrics struct {
	reg      *prometheus.Registry
	requests *prometheus.CounterVec
	latency  *prometheus.HistogramVec
}

// newMetrics builds a per-router registry (HTTP + pool stats) merged with the
// default registry (Go runtime, process, ledger counters) at scrape time.
func newMetrics(svc *ledger.Service) *metrics {
	m := &metrics{
		reg: prometheus.NewRegistry(),
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "ledge_http_requests_total", Help: "HTTP requests by route and status.",
		}, []string{"method", "route", "status"}),
		latency: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "ledge_http_request_duration_seconds", Help: "HTTP request latency.",
			Buckets: prometheus.ExponentialBuckets(0.0005, 2, 14),
		}, []string{"method", "route"}),
	}
	m.reg.MustRegister(m.requests, m.latency)
	for name, f := range map[string]func() float64{
		"ledge_db_pool_total_conns":    func() float64 { return float64(svc.PoolStat().TotalConns()) },
		"ledge_db_pool_acquired_conns": func() float64 { return float64(svc.PoolStat().AcquiredConns()) },
		"ledge_db_pool_idle_conns":     func() float64 { return float64(svc.PoolStat().IdleConns()) },
		"ledge_db_pool_max_conns":      func() float64 { return float64(svc.PoolStat().MaxConns()) },
		"ledge_db_pool_acquire_wait_seconds_total": func() float64 {
			return svc.PoolStat().AcquireDuration().Seconds()
		},
		"ledge_db_pool_empty_acquire_total": func() float64 { return float64(svc.PoolStat().EmptyAcquireCount()) },
	} {
		m.reg.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: name, Help: name}, f))
	}
	return m
}

func (m *metrics) handler() http.Handler {
	return promhttp.HandlerFor(prometheus.Gatherers{prometheus.DefaultGatherer, m.reg}, promhttp.HandlerOpts{})
}

func (m *metrics) observe() gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()
		route := c.FullPath()
		if route == "" {
			route = "unmatched"
		}
		status := c.Writer.Status()
		d := time.Since(start)
		m.requests.WithLabelValues(c.Request.Method, route, strconv.Itoa(status)).Inc()
		m.latency.WithLabelValues(c.Request.Method, route).Observe(d.Seconds())
		level := slog.LevelInfo
		if status >= 500 {
			level = slog.LevelError
		}
		slog.Log(c.Request.Context(), level, "http",
			"request_id", c.GetString("request_id"), "method", c.Request.Method, "route", route,
			"status", status, "duration_ms", float64(d.Microseconds())/1000)
	}
}
