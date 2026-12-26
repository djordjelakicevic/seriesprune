package promop

import (
	"flag"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/djordjelakicevic/seriesprune/internal/recommend"
)

var update = flag.Bool("update", false, "rewrite the golden files")

func TestMetrics(t *testing.T) {
	drop, skipped := Metrics(recommend.Report{DropMetrics: []recommend.MetricDrop{
		{Name: "unused", Metrics: []string{"unused"}},
		{Name: "all", Metrics: []string{"all_bucket", "all_count", "all_sum"}},
		{Name: "count_used", Metrics: []string{"count_used_bucket", "count_used_sum"}, StillUsed: []string{"count_used_count"}},
		{Name: "buckets_used", Metrics: []string{"buckets_used_count"}, StillUsed: []string{"buckets_used_bucket"}},
		{Name: "summary", Metrics: []string{"summary"}, StillUsed: []string{"summary_count"}},
	}})
	if want := []string{"all_bucket", "all_count", "all_sum", "count_used_bucket", "summary", "unused"}; !slices.Equal(drop, want) {
		t.Errorf("drop %q, want %q", drop, want)
	}
	if want := []string{"buckets_used_count", "count_used_sum"}; !slices.Equal(skipped, want) {
		t.Errorf("skipped %q, want %q", skipped, want)
	}
}

func TestWrite(t *testing.T) {
	const golden = "testdata/relabelings.golden.yaml"
	metrics := map[string][]string{
		"node-exporter": {"node_b", "node_a"},
		"odd\nname":     {`a.b"c\d`},
	}
	var got strings.Builder
	if err := Write(&got, "2026-01-02", metrics); err != nil {
		t.Fatal(err)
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

	// The expressions must fit exactly the metrics that they are made from.
	decoder := yaml.NewDecoder(strings.NewReader(got.String()))
	for _, job := range []string{"node-exporter", "odd\nname"} {
		var part struct {
			MetricRelabelings []struct {
				Action       string
				SourceLabels []string `yaml:"sourceLabels"`
				Regex        string
			} `yaml:"metricRelabelings"`
		}
		if err := decoder.Decode(&part); err != nil {
			t.Fatal(err)
		}
		if len(part.MetricRelabelings) != 1 || part.MetricRelabelings[0].Action != "drop" {
			t.Fatalf("%q: got %+v", job, part)
		}
		regex := regexp.MustCompile("^(?:" + part.MetricRelabelings[0].Regex + ")$") // as Prometheus does it
		for _, name := range metrics[job] {
			if !regex.MatchString(name) {
				t.Errorf("%s doesn't fit %s", regex, name)
			}
		}
		for _, other := range []string{"node_a_total", "a_b", "aXb\"c\\d", "", " node_b"} {
			if regex.MatchString(other) {
				t.Errorf("%s also fits %q", regex, other)
			}
		}
	}
}
