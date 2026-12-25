package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
	server := httptest.NewServer(mux)
	defer server.Close()

	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GRAFANA_TOKEN", "")
	t.Setenv("GRAFANA_TOKEN_FILE", tokenFile)
	t.Setenv("MIMIR_TOKEN", "")

	args := []string{"analyze", "--grafana-url", server.URL, "--mimir-url", server.URL + "/prometheus", "--tenant", "demo"}
	out, err := runCLI(args...)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Read 1 dashboards with 2 queries.",
		`Warning: dashboard "API", "Broken": `,
		"Warning: 1 queries could not be understood.",
		"Read 1 rules.",
		"requests_total  1 dashboard, 1 rule  code, job\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output is missing %q:\n%s", want, out)
		}
	}

	out, err = runCLI(append(args, "--sources")...)
	if err != nil {
		t.Fatal(err)
	}
	if want := "requests_total\n  labels: code, job\n  dashboard: API\n  rule: Errors\n"; !strings.Contains(out, want) {
		t.Errorf("output with --sources is missing %q:\n%s", want, out)
	}
}

func TestAnalyzeNeedsASource(t *testing.T) {
	if _, err := runCLI("analyze"); err == nil || !strings.Contains(err.Error(), "--grafana-url") {
		t.Errorf("error = %v, want a hint about the flags", err)
	}
}
