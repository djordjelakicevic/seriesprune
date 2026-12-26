package otel

import (
	"flag"
	"os"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/djordjelakicevic/seriesprune/internal/recommend"
)

var update = flag.Bool("update", false, "rewrite the golden files")

// example has every kind of change. The metrics are those of the fake target in
// collector_test.go.
var example = recommend.Report{
	Time: "2026-01-02",
	DropMetrics: []recommend.MetricDrop{
		{Name: "unused", Metrics: []string{"unused"}, Series: 1},
		{Name: "unused_seconds", Metrics: []string{"unused_seconds_bucket", "unused_seconds_count", "unused_seconds_sum"}, Series: 4},
		{Name: "loose", Metrics: []string{"loose_sum"}, Series: 1, StillUsed: []string{"loose_count"}},
		{Name: "count_used", Metrics: []string{"count_used_bucket", "count_used_sum"}, Series: 6, StillUsed: []string{"count_used_count"}},
		{Name: "both_used", Metrics: []string{"both_used"}, Series: 1, StillUsed: []string{"both_used_count", "both_used_sum"}},
		{Name: "buckets_used", Metrics: []string{"buckets_used_count", "buckets_used_sum"}, Series: 4, StillUsed: []string{"buckets_used_bucket"}},
	},
	DropLabels: []recommend.LabelDrop{
		{Name: "requests_total", Type: "counter", Metrics: []string{"requests_total"}, Labels: []string{"id"}},
		{Name: "own_time_total", Type: "counter", Metrics: []string{"own_time_total"}, Labels: []string{"id"}},
		{Name: "count_used", Type: "histogram", Metrics: []string{"count_used_count"}, Labels: []string{"id"}},
		{Name: "buckets_used", Type: "histogram", Metrics: []string{"buckets_used_bucket"}, Labels: []string{"id"}},
	},
}

func TestGolden(t *testing.T) {
	const golden = "testdata/collector.golden.yaml"
	var got strings.Builder
	skipped, ok, err := Write(&got, example)
	if err != nil || !ok {
		t.Fatalf("Write() = %v, %v", ok, err)
	}
	if want := (Skipped{Metrics: 2, Series: 4}); skipped != want {
		t.Errorf("skipped %+v, want %+v", skipped, want)
	}
	if *update {
		if err := os.WriteFile(golden, []byte(got.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if got.String() != string(want) {
		t.Errorf("the config differs from %s; run with -update and review the diff", golden)
	}
}

func TestOnlyWhatIsNeeded(t *testing.T) {
	tests := []struct {
		name   string
		report recommend.Report
		want   []string // the processors
	}{
		{"nothing", recommend.Report{}, nil},
		{"only parts that have to stay", recommend.Report{DropMetrics: example.DropMetrics[5:]}, nil},
		{"metrics", recommend.Report{DropMetrics: example.DropMetrics[:1]}, []string{filterName}},
		{"labels", recommend.Report{DropLabels: example.DropLabels[:1]}, []string{filterName, transformName}},
		{"buckets", recommend.Report{DropMetrics: example.DropMetrics[4:5]}, []string{filterName, transformName, histogramsName}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out strings.Builder
			_, ok, err := Write(&out, tt.report)
			if err != nil || ok != (tt.want != nil) || ok != (out.Len() > 0) {
				t.Fatalf("Write() = %v, %v, with %d bytes", ok, err, out.Len())
			}
			var config struct{ Processors map[string]any }
			if err := yaml.Unmarshal([]byte(out.String()), &config); err != nil {
				t.Fatal(err)
			}
			for _, name := range tt.want {
				if config.Processors[name] == nil {
					t.Errorf("%s is missing", name)
				}
			}
			if len(config.Processors) != len(tt.want) {
				t.Errorf("got %d processors, want %q", len(config.Processors), tt.want)
			}
			if ok && !strings.Contains(out.String(), "[memory_limiter, "+strings.Join(tt.want, ", ")+", batch]") {
				t.Error("the comment doesn't name the processors in the right order")
			}
		})
	}
}

// Metric names can contain any character. None may end the string that it is
// in, or read an environment variable of the collector.
func TestQuote(t *testing.T) {
	if got, want := quote("a\"b\\c\n${env:TOKEN}"), `"a\"b\\c\n$${env:TOKEN}"`; got != want {
		t.Errorf("quote() = %s, want %s", got, want)
	}
}
