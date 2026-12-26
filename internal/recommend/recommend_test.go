package recommend

import (
	"context"
	"flag"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/prometheus/prometheus/promql/parser"

	"github.com/djordjelakicevic/seriesprune/internal/promql"
	"github.com/djordjelakicevic/seriesprune/internal/source/httpapi"
	"github.com/djordjelakicevic/seriesprune/internal/usage"
)

var update = flag.Bool("update", false, "rewrite the golden files")

// fakeMimir holds series: for each metric, the labels of every series, written
// as "job=a pod=b". It really counts, instead of returning prepared numbers.
type fakeMimir map[string][]string

func (f fakeMimir) LabelNames(_ context.Context, metric string) ([]string, error) {
	var names []string
	for _, series := range f[metric] {
		for _, label := range strings.Fields(series) {
			name, _, _ := strings.Cut(label, "=")
			if !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
	}
	slices.Sort(names)
	return names, nil
}

// Value understands count(m) and count(count without (a, b) (m)). It says that
// one sum of the metric unsteady_total would have fallen.
func (f fakeMimir) Value(_ context.Context, query string) (int, error) {
	if strings.HasPrefix(query, "count(count_over_time(") {
		if _, err := parser.NewParser(parser.Options{}).ParseExpr(query); err != nil {
			return 0, err
		}
		return strings.Count(query, `resets({__name__="unsteady_total"}`), nil
	}
	expr, err := parser.NewParser(parser.Options{}).ParseExpr(query)
	if err != nil {
		return 0, err
	}
	var removed []string
	inner := expr.(*parser.AggregateExpr).Expr
	if by, ok := inner.(*parser.AggregateExpr); ok {
		removed, inner = by.Grouping, by.Expr
	}
	metric := inner.(*parser.VectorSelector).LabelMatchers[0].Value
	if metric == "too_many_total" {
		return 0, httpapi.StatusError{Path: "/api/v1/query", Code: 422}
	}
	left := map[string]bool{}
	for _, series := range f[metric] {
		labels := slices.DeleteFunc(strings.Fields(series), func(label string) bool {
			name, _, _ := strings.Cut(label, "=")
			return slices.Contains(removed, name)
		})
		left[strings.Join(labels, " ")] = true
	}
	return len(left), nil
}

// grid returns a series for every combination of values: grid("job=a", "pod=x,y").
func grid(labels ...string) []string {
	result := []string{""}
	for _, label := range labels {
		name, values, _ := strings.Cut(label, "=")
		var next []string
		for _, series := range result {
			for _, value := range strings.Split(values, ",") {
				next = append(next, strings.TrimSpace(series+" "+name+"="+value))
			}
		}
		result = next
	}
	return result
}

// input builds an Input from the series in f and from queries, by source name.
// Names of recording rules start with "rule:".
func input(t *testing.T, f fakeMimir, queries map[string]string) Input {
	t.Helper()
	in := Input{Series: map[string]int{}, Recorded: map[string]bool{}}
	var names []string
	for name, series := range f {
		in.Series[name] = len(series)
		names = append(names, name)
	}
	var model usage.Model
	for name, query := range queries {
		selectors, err := promql.Analyze(query)
		if err != nil {
			t.Fatal(err)
		}
		source := usage.Source{Kind: usage.Dashboard, Name: name}
		if strings.HasPrefix(name, "rule:") {
			source.Kind = usage.Rule
			in.Recorded[name] = true
		}
		model.Add(source, selectors)
	}
	in.Metrics = model.Metrics(names)
	return in
}

// target are the labels of one scrape target.
var upGrid = grid("job=api", "instance=1,2")

func TestDropLabels(t *testing.T) {
	tests := []struct {
		name   string
		series []string // of the metric x_total
		up     []string // upGrid if nil
		query  string
		want   []string // "drop label,label before>after" or "aggregate ..."
	}{
		{"a label that no query needs", grid("job=api", "instance=1,2", "code=a,b,c"), nil,
			`sum by (instance) (rate(x_total[5m]))`, []string{"drop code 6>2"}},
		{"a needed label stays", grid("job=api", "instance=1,2", "code=a,b,c"), nil,
			`sum by (instance, code) (rate(x_total[5m]))`, nil},
		{"a label in a selector stays", grid("job=api", "instance=1,2", "code=a,b"), nil,
			`sum by (instance) (rate(x_total{code="a"}[5m]))`, nil},
		{"labels that cost nothing stay", grid("job=api", "instance=1,2", "code=a,b", "version=1"), nil,
			`sum by (instance) (rate(x_total[5m]))`, []string{"drop code 4>2"}},
		{"two labels that only save something together",
			[]string{"job=api instance=1 id=1 name=a", "job=api instance=1 id=2 name=b"}, nil,
			`sum by (instance) (rate(x_total[5m]))`, []string{"drop id,name 2>1"}},
		{"instances need adding up across targets", grid("job=api", "instance=1,2", "code=a,b,c"), nil,
			`sum by (job) (rate(x_total[5m]))`, []string{"drop code 6>2", "aggregate instance 2>1"}},
		{"the query shows every label", grid("job=api", "instance=1", "code=a,b"), nil, `x_total`, nil},
		{"the query looks at single series", grid("job=api", "instance=1", "code=a,b"), nil, `max by (instance) (x_total)`, nil},
		{"targets that differ in their path",
			grid("job=api", "instance=1", "path=/a,/b"), grid("job=api", "instance=1", "path=/a,/b"),
			`sum by (job, instance) (rate(x_total[5m]))`, []string{"aggregate path 2>1"}},
		{"no way to tell targets apart", grid("job=api", "code=a,b"), nil,
			`sum by (job) (rate(x_total[5m]))`, []string{"aggregate code 2>1"}},
		{"a label that a dashboard lists", grid("job=api", "instance=1", "listed=a,b"), nil,
			`sum by (instance) (rate(x_total[5m]))`, nil},
		{"an unusual label name", grid("job=api", "instance=1", "http.code=a,b"), nil,
			`sum by (instance) (rate(x_total[5m]))`, []string{"drop http.code 2>1"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := fakeMimir{"x_total": tt.series, "up": upGrid}
			if tt.up != nil {
				f["up"] = tt.up
			}
			in := input(t, f, map[string]string{"D": tt.query})
			in.KeepLabels = map[string]bool{"listed": true}
			report, err := Build(t.Context(), in, f)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, d := range report.DropLabels {
				got = append(got, fmt.Sprintf("drop %s %d>%d", strings.Join(d.Labels, ","), d.Before, d.After))
			}
			for _, d := range report.Aggregate {
				got = append(got, fmt.Sprintf("aggregate %s %d>%d", strings.Join(d.Labels, ","), d.Before, d.After))
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

// Without "up" we can't know what belongs to the same target.
func TestDropLabelsWithoutUp(t *testing.T) {
	f := fakeMimir{"x_total": grid("job=api", "instance=1", "code=a,b")}
	report, err := Build(t.Context(), input(t, f, map[string]string{"D": `sum by (instance) (rate(x_total[5m]))`}), f)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.DropLabels) != 0 || len(report.Aggregate) != 1 || len(report.Warnings) != 1 {
		t.Errorf("got %+v, want only an aggregation and a warning", report)
	}
}

// example has something for every part of the report.
func example(t *testing.T) (Input, fakeMimir) {
	target := []string{"job=api", "instance=1,2"}
	f := fakeMimir{
		"up":                       upGrid,
		"scrape_duration_seconds":  upGrid,
		"unused_total":             grid(append(target, "code=a,b,c")...),
		"requests_total":           grid(append(target, "code=a,b,c", "method=x,y")...),
		"latency_seconds_bucket":   grid(append(target, "path=/a,/b", "le=1,+Inf")...),
		"latency_seconds_count":    grid(append(target, "path=/a,/b")...),
		"latency_seconds_sum":      grid(append(target, "path=/a,/b")...),
		"size_bytes_bucket":        grid(append(target, "le=1,+Inf")...),
		"size_bytes_count":         grid(target...),
		"size_bytes_sum":           grid(target...),
		"temperature":              grid(append(target, "sensor=a,b")...),
		"unsteady_total":           grid(append(target, "container=a,b")...),
		"too_many_total":           grid(append(target, "code=a,b")...),
		"rule:unused":              grid("job=api"),
		"rule:only_for_unused":     grid("job=api"),
		"only_for_rules_total":     grid(target...),
		"rule:used":                grid("job=api"),
		"used_by_a_used_rule":      grid(target...),
		"ALERTS":                   grid("alertname=Down"),
		"shown_with_all_its_label": grid(append(target, "code=a,b")...),
	}
	in := input(t, f, map[string]string{
		"Requests | all":       `sum by (code) (rate(requests_total[5m]))`,
		"Alerts":               `sum by (instance) (rate(requests_total{code="a"}[5m]))`,
		"Latency":              `histogram_quantile(0.9, sum by (le, instance) (rate(latency_seconds_bucket[5m])))`,
		"Latency by path":      `sum by (instance, path) (rate(latency_seconds_count[5m]))`,
		"Size":                 `sum by (instance) (rate(size_bytes_count[5m]))`,
		"Rooms":                `sum by (instance) (temperature)`,
		"Containers":           `sum by (instance) (rate(unsteady_total[5m]))`,
		"Many":                 `sum by (instance) (rate(too_many_total[5m]))`,
		"Up":                   `up + rule:used`,
		"All":                  `shown_with_all_its_label`,
		"rule:unused":          `sum(rule:only_for_unused)`,
		"rule:only_for_unused": `sum(rate(only_for_rules_total[5m]))`,
		"rule:used":            `sum(used_by_a_used_rule)`,
	})
	return in, f
}

func TestMarkdown(t *testing.T) {
	const golden = "testdata/report.golden.md"
	in, f := example(t)
	report, err := Build(t.Context(), in, f)
	if err != nil {
		t.Fatal(err)
	}
	report.Time = "2026-01-02"
	report.Checked = Checked{Dashboards: 9, Alerts: 0, Rules: 3, LoggedQueries: 70, LogSince: "2025-12-03"}
	report.Warnings = []string{"the first", "the second"}
	var got strings.Builder
	if err := report.Markdown(&got); err != nil {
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
		t.Errorf("the report differs from %s; run with -update and review the diff", golden)
	}
}

func TestBlocked(t *testing.T) {
	in, f := example(t)
	in.AnyMetric = []usage.Source{{Kind: usage.Dashboard, Name: "Explorer"}}
	report, err := Build(t.Context(), in, f)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(report.DropMetrics) + len(report.DropLabels) + len(report.RemoveRules); n != 0 {
		t.Errorf("%d recommendations, want none", n)
	}
	if report.Unused.Metrics == 0 {
		t.Error("the report doesn't say how much is unused")
	}
	var text strings.Builder
	if err := report.Markdown(&text); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text.String(), "dashboard “Explorer”") || !strings.Contains(text.String(), "--ignore-unnamed") {
		t.Errorf("the report doesn't say what to do:\n%s", text.String())
	}
}

func TestTypeOf(t *testing.T) {
	types := map[string]string{"known": "gauge", "vague_total": "unknown"}
	tests := []struct {
		name  string
		parts []string
		want  string
	}{
		{"known", []string{"known"}, "gauge"},
		{"vague_total", []string{"vague_total"}, "counter"},
		{"x", []string{"x_bucket", "x_count", "x_sum"}, "histogram"},
		{"x", []string{"x", "x_count", "x_sum"}, "summary"},
		{"x", []string{"x"}, "unknown"},
	}
	for _, tt := range tests {
		f := family{name: tt.name}
		for _, part := range tt.parts {
			f.parts = append(f.parts, usage.Metric{Name: part})
		}
		if got := typeOf(types, f); got != tt.want {
			t.Errorf("typeOf(%v) = %s, want %s", tt.parts, got, tt.want)
		}
	}
}

func TestEscape(t *testing.T) {
	got := escape("a | b\n`c` <img> [d](e)")
	want := `a \| b 'c' &lt;img> \[d](e)`
	if !reflect.DeepEqual(got, want) {
		t.Errorf("escape() = %q, want %q", got, want)
	}
}
