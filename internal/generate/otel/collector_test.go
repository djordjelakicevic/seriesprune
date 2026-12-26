package otel

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/djordjelakicevic/seriesprune/internal/recommend"
)

// The tests in this file run a real OpenTelemetry Collector, so that we know
// what it does with the config, instead of assuming it. "make test-collector"
// downloads it and sets OTELCOL to its path. Without OTELCOL they are skipped.

func collector(t *testing.T) string {
	t.Helper()
	path := os.Getenv("OTELCOL")
	if path == "" {
		t.Skip("OTELCOL is not set; run make test-collector")
	}
	return path
}

// target pretends to be a program with metrics. From its fourth scrape on, the
// series with id="b" are gone.
type target struct {
	mu      sync.Mutex
	scrapes int
}

func (s *target) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	s.scrapes++
	n := s.scrapes
	s.mu.Unlock()

	line := func(format string, args ...any) { fmt.Fprintf(w, format+"\n", args...) }
	ids := []string{"a", "b"}
	if n >= 4 {
		ids = ids[:1]
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	line("# TYPE requests_total counter")
	for _, id := range ids {
		line(`requests_total{id="%s",code="200"} 10`, id)
	}
	line("# TYPE own_time_total counter")
	for i, id := range ids {
		line(`own_time_total{id="%s"} 10 %d`, id, time.Now().Add(-time.Duration(i+1)*100*time.Millisecond).UnixMilli())
	}
	for _, name := range []string{"count_used", "buckets_used"} {
		line("# TYPE %s histogram", name)
		for _, id := range ids {
			line(`%s_bucket{id="%s",le="1"} 3`, name, id)
			line(`%s_bucket{id="%s",le="+Inf"} 5`, name, id)
			line(`%s_sum{id="%s"} 7`, name, id)
			line(`%s_count{id="%s"} 5`, name, id)
		}
	}
	line("# TYPE unused_seconds histogram\nunused_seconds_bucket{le=\"+Inf\"} 1\nunused_seconds_sum 1\nunused_seconds_count 1")
	line("# TYPE both_used summary\nboth_used{quantile=\"0.5\"} 1\nboth_used_sum 8\nboth_used_count 9")
	line("# TYPE unused gauge\nunused 1")
	line("loose_count 1\nloose_sum 1")
	line("# TYPE untouched gauge\nuntouched{id=\"a\"} 4\nuntouched{id=\"b\"} 6")
}

// sink receives what the collector sends: one list of samples per scrape.
type sink chan []string

func (s sink) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	type point struct {
		Attributes []struct {
			Key   string
			Value struct{ StringValue string }
		}
		AsDouble     *float64
		AsInt        string
		Count        string
		Sum          float64
		BucketCounts []string
		Flags        int
	}
	type points struct{ DataPoints []point }
	var body struct {
		ResourceMetrics []struct {
			ScopeMetrics []struct {
				Metrics []struct {
					Name                           string
					Gauge, Sum, Histogram, Summary points
				}
			}
		}
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	samples := []string{}
	for _, resource := range body.ResourceMetrics {
		for _, scope := range resource.ScopeMetrics {
			for _, m := range scope.Metrics {
				if m.Name == "up" || strings.HasPrefix(m.Name, "scrape_") {
					continue
				}
				for _, p := range slices.Concat(m.Gauge.DataPoints, m.Sum.DataPoints, m.Histogram.DataPoints, m.Summary.DataPoints) {
					text := m.Name
					for _, a := range p.Attributes {
						text += fmt.Sprintf(" %s=%s", a.Key, a.Value.StringValue)
					}
					switch {
					case p.Flags != 0:
						text += " ended"
					case p.AsDouble != nil:
						text += fmt.Sprintf(" %g", *p.AsDouble)
					case p.AsInt != "":
						text += " " + p.AsInt
					default:
						text += fmt.Sprintf(" count %s sum %g buckets %s", p.Count, p.Sum, strings.Join(p.BucketCounts, "+"))
					}
					samples = append(samples, text)
				}
			}
		}
	}
	slices.Sort(samples)
	s <- samples
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprint(w, "{}")
}

// writeConfig writes the generated config, and a second file with the rest that
// a collector needs. It returns the options to use both.
func writeConfig(t *testing.T, r recommend.Report, targetURL, sinkURL string) []string {
	t.Helper()
	var generated strings.Builder
	if _, ok, err := Write(&generated, r); err != nil || !ok {
		t.Fatalf("Write() = %v, %v", ok, err)
	}
	rest := fmt.Sprintf(`
receivers:
  prometheus:
    config:
      scrape_configs:
        - job_name: test
          scrape_interval: 1s
          scrape_timeout: 1s
          static_configs: [{targets: [%q]}]
exporters:
  otlp_http: {endpoint: %q, encoding: json, compression: none}
service:
  telemetry: {metrics: {level: none}}
  pipelines:
    metrics:
      receivers: [prometheus]
      processors: [filter/seriesprune, transform/seriesprune, filter/seriesprune-histograms]
      exporters: [otlp_http]
`, strings.TrimPrefix(targetURL, "http://"), sinkURL)
	var options []string
	for name, text := range map[string]string{"rest.yaml": rest, "generated.yaml": generated.String()} {
		path := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		options = append(options, "--config", path)
	}
	return options
}

func TestCollectorResults(t *testing.T) {
	t.Parallel()
	program := collector(t)
	received := make(sink, 100)
	targetServer, sinkServer := httptest.NewServer(&target{}), httptest.NewServer(received)
	defer targetServer.Close()
	defer sinkServer.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	var log strings.Builder
	cmd := exec.CommandContext(ctx, program, writeConfig(t, example, targetServer.URL, sinkServer.URL)...)
	cmd.Stdout, cmd.Stderr = &log, &log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stopped := make(chan struct{})
	go func() {
		_ = cmd.Wait() // it gets killed below, so there is always an error
		cancel()       // if it stops by itself, don't wait for it any longer
		close(stopped)
	}()
	var got [][]string
	for len(got) < 5 && ctx.Err() == nil {
		select {
		case samples := <-received:
			got = append(got, samples)
		case <-ctx.Done():
		}
	}
	cancel()
	<-stopped // from here on, nothing writes to log any more
	if len(got) < 5 {
		t.Fatalf("only %d scrapes arrived:\n%s", len(got), log.String())
	}
	if strings.Contains(log.String(), "failed to") {
		t.Errorf("the collector reports errors:\n%s", log.String())
	}

	both := []string{
		"both_used_count 9",
		"both_used_sum 8",
		"buckets_used count 10 sum 14 buckets 6+4",
		"count_used_count 10",
		"loose_count 1",
		"own_time_total 20",
		"requests_total code=200 20",
		"untouched id=a 4",
		"untouched id=b 6",
	}
	one := []string{
		"both_used_count 9",
		"both_used_sum 8",
		"buckets_used count 5 sum 7 buckets 3+2",
		"count_used_count 5",
		"loose_count 1",
		"own_time_total 10",
		"requests_total code=200 10",
		"untouched id=a 4",
		"untouched id=b 6",
	}
	for i, want := range [][]string{both, both, both, one, one} {
		if !slices.Equal(got[i], want) {
			t.Errorf("scrape %d:\ngot  %s\nwant %s", i+1, strings.Join(got[i], "\n     "), strings.Join(want, "\n     "))
		}
	}
}

// The collector must accept names with characters that mean something in YAML,
// in its expressions or in its config.
func TestCollectorAcceptsUnusualNames(t *testing.T) {
	t.Parallel()
	program := collector(t)
	const name = "a\"b\\c: # ${env:HOME} 'd' é"
	r := recommend.Report{
		DropMetrics: []recommend.MetricDrop{
			{Name: name, Metrics: []string{name}},
			{Name: "x" + name, Metrics: []string{"x" + name}, StillUsed: []string{"x" + name + "_count"}},
		},
		DropLabels: []recommend.LabelDrop{{Name: "y" + name, Metrics: []string{"y" + name}, Labels: []string{name}}},
	}
	args := append([]string{"validate"}, writeConfig(t, r, "http://localhost:1", "http://localhost:1")...)
	if out, err := exec.CommandContext(t.Context(), program, args...).CombinedOutput(); err != nil {
		t.Errorf("validate: %v\n%s", err, out)
	}
}
