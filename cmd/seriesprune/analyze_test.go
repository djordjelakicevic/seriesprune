package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestAnalyzeServers runs the whole command against fake servers.
func TestAnalyzeServers(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/search", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer from-file" {
			t.Errorf("Grafana got Authorization %q", r.Header.Get("Authorization"))
		}
		fmt.Fprint(w, `[{"uid":"d","title":"API"}]`)
	})
	mux.HandleFunc("GET /api/dashboards/uid/d", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"dashboard":{"panels":[
			{"title":"Requests","targets":[{"expr":"sum by (code) (requests_total)"}]},
			{"title":"Broken","targets":[{"expr":"sum("}]}]}}`)
	})
	mux.HandleFunc("GET /prometheus/config/v1/rules", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Scope-OrgID") != "demo" || r.Header.Get("Authorization") != "" {
			t.Errorf("Mimir got headers %v", r.Header)
		}
		fmt.Fprint(w, "ns:\n- name: g\n  rules:\n  - {alert: Errors, expr: 'sum by (job) (requests_total) > 5'}\n")
	})
	mux.HandleFunc("GET /prometheus/api/v1/label/__name__/values", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"data":["requests_total","unused_total"]}`)
	})
	mux.HandleFunc("GET /prometheus/api/v1/cardinality/label_values", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"labels":[{"label_values_count":2,"cardinality":[
			{"label_value":"requests_total","series_count":40},{"label_value":"unused_total","series_count":2}]}]}`)
	})
	mux.HandleFunc("GET /api/ruler/grafana/api/v1/rules", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"F":[{"rules":[{"grafana_alert":{"title":"Slow","data":[
			{"datasourceUid":"m","model":{"expr":"max by (pod) (requests_total)"}}]}}]}]}`)
	})
	mux.HandleFunc("GET /api/datasources", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `[{"uid":"m","type":"prometheus"}]`)
	})
	// Four queries, but only in the most recent of the 30 requests, one per day.
	now := time.Now()
	mux.HandleFunc("GET /loki/api/v1/query_range", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Scope-OrgID") != "logs" {
			t.Errorf("Loki got tenant %q, want logs", r.Header.Get("X-Scope-OrgID"))
		}
		end, _ := strconv.ParseInt(r.FormValue("end"), 10, 64)
		if end < now.UnixNano() {
			fmt.Fprint(w, `{"data":{"result":[]}}`)
			return
		}
		fmt.Fprintf(w, `{"data":{"result":[{"values":[
			["%[1]d","success /prometheus/api/v1/query sum by (zone) (requests_total)"],
			["%[1]d","success /prometheus/api/v1/query sum by(code)(requests_total)"],
			["%[1]d","success /prometheus/api/v1/query count({__name__=~\".+\"})"],
			["%[1]d","failed /prometheus/api/v1/query sum("]]}]}}`, now.Add(-time.Hour).UnixNano())
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GRAFANA_TOKEN", "")
	t.Setenv("GRAFANA_TOKEN_FILE", tokenFile)
	t.Setenv("MIMIR_TOKEN", "")
	t.Setenv("LOKI_TOKEN", "")

	args := []string{"analyze", "--grafana-url", server.URL, "--mimir-url", server.URL + "/prometheus", "--tenant", "demo",
		"--loki-url", server.URL, "--loki-selector", `{namespace="mimir"}`, "--loki-tenant", "logs"}
	out, err := runCLI(args...)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Read 1 dashboards with 2 queries, and 1 Grafana alert rules.",
		`Warning: dashboard "API", "Broken": `,
		"Warning: 1 queries could not be understood.",
		"Read 1 rules.",
		"Mimir has 2 metrics with 42 active series.",
		"Read 4 logged queries, 4 different ones",
		"2 of them are not in any dashboard, rule or alert that was read",
		`Warning: {__name__=~".+"} doesn't name the metrics it reads, so it doesn't count as use of any. Found in: other queries.`,
		"Nothing uses 1 of the 2 metrics. They have 2 of the 42 active series (5%).",
		"Warning: the query log is shorter than 30 days.",
		"requests_total    40      1 dashboard, 1 rule, 1 Grafana alert, other queries  code, job, pod, zone\n" +
			"unused_total      2       nothing                                              -\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output is missing %q:\n%s", want, out)
		}
	}

	out, err = runCLI(append(args, "--sources")...)
	if err != nil {
		t.Fatal(err)
	}
	if want := "requests_total\n  series: 40\n  labels: code, job, pod, zone\n" +
		"  Grafana alert: Slow\n  dashboard: API\n  rule: Errors\n  query log, queries of dashboards, rules or alerts: 1 times, last on "; !strings.Contains(out, want) {
		t.Errorf("output with --sources is missing %q:\n%s", want, out)
	}
}

// TestAnalyzeUnused reads only Mimir, which can't show all use.
func TestAnalyzeUnused(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /config/v1/rules", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "ns:\n- name: g\n  rules:\n  - {record: r, expr: 'sum(used_total)'}\n")
	})
	mux.HandleFunc("GET /api/v1/label/__name__/values", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"data":["cheap","expensive","used_total"]}`)
	})
	mux.HandleFunc("GET /api/v1/cardinality/label_values", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"labels":[{"label_values_count":3,"cardinality":[{"label_value":"cheap","series_count":1},
			{"label_value":"expensive","series_count":90},{"label_value":"used_total","series_count":9}]}]}`)
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	t.Setenv("MIMIR_TOKEN", "")

	out, err := runCLI("analyze", "--unused", "--mimir-url", server.URL)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Warning: no --grafana-url given.",
		"Warning: no --loki-url given.",
		"Nothing uses 2 of the 3 metrics. They have 91 of the 100 active series (91%).",
		"UNUSED METRIC  SERIES\nexpensive      90\ncheap          1\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output is missing %q:\n%s", want, out)
		}
	}
}

func TestAnalyzeBadFlags(t *testing.T) {
	tests := []struct {
		args    []string
		wantErr string
	}{
		{nil, "--grafana-url"},
		{[]string{"--loki-url", "http://localhost"}, "--loki-selector"},
		{[]string{"--query", "up", "--loki-days", "0"}, "--loki-days"},
		{[]string{"--query", "up", "--unused"}, "--mimir-url"},
	}
	for _, tt := range tests {
		if _, err := runCLI(append([]string{"analyze"}, tt.args...)...); err == nil || !strings.Contains(err.Error(), tt.wantErr) {
			t.Errorf("%v: error = %v, want it to mention %s", tt.args, err, tt.wantErr)
		}
	}
}
