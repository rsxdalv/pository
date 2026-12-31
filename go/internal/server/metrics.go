package server

import (
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/rsxdalv/pository/go/internal/js"
)

type metrics struct {
	mu                  sync.Mutex
	total, errors       int
	methods             []string
	byMethod            map[string]int
	byStatus            map[int]int
	upload, download    float64
	latencySum, samples float64
}

func newMetrics() *metrics { return &metrics{byMethod: map[string]int{}, byStatus: map[int]int{}} }

func (m *metrics) track(method string, status int, latency, bytes float64, upload bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.total++
	if _, ok := m.byMethod[method]; !ok {
		m.methods = append(m.methods, method)
	}
	m.byMethod[method]++
	m.byStatus[status]++
	if !math.IsNaN(latency) {
		m.latencySum += latency
		m.samples++
	}
	if status >= 400 {
		m.errors++
	}
	if upload {
		m.upload += bytes
	} else {
		m.download += bytes
	}
}

func (s *Server) serveMetrics(c *request) {
	totalSize, count, err := s.storage.StorageStats()
	if err != nil {
		c.thrown(err)
		return
	}
	m := s.metrics
	var b strings.Builder
	head := func(name, help, kind string) {
		b.WriteString("# HELP " + name + " " + help + "\n# TYPE " + name + " " + kind + "\n")
	}
	value := func(name, v string) { b.WriteString(name + " " + v + "\n") }
	metric := func(name, help, kind, v string) {
		head(name, help, kind)
		value(name, v)
	}

	m.mu.Lock()
	metric("pository_requests_total", "Total number of requests", "counter", strconv.Itoa(m.total))
	head("pository_requests_by_method", "Requests by HTTP method", "counter")
	for _, k := range m.methods {
		value(`pository_requests_by_method{method="`+k+`"}`, strconv.Itoa(m.byMethod[k]))
	}
	head("pository_requests_by_status", "Requests by status code", "counter")
	statuses := make([]int, 0, len(m.byStatus))
	for k := range m.byStatus {
		statuses = append(statuses, k)
	}
	sort.Ints(statuses)
	for _, k := range statuses {
		value(`pository_requests_by_status{status="`+strconv.Itoa(k)+`"}`, strconv.Itoa(m.byStatus[k]))
	}
	metric("pository_errors_total", "Total number of errors", "counter", strconv.Itoa(m.errors))
	metric("pository_upload_bytes_total", "Total bytes uploaded", "counter", js.FormatNumber(m.upload))
	metric("pository_download_bytes_total", "Total bytes downloaded", "counter", js.FormatNumber(m.download))
	average := 0.0
	if m.samples > 0 {
		average = m.latencySum / m.samples
	}
	metric("pository_request_latency_ms_avg", "Average request latency", "gauge", strconv.FormatFloat(average, 'f', 2, 64))
	m.mu.Unlock()

	metric("pository_storage_bytes_total", "Total storage used", "gauge", js.FormatNumber(totalSize))
	metric("pository_packages_total", "Total number of packages", "gauge", strconv.Itoa(count))
	c.write(200, "text/plain; version=0.0.4", []byte(b.String()))
}
