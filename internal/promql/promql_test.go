package promql

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite the golden files")

// format writes selectors compactly: "metric: label, label". A trailing *
// means every label is needed, a trailing ! that single series matter.
func format(selectors []Selector) string {
	var lines []string
	for _, s := range selectors {
		used := s.Labels
		if s.AllLabels {
			used = append(used, "*")
		} else if s.EachSeries {
			used = append(used, "!")
		}
		lines = append(lines, strings.TrimSpace(s.Metric+s.Pattern+": "+strings.Join(used, ", ")))
	}
	return strings.Join(lines, "\n")
}

func TestAnalyze(t *testing.T) {
	tests := []struct {
		name  string
		query string
		want  string
	}{
		// Selectors
		{"plain metric shows all labels", `up`, "up: *"},
		{"matchers", `sum(up{job="a", pod!~"b.*"})`, "up: job, pod"},
		{"range and offset", `sum(rate(x[5m] offset 1h))`, "x:"},
		{"subquery", `sum(max_over_time(x{a="1"}[1h:5m]))`, "x: a, !"},
		{"number only", `1 + 2`, ""},
		{"same metric twice is merged", `sum by (a) (x) / sum by (b) (x)`, "x: a, b"},

		// Metric names
		{"quoted name", `sum({"http.requests", job="a"})`, "http.requests: job"},
		{"name matcher", `sum({__name__="x"})`, "x:"},
		{"list of names", `sum({__name__=~"x|y"})`, "x:\ny:"},
		{"name pattern", `sum({__name__=~"node_.+"})`, `{__name__=~"node_.+"}:`},
		{"no name at all", `sum({job="a"})`, `{__name__=~".*"}: job`},

		// Aggregations
		{"by", `sum by (job) (x)`, "x: job"},
		{"without needs the rest", `sum without (pod) (x)`, "x: pod, *"},
		{"by around without", `sum by (a) (sum without (b) (x))`, "x: a, b, *"},
		{"outer by does not reach inside", `sum by (a) (sum by (a, b) (x))`, "x: a, b"},
		{"topk keeps labels", `topk(5, x)`, "x: *"},
		{"topk of an aggregation", `topk(5, sum by (job) (x))`, "x: job"},
		{"topk by, inside an aggregation", `sum by (a) (topk by (b) (5, x))`, "x: a, b, !"},
		{"metric in a parameter", `topk(scalar(n), sum(x))`, "n: !\nx:"},
		{"count_values", `count_values by (job) ("version", x)`, "x: job, !"},
		{"by metric name", `count by (__name__) (x)`, "x: !"},

		// Joins
		{"join on every label", `sum(a / b)`, "a: *\nb: *"},
		{"join on every label, inside by", `sum by (pod) (a / b)`, "a: pod, *\nb: pod, *"},
		{"join of aggregations", `sum by (job) (a) / sum by (job) (b)`, "a: job\nb: job"},
		{"on", `a / on (pod) b`, "a: pod, !\nb: pod, !"},
		{"ignoring", `sum(a / ignoring (code) b)`, "a: code, *\nb: code, *"},
		{"group_left", `sum by (node) (a * on (pod) group_left (node) b)`, "a: pod\nb: node, pod, !"},
		{"group_left, divided", `sum by (node) (a / on (pod) group_left (node) b)`, "a: pod\nb: node, pod, !"},
		{"group_left, added", `sum by (node) (a + on (pod) group_left (node) b)`, "a: pod, !\nb: node, pod, !"},
		{"group_right, divided", `sum by (x) (a / on (pod) group_right () b)`, "a: pod, !\nb: pod, x, !"},
		{"group_left keeps the many side", `a * on (pod) group_left (node) b`, "a: pod, *\nb: node, pod, !"},
		{"group_right", `sum by (x) (a * on (pod) group_right (node) b)`, "a: node, pod, !\nb: pod, x"},
		{"and", `a and on (pod) b`, "a: pod, *\nb: pod, !"},
		{"unless", `sum by (x) (a unless on (pod) b)`, "a: pod, x, !\nb: pod, !"},
		{"or keeps both sides", `sum by (x) (a or on (pod) b)`, "a: pod, x, !\nb: pod, x, !"},
		{"compared with a number", `sum by (x) (a > 5)`, "a: x, !"},

		// Functions
		{"histogram_quantile needs le", `histogram_quantile(0.9, sum by (le, job) (rate(x_bucket[5m])))`, "x_bucket: job, le"},
		{"histogram_quantile without aggregation", `sum(histogram_quantile(0.9, rate(x_bucket[5m])))`, "x_bucket: le, !"},
		{"label_replace reads its source", `sum by (dst) (label_replace(x, "dst", "$1", "src", "(.*)"))`, "x: dst, src"},
		{"label_join reads its sources", `sum by (dst) (label_join(x, "dst", "-", "a", "b"))`, "x: a, b, dst"},
		{"sort_by_label", `sort_by_label(sum by (a) (x), "a")`, "x: a"},
		{"absent", `absent(x{job="a"})`, "x: job"},
		{"scalar", `scalar(x)`, "x: !"},
		{"info joins on labels we cannot see", `sum(info(x))`, "target_info: *\nx: *"},
		{"info with a chosen metric", `sum(info(x, {__name__="build_info"}))`, "build_info: *\nx: *"},
		{"info with a chosen label", `sum(info(x, {version=~".+"}))`, "target_info: *\nx: *"},

		// Does adding series together first give the same result?
		{"a sum of rates", `sum by (a) (rate(x[5m]))`, "x: a"},
		{"a maximum of sums", `max(sum by (a) (x))`, "x: a"},
		{"a sum of maximums", `sum(max by (a) (x))`, "x: a, !"},
		{"maximum", `max by (a) (x)`, "x: a, !"},
		{"average", `avg by (a) (x)`, "x: a, !"},
		{"count", `count(x)`, "x: !"},
		{"group", `group by (a) (x)`, "x: a"},
		{"times a number", `sum(-x * 100)`, "x:"},
		{"divided by a number", `sum(rate(x[5m]) / 60)`, "x:"},
		{"a number divided by it", `sum(1 / x)`, "x: !"},
		{"plus a number", `sum(x + 1)`, "x: !"},
		{"function that isn't additive", `sum(ceil(x))`, "x: !"},
		{"function that only changes labels", `sum by (d) (label_replace(rate(x[5m]), "d", "$1", "s", "(.*)"))`, "x: d, s"},
		{"a sum here, a maximum there", `sum(x) / max(x)`, "x: !"},

		// Grafana variables
		{"interval", `sum(rate(x[$__rate_interval]))`, "x:"},
		{"interval in other syntaxes", `sum(rate(x[${__interval}])) + sum(rate(y[[[step]]]))`, "x:\ny:"},
		{"interval with a unit", `sum(rate(x[${minutes}m]))`, "x:"},
		{"subquery step", `sum(max_over_time(x[1h:$step]))`, "x: !"},
		{"offset", `sum(x offset $shift)`, "x:"},
		{"in a label value", `sum(x{job=~"$job", pod="${pod:regex}"})`, "x: job, pod"},
		{"as the group label could be any label", `sum by ($group) (x)`, "x: *"},
		{"as a label name", `sum(x{$label="a"})`, "x: *"},
		{"as whole matchers", `sum(x{job="a", $filters})`, "x: job, *"},
		{"as a metric", `sum(rate($metric[5m]))`, `{__name__=~".*"}:`},
		{"as part of a metric", `sum(node_${kind}_total{a="b"})`, `{__name__=~"node_.*_total"}: a`},
		{"in a name matcher", `sum({__name__=~"node_$kind"})`, `{__name__=~"node_.*"}:`},
		{"in a negative name matcher", `sum({__name__!="$metric", job="a"})`, `{__name__=~".*"}: job`},
		{"as a number", `sum(x) > $threshold`, "x:"},
		{"as a parameter", `topk($n, sum by (job) (x))`, "x: job"},
		{"as a number of seconds", `sum(x) / $__range_s`, "x:"},
		{"as an aggregation", `$agg by (job) (x)`, "x: job, !"},
		{"as an aggregation, by at the end", `$agg(x) by (job)`, "x: job, !"},
		{"before an uppercase keyword", `$agg BY (job) (x OFFSET $shift)`, "x: job, !"},
		{"as a function", `$fn(x)`, "x: *"},
		{"as a range function", `sum($fn(x[5m]))`, "x: !"},
		{"regex group is not a variable", `sum(label_replace(x, "a", "$1", "b", "(.*)"))`, "x: b"},
		{"in a comment", "sum(x) # it's $broken\n", "x:"},
		{"hash inside a string", `sum(x{a="#"}) + sum(y)`, "x: a\ny:"},
		{"escaped quote", `sum(x{a="\"$v"})`, "x: a"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Analyze(tt.query)
			if err != nil {
				t.Fatalf("Analyze(%q) failed: %v", tt.query, err)
			}
			if format(got) != tt.want {
				t.Errorf("Analyze(%q)\n got: %s\nwant: %s", tt.query, format(got), tt.want)
			}
		})
	}
}

func TestAnalyzeDashboard(t *testing.T) {
	numbers := map[string]bool{"scale": true}
	tests := []struct{ name, query, want string }{
		{"known number", `sum(x) * $scale`, "x:"},
		{"other variable could be a metric", `sum(x) / $other`, "x:\n{__name__=~\".*\"}: *"},
		{"built-in number", `sum(x) / $__range_s`, "x:"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := AnalyzeDashboard(tt.query, numbers)
			if err != nil {
				t.Fatal(err)
			}
			if format(got) != tt.want {
				t.Errorf("AnalyzeDashboard(%q)\n got: %s\nwant: %s", tt.query, format(got), tt.want)
			}
		})
	}
}

func TestErrorsHideLabelValues(t *testing.T) {
	for _, query := range []string{`up "secret"`, `up{a "se\"secret"}`, `up{a='secret' 'secret'}`} {
		_, err := Analyze(query)
		if err == nil {
			t.Errorf("Analyze(%q) succeeded, want an error", query)
		} else if strings.Contains(err.Error(), "secret") {
			t.Errorf("Analyze(%q) error reveals a label value: %v", query, err)
		}
	}
}

func TestAnalyzeInvalid(t *testing.T) {
	for _, query := range []string{``, `sum(`, `up{`, `rate(up)`, `$a $b $c $d $e $f $g $h $i $j`} {
		if got, err := Analyze(query); err == nil {
			t.Errorf("Analyze(%q) = %v, want an error", query, got)
		}
	}
}

func TestSelectorMatches(t *testing.T) {
	tests := []struct {
		query, metric string
		want          bool
	}{
		{`up`, "up", true},
		{`up`, "upper", false},
		{`{__name__=~"node_.+"}`, "node_load1", true},
		{`{__name__=~"node_.+"}`, "my_node_load1", false},
		{`{__name__=~"node_.+", __name__!="node_load1"}`, "node_load1", false},
		{`{job="a"}`, "anything", true},
		{`node_${kind}_total`, "node_cpu_total", true},
		{`node_${kind}_total`, "node_cpu", false},
	}
	for _, tt := range tests {
		selectors, err := Analyze(tt.query)
		if err != nil || len(selectors) != 1 {
			t.Fatalf("Analyze(%q) = %v, %v; want one selector", tt.query, selectors, err)
		}
		if got := selectors[0].Matches(tt.metric); got != tt.want {
			t.Errorf("%q matches %q = %v, want %v", tt.query, tt.metric, got, tt.want)
		}
	}
}

func TestSelectorUnnamed(t *testing.T) {
	tests := []struct {
		query string
		want  bool
	}{
		{`up`, false},
		{`{__name__=~"node_.+"}`, false},
		{`{__name__=~".*_total"}`, false},
		{`node_${kind}_total`, false},
		{`{__name__=~".+"}`, true},
		{`{__name__!="up",job="a"}`, true},
		{`{job="a"}`, true},
		{`${metric}{job="a"}`, true},
	}
	for _, tt := range tests {
		selectors, err := Analyze(tt.query)
		if err != nil || len(selectors) != 1 {
			t.Fatalf("Analyze(%q) = %v, %v; want one selector", tt.query, selectors, err)
		}
		if got := selectors[0].Unnamed(); got != tt.want {
			t.Errorf("%q: Unnamed() = %v, want %v", tt.query, got, tt.want)
		}
	}
}

func TestSelectorLookups(t *testing.T) {
	tests := []struct {
		query string
		want  []string
	}{
		{`up{job="a"}`, nil},
		{`{__name__=~"node_.+",job="a"}`, nil},
		{`sum({job="a"})`, []string{`{job="a"}`}},
		{`sum({job="a",pod="$pod"}) + sum({env=~"b|c",job!="d"})`, []string{`{job="a"}`, `{env=~"b|c",job!="d"}`}},
		{`{job="a",__name__!="up"}`, []string{`{job="a",__name__!="up"}`}},
		{`{job="$job"}`, []string{""}},
		{`{job="$job",env!="a"}`, []string{""}},
		{`{__name__=~".+"}`, []string{""}},
		{`sum($metric)`, []string{""}},
	}
	for _, tt := range tests {
		selectors, err := Analyze(tt.query)
		if err != nil || len(selectors) != 1 {
			t.Fatalf("Analyze(%q) = %v, %v; want one selector", tt.query, selectors, err)
		}
		if got := selectors[0].Lookups; !slices.Equal(got, tt.want) {
			t.Errorf("%q: Lookups = %q, want %q", tt.query, got, tt.want)
		}
	}
}

// TestKubePrometheus analyzes every query of a real set of dashboards and
// rules, and compares the result with a reviewed copy (see testdata/README.md).
func TestKubePrometheus(t *testing.T) {
	const golden = "testdata/kube-prometheus-usage.golden"

	data, err := os.ReadFile("testdata/kube-prometheus-queries.json")
	if err != nil {
		t.Fatal(err)
	}
	var queries []struct{ Source, Query string }
	if err := json.Unmarshal(data, &queries); err != nil {
		t.Fatal(err)
	}

	var got strings.Builder
	for _, q := range queries {
		selectors, err := Analyze(q.Query)
		if err != nil {
			t.Errorf("%s: %v\n%s", q.Source, err, q.Query)
			continue
		}
		fmt.Fprintf(&got, "# %s\n%s\n=> %s\n\n", q.Source, q.Query, strings.ReplaceAll(format(selectors), "\n", "\n=> "))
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
		t.Errorf("result differs from %s; run with -update and review the diff", golden)
	}
}
