package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/djordjelakicevic/seriesprune/internal/recommend"
)

// recommendServer is a Grafana with one dashboard, "D", that contains the given
// queries, together with a Mimir that has four metrics and no rules.
func recommendServer(t *testing.T, queries ...string) string {
	t.Helper()
	var targets []string
	for _, query := range queries {
		target, _ := json.Marshal(map[string]string{"expr": query})
		targets = append(targets, string(target))
	}
	answers := map[string]string{
		"/api/search":                     `[{"uid":"d","title":"D"}]`,
		"/api/dashboards/uid/d":           `{"dashboard":{"panels":[{"title":"P","targets":[` + strings.Join(targets, ",") + `]}]}}`,
		"/api/ruler/grafana/api/v1/rules": `{}`,
		"/config/v1/rules":                `{}`,
		"/api/v1/metadata":                `{"data":{"a_total":[{"type":"counter"}]}}`,
		"/api/v1/labels":                  `{"data":["__name__","instance","job"]}`,
		"/api/v1/query":                   `{"data":{"result":[{"value":[1,"1"]}]}}`,
		"/api/v1/cardinality/label_values": `{"labels":[{"label_values_count":4,"cardinality":[
			{"label_value":"a_total","series_count":10},{"label_value":"b_total","series_count":20},
			{"label_value":"c_total","series_count":30},{"label_value":"up","series_count":1}]}]}`,
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer, ok := answers[r.URL.Path]
		if r.URL.Path == "/api/v1/label/__name__/values" {
			ok, answer = true, `{"data":["a_total","b_total","c_total","up"]}`
			if r.FormValue("match[]") == `{job="b"}` {
				answer = `{"data":["b_total","gone"]}`
			}
		}
		if !ok || r.Method != http.MethodGet {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, answer)
	}))
	t.Cleanup(server.Close)
	for _, name := range []string{"GRAFANA_TOKEN", "GRAFANA_TOKEN_FILE", "MIMIR_TOKEN", "MIMIR_TOKEN_FILE"} {
		t.Setenv(name, "")
	}
	return server.URL
}

func TestRecommend(t *testing.T) {
	const everything = `count({__name__=~".+"})`
	tests := []struct {
		name    string
		queries []string
		args    []string
		drop    []string
		blocked bool
	}{
		{"by name", []string{`sum(a_total)`}, nil, []string{"c_total", "b_total"}, false},
		{"by label: Mimir knows the metrics", []string{`sum(a_total)`, `sum({job="b"})`}, nil, []string{"c_total"}, false},
		{"mentioned in a query that can't be parsed", []string{`sum(a_total`, `sum(b_total) +* 2`}, nil, []string{"c_total"}, false},
		{"any metric", []string{`sum(a_total)`, everything}, nil, []string{}, true},
		{"a variable for the metric", []string{`sum($metric)`}, nil, []string{}, true},
		{"any metric that has a job", []string{`sum({job=~".+"})`}, nil, []string{}, true},
		{"any metric, but checked", []string{`sum(a_total)`, everything}, []string{"--ignore-unnamed", "D"}, []string{"c_total", "b_total"}, false},
		{"kept on request", []string{`sum(a_total)`}, []string{"--keep", "c_.*"}, []string{"b_total"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			url := recommendServer(t, tt.queries...)
			out, err := runCLI(append([]string{"recommend", "--grafana-url", url, "--mimir-url", url, "--format", "json"}, tt.args...)...)
			if err != nil {
				t.Fatal(err)
			}
			// runCLI mixes the messages with the report, which starts at the first line with only a brace.
			_, text, _ := strings.Cut(out, "\n{\n")
			var report recommend.Report
			if err := json.Unmarshal([]byte("{"+text), &report); err != nil {
				t.Fatalf("%v:\n%s", err, out)
			}
			got := []string{}
			for _, d := range report.DropMetrics {
				got = append(got, d.Metrics...)
			}
			if !slices.Equal(got, tt.drop) || (len(report.BlockedBy) > 0) != tt.blocked {
				t.Errorf("drop %q, blocked by %v; want %q, blocked %v", got, report.BlockedBy, tt.drop, tt.blocked)
			}
			if strings.Contains(out, "null") {
				t.Errorf("the JSON contains null:\n%s", out)
			}
			if !strings.Contains(strings.Join(report.Warnings, "\n"), "no --loki-url given") {
				t.Errorf("no warning about the missing query log: %q", report.Warnings)
			}
		})
	}
}

func TestRecommendMarkdown(t *testing.T) {
	url := recommendServer(t, `sum(a_total)`)
	out, err := runCLI("recommend", "--grafana-url", url, "--mimir-url", url, "--ignore-unnamed", "nobody", "--price", "6.5", "--currency", "EUR")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`Warning: --ignore-unnamed "nobody" has no effect`,
		"| Drop metrics that nothing uses | 2 | 50 (82.0%) | 0.33 EUR |",
		"| `c_total` | 30 (49.2%) |  |",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output is missing %q:\n%s", want, out)
		}
	}
}

func TestRecommendBadFlags(t *testing.T) {
	urls := []string{"--grafana-url", "http://localhost", "--mimir-url", "http://localhost"}
	tests := []struct {
		args    []string
		wantErr string
	}{
		{nil, "--grafana-url"},
		{urls[:2], "--mimir-url"},
		{append(slices.Clone(urls), "--format", "pdf"), "--format"},
		{append(slices.Clone(urls), "--loki-url", "http://localhost"), "--loki-selector"},
		{append(slices.Clone(urls), "--price", "-1"), "--price"},
		{append(slices.Clone(urls), "--price", "0"), "more than 0"},
		{append(slices.Clone(urls), "--keep", "a("), "--keep"},
		{append(slices.Clone(urls), "--currency", "EUR"), "--currency also needs --price"},
	}
	for _, tt := range tests {
		if _, err := runCLI(append([]string{"recommend"}, tt.args...)...); err == nil || !strings.Contains(err.Error(), tt.wantErr) {
			t.Errorf("%v: error = %v, want it to mention %s", tt.args, err, tt.wantErr)
		}
	}
}

func TestRecommendFlagCompletion(t *testing.T) {
	var out bytes.Buffer
	cmd := recommendCommand()
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"__complete", "--format", ""})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSpace(out.String()), "\n")
	want := []string{"markdown", "json", ":4"}
	if !slices.Equal(got, want) {
		t.Errorf("got: %v, want: %v", got, want)
	}
}
