package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/pprof"
	"os"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

var (
	requests  = promauto.NewCounterVec(prometheus.CounterOpts{Name: "telemetry_requests_total", Help: "Completed analyze requests by HTTP status."}, []string{"status"})
	latency   = promauto.NewHistogram(prometheus.HistogramOpts{Name: "telemetry_request_duration_seconds", Help: "Analyze latency including queueing.", Buckets: []float64{.001, .005, .01, .025, .05, .1, .25, .5, 1, 3}})
	anomalies = promauto.NewCounter(prometheus.CounterOpts{Name: "telemetry_anomalies_total", Help: "New samples detected as anomalous."})
	evaluated = promauto.NewCounter(prometheus.CounterOpts{Name: "telemetry_evaluated_total", Help: "New samples with a complete reference window."})
	hits      = promauto.NewCounter(prometheus.CounterOpts{Name: "telemetry_cache_hits_total", Help: "Previously computed results served."})
	gaugeRPS  = promauto.NewGauge(prometheus.GaugeOpts{Name: "telemetry_observed_rps", Help: "Last new input RPS handled by this replica."})
	gaugeCPU  = promauto.NewGauge(prometheus.GaugeOpts{Name: "telemetry_observed_cpu_percent", Help: "Last new input CPU percentage handled by this replica."})
	forecast  = promauto.NewGauge(prometheus.GaugeOpts{Name: "telemetry_forecast_rps", Help: "Last computed forecast on this replica."})
)

type reply struct {
	out outcome
	err error
}
type job struct {
	ctx   context.Context
	event sample
	done  chan reply
}

func work(queue <-chan job, store *redisStore) {
	defer store.close()
	for j := range queue {
		if j.ctx.Err() != nil {
			continue
		}
		out, err := store.process(j.ctx, j.event)
		if err == nil {
			if out.cacheHit {
				hits.Inc()
			}
			if out.fresh {
				gaugeRPS.Set(float64(*j.event.RPS))
				gaugeCPU.Set(*j.event.CPU)
				if out.result.Anomaly != nil {
					evaluated.Inc()
					forecast.Set(*out.result.Forecast)
					if *out.result.Anomaly {
						anomalies.Inc()
						log.Printf("anomaly timestamp=%s rps=%d forecast=%.2f", j.event.Timestamp.Format(time.RFC3339Nano), *j.event.RPS, *out.result.Forecast)
					}
				}
			}
		}
		j.done <- reply{out, err}
	}
}

func analyzeHandler(queue chan<- job) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		status := "200"
		defer func() { requests.WithLabelValues(status).Inc(); latency.Observe(time.Since(start).Seconds()) }()
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		var event sample
		if err := decoder.Decode(&event); err != nil || !event.valid() || decoder.Decode(new(any)) != io.EOF {
			status = "400"
			http.Error(w, "expected one JSON object with timestamp, cpu (0..100) and nonnegative integer rps", 400)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		j := job{ctx, event, make(chan reply, 1)}
		select {
		case queue <- j:
		case <-ctx.Done():
			status = "503"
			http.Error(w, "analysis queue unavailable", 503)
			return
		}
		select {
		case res := <-j.done:
			if res.err != nil {
				status = "503"
				http.Error(w, "Redis unavailable", 503)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.Write(res.out.data)
		case <-ctx.Done():
			status = "503"
			http.Error(w, "analysis timed out", 503)
		}
	}
}

func env(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

func main() {
	addr, password := env("REDIS_ADDR", "127.0.0.1:6379"), os.Getenv("REDIS_PASSWORD")
	queue := make(chan job, 128)
	for i := 0; i < 8; i++ {
		go work(queue, &redisStore{address: addr, password: password, snapshotOnly: os.Getenv("RESULT_CACHE") == "off"})
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ready", func(w http.ResponseWriter, r *http.Request) {
		store := redisStore{address: addr, password: password}
		defer store.close()
		if err := store.connect(r.Context()); err == nil {
			if pong, err := store.command("PING"); err == nil && pong == "PONG" {
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		http.Error(w, "Redis unavailable", http.StatusServiceUnavailable)
	})
	if listen := os.Getenv("PPROF_ADDR"); listen != "" {
		debugMux := http.NewServeMux()
		debugMux.HandleFunc("/debug/pprof/", pprof.Index)
		debugMux.HandleFunc("/debug/pprof/profile", pprof.Profile)
		go func() { log.Print(http.ListenAndServe(listen, debugMux)) }()
	}
	mux.HandleFunc("POST /analyze", analyzeHandler(queue))
	mux.Handle("GET /metrics", promhttp.Handler())
	srv := http.Server{Addr: env("HTTP_ADDR", ":8080"), Handler: mux, ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second, IdleTimeout: 60 * time.Second}
	log.Printf("listening on %s", srv.Addr)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}
