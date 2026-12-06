// Package metrics holds the Prometheus instruments of a serving any-rag
// process. A nil *Metrics is valid and records nothing, so local commands and
// tests run without it. No label carries a tenant, user, collection or
// document: cardinality stays bounded by routes, job kinds and embedder names.
package metrics

import (
	"context"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// JobCount is the number of jobs of one kind in one state.
type JobCount struct {
	Kind, Status string
	N            int
}

// Metrics owns the registry and the instruments.
type Metrics struct {
	reg       *prometheus.Registry
	requests  *prometheus.CounterVec
	reqDur    *prometheus.HistogramVec
	jobDur    *prometheus.HistogramVec
	jobFail   *prometheus.CounterVec
	embedDur  *prometheus.HistogramVec
	embedErr  *prometheus.CounterVec
	searchDur *prometheus.HistogramVec
}

// New builds the registry with the Go and process collectors and the build
// info gauge for version and commit.
func New(version, commit string) *Metrics {
	m := &Metrics{reg: prometheus.NewRegistry()}
	m.requests = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "anyrag_http_requests_total", Help: "HTTP requests by route pattern, method and status class."}, []string{"route", "method", "code"})
	m.reqDur = prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "anyrag_http_request_duration_seconds", Help: "HTTP request duration by route pattern, method and status class.", Buckets: prometheus.DefBuckets}, []string{"route", "method", "code"})
	m.jobDur = prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "anyrag_job_duration_seconds", Help: "Job handler duration by kind.", Buckets: prometheus.ExponentialBuckets(0.01, 4, 8)}, []string{"kind"})
	m.jobFail = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "anyrag_job_failures_total", Help: "Job handler runs that returned an error, by kind."}, []string{"kind"})
	m.embedDur = prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "anyrag_embedder_request_duration_seconds", Help: "Embedder request duration by embedder name.", Buckets: prometheus.ExponentialBuckets(0.005, 4, 8)}, []string{"embedder"})
	m.embedErr = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "anyrag_embedder_errors_total", Help: "Embedder requests that failed, by embedder name."}, []string{"embedder"})
	m.searchDur = prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "anyrag_search_duration_seconds", Help: "Search duration by method set.", Buckets: prometheus.DefBuckets}, []string{"methods"})
	build := prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "anyrag_build_info", Help: "Build information; the value is always 1."}, []string{"version", "commit"})
	build.WithLabelValues(version, commit).Set(1)
	m.reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		m.requests, m.reqDur, m.jobDur, m.jobFail, m.embedDur, m.embedErr, m.searchDur, build)
	return m
}

// Handler serves the registry in the Prometheus text format.
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.reg, promhttp.HandlerOpts{})
}

// HTTP records every request of next under the route pattern the mux matched
// (never the raw path); a request no route claims is "unmatched".
func (m *Metrics) HTTP(next http.Handler) http.Handler {
	if m == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusWriter{ResponseWriter: w, code: http.StatusOK}
		next.ServeHTTP(rec, r)
		route := r.Pattern
		if route == "" {
			route = "unmatched"
		}
		l := []string{route, r.Method, strconv.Itoa(rec.code/100) + "xx"}
		m.requests.WithLabelValues(l...).Inc()
		m.reqDur.WithLabelValues(l...).Observe(time.Since(start).Seconds())
	})
}

type statusWriter struct {
	http.ResponseWriter
	code int
}

func (s *statusWriter) WriteHeader(c int) {
	s.code = c
	s.ResponseWriter.WriteHeader(c)
}

// Unwrap lets http.ResponseController reach the real writer (flushing).
func (s *statusWriter) Unwrap() http.ResponseWriter { return s.ResponseWriter }

// Flush keeps streaming handlers working through the wrapper.
func (s *statusWriter) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Job records one handler run of the given kind.
func (m *Metrics) Job(kind string, d time.Duration, err error) {
	if m == nil {
		return
	}
	m.jobDur.WithLabelValues(kind).Observe(d.Seconds())
	if err != nil {
		m.jobFail.WithLabelValues(kind).Inc()
	}
}

// Embed records one embedder request.
func (m *Metrics) Embed(embedder string, d time.Duration, err error) {
	if m == nil {
		return
	}
	m.embedDur.WithLabelValues(embedder).Observe(d.Seconds())
	if err != nil {
		m.embedErr.WithLabelValues(embedder).Inc()
	}
}

// Search records one search of the given method set (sorted, joined with +).
func (m *Metrics) Search(methods string, d time.Duration) {
	if m == nil {
		return
	}
	m.searchDur.WithLabelValues(methods).Observe(d.Seconds())
}

// jobsTTL is how long one count query serves scrapes.
const jobsTTL = 5 * time.Second

// TrackJobs registers anyrag_jobs, a gauge by kind and state read through
// count; the result is cached for a few seconds so scrapes stay cheap, and a
// failing query exposes no sample.
func (m *Metrics) TrackJobs(count func(context.Context) ([]JobCount, error)) {
	if m == nil {
		return
	}
	m.reg.MustRegister(&jobsCollector{count: count, desc: prometheus.NewDesc("anyrag_jobs", "Jobs by kind and state.", []string{"kind", "state"}, nil)})
}

type jobsCollector struct {
	count func(context.Context) ([]JobCount, error)
	desc  *prometheus.Desc
	mu    sync.Mutex
	at    time.Time
	last  []JobCount
}

func (c *jobsCollector) Describe(ch chan<- *prometheus.Desc) { ch <- c.desc }

func (c *jobsCollector) Collect(ch chan<- prometheus.Metric) {
	c.mu.Lock()
	if time.Since(c.at) > jobsTTL {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		counts, err := c.count(ctx)
		cancel()
		c.last = nil
		if err == nil {
			c.last = counts
		}
		c.at = time.Now()
	}
	last := c.last
	c.mu.Unlock()
	for _, jc := range last {
		ch <- prometheus.MustNewConstMetric(c.desc, prometheus.GaugeValue, float64(jc.N), jc.Kind, jc.Status)
	}
}
