package utils

import (
	"context"
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/redis/go-redis/v9"
)

// 100 µs to 30 s. Slower than the top bucket shows as exactly the top bucket,
// so it has to be above the worst wait for Redis.
var latencyBuckets = prometheus.ExponentialBucketsRange(0.0001, 30, 20)

var (
	HTTPRequestDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "abacus_http_request_duration_seconds",
		Help:    "End-to-end HTTP request latency per route, method, and status class.",
		Buckets: latencyBuckets,
	}, []string{"method", "route", "status"})

	redisDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "abacus_redis_cmd_duration_seconds",
		Help:    "Redis command latency, by pool and command name.",
		Buckets: latencyBuckets,
	}, []string{"pool", "cmd"})

	redisErrors = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "abacus_redis_cmd_errors_total",
		Help: "Redis command errors (excludes redis.Nil), by pool and command.",
	}, []string{"pool", "cmd"})

	SSEClientDrops = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "abacus_sse_client_drops_total",
		Help: "SSE client channels evicted because they were full (slow consumer).",
	})
)

// InitPrometheus serves the metrics on addr, where Fly collects them every 15
// seconds (see [metrics] in fly.toml).
func InitPrometheus(ctx context.Context, addr string, client *redis.Client) {
	registry := prometheus.NewRegistry()
	registry.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		HTTPRequestDuration, redisDuration, redisErrors, SSEClientDrops,
	)

	// These are read when the metrics are collected.
	gauge := func(name, help string, value func() float64) {
		registry.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: name, Help: help}, value))
	}

	counter := func(name, help string, value func() float64) {
		registry.MustRegister(prometheus.NewCounterFunc(prometheus.CounterOpts{Name: name, Help: help}, value))
	}

	pool := func(name, help string, value func(*redis.PoolStats) uint32) {
		registry.MustRegister(prometheus.NewGaugeFunc(
			prometheus.GaugeOpts{Name: name, Help: help, ConstLabels: prometheus.Labels{"pool": "main"}},
			func() float64 { return float64(value(client.PoolStats())) },
		))
	}

	gauge("abacus_sse_clients_total", "Connected SSE clients across all keys.",
		func() float64 { _, clients := ValueEventServer.Count(); return float64(clients) })

	gauge("abacus_sse_keys_tracked", "Distinct keys with at least one SSE subscriber.",
		func() float64 { keys, _ := ValueEventServer.Count(); return float64(keys) })

	counter("abacus_get_cache_hits_total", "GetCache hits, including cached not-found (cumulative).",
		func() float64 { return float64(GetCacheV.Hits.Load()) })

	counter("abacus_get_cache_misses_total", "GetCache misses (cache fills) actually sent to Redis (cumulative).",
		func() float64 { return float64(GetCacheV.Misses.Load()) })

	counter("abacus_get_cache_evicted_total", "GetCache entries evicted by the sweeper (cumulative).",
		func() float64 { return float64(GetCacheV.Evicted.Load()) })

	gauge("abacus_get_cache_size", "GetCache current entry count.",
		func() float64 { return float64(GetCacheV.Size()) })

	pool("abacus_redis_pool_total_conns", "Total connections in the pool.",
		func(s *redis.PoolStats) uint32 { return s.TotalConns })

	pool("abacus_redis_pool_idle_conns", "Idle connections waiting for work.",
		func(s *redis.PoolStats) uint32 { return s.IdleConns })

	pool("abacus_redis_pool_stale_conns", "Stale connections reaped.",
		func(s *redis.PoolStats) uint32 { return s.StaleConns })

	pool("abacus_redis_pool_hits", "Connection pool hits (cumulative).",
		func(s *redis.PoolStats) uint32 { return s.Hits })

	pool("abacus_redis_pool_misses", "Connection pool misses (cumulative).",
		func(s *redis.PoolStats) uint32 { return s.Misses })

	pool("abacus_redis_pool_timeouts", "Pool wait timeouts (cumulative). Should stay at 0.",
		func(s *redis.PoolStats) uint32 { return s.Timeouts })

	mux := http.NewServeMux()
	mux.Handle("/metrics", promhttp.HandlerFor(registry, promhttp.HandlerOpts{}))
	ServeUntil(ctx, "metrics", addr, mux)
}

// ServeUntil runs a private HTTP server in the background until ctx is done.
func ServeUntil(ctx context.Context, name, addr string, handler http.Handler) {
	srv := &http.Server{Addr: addr, Handler: handler, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		log.Printf("%s listening on %s", name, addr)

		if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			log.Printf("%s server error: %v", name, err)
		}
	}()

	context.AfterFunc(ctx, func() { _ = srv.Close() })
}
