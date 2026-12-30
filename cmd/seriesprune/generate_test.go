package main

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func writeReport(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "report.json")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

const exampleReport = `{
  "time": "2026-01-02",
  "drop_metrics": [
    {"name": "a_total", "metrics": ["a_total"], "series": 3},
    {"name": "gone", "metrics": ["gone"], "series": 1},
    {"name": "h", "metrics": ["h_count", "h_sum"], "series": 2, "still_used": ["h_bucket"]}
  ],
  "drop_labels": [{"name": "b_total", "type": "counter", "metrics": ["b_total"], "labels": ["id"]}],
  "remove_rules": [{"name": "job:x:sum", "series": 1}]
}`

func TestGenerateCollector(t *testing.T) {
	out, err := runCLI("generate", writeReport(t, exampleReport), "--for", "otel-collector")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"names 1 recording rules", "2 unused metrics (2 series) stay",
		"filter/seriesprune:", `"a_total"`, `delete_key(datapoint.attributes, "id") where metric.name == "b_total"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output is missing %q:\n%s", want, out)
		}
	}
}

func TestGenerateServiceMonitor(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answers := map[string]string{
			"/api/v1/label/job/values":                       `["api","empty"]`,
			`/api/v1/label/__name__/values{job="api"}`:       `["a_total","b_total","up"]`,
			`/api/v1/label/__name__/values{job="empty"}`:     `["up"]`,
			`/api/v1/label/__name__/values{job="something"}`: `[]`,
		}
		answer, ok := answers[r.URL.Path+r.FormValue("match[]")]
		if !ok || r.Header.Get("X-Scope-OrgID") != "demo" {
			t.Errorf("unexpected request %s", r.URL)
		}
		fmt.Fprintf(w, `{"data":%s}`, answer)
	}))
	defer server.Close()

	out, err := runCLI("generate", writeReport(t, exampleReport), "--for", "servicemonitor", "--mimir-url", server.URL, "--tenant", "demo")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"labels of 1 metrics are not removed", "1 metrics are left out", "The first is gone",
		"# Job \"api\": 1 metrics\n", "      a_total\"\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output is missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, `"empty"`) {
		t.Errorf("a job without anything to drop is listed:\n%s", out)
	}
}

func TestGenerateErrors(t *testing.T) {
	good := writeReport(t, exampleReport)
	tests := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{"no report", []string{"--for", "otel-collector"}, "arg"},
		{"no target", []string{good}, "--for must be"},
		{"servicemonitor without Mimir", []string{good, "--for", "servicemonitor"}, "--mimir-url"},
		{"no such file", []string{good + "x", "--for", "otel-collector"}, "no such file"},
		{"the Markdown report", []string{writeReport(t, "# What can be removed"), "--for", "otel-collector"}, "--format json"},
		{"some other JSON", []string{writeReport(t, `{"dashboard":{}}`), "--for", "otel-collector"}, "--format json"},
		{"blocked", []string{writeReport(t, `{"blocked_by":[{"kind":"dashboard","name":"D"}]}`), "--for", "otel-collector"}, "could read any metric"},
		{"nothing to do", []string{writeReport(t, `{}`), "--for", "otel-collector"}, "nothing"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := runCLI(append([]string{"generate"}, tt.args...)...); err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %v, want it to mention %q", err, tt.wantErr)
			}
		})
	}
}

func TestGenerateWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "collector.yaml")
	read := func() string {
		text, err := os.ReadFile(path) //nolint:gosec // our own temporary file
		if err != nil {
			t.Fatal(err)
		}
		return string(text)
	}
	if err := os.WriteFile(path, []byte("service:\n  pipelines:\n    metrics:\n      receivers: [prometheus]\n      processors: [batch]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	report := writeReport(t, exampleReport)
	out, err := runCLI("generate", report, "--for", "otel-collector", "--write", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Changed " + path, "service.pipelines.metrics", "report is from 2026-01-02"} {
		if !strings.Contains(out, want) {
			t.Errorf("output is missing %q:\n%s", want, out)
		}
	}
	first := read()
	if !strings.Contains(first, "processors: [filter/seriesprune, transform/seriesprune, batch]") {
		t.Errorf("the pipeline is not changed:\n%s", first)
	}
	if out, err = runCLI("generate", report, "--for", "otel-collector", "--write", path); err != nil || !strings.Contains(out, "is up to date") || read() != first {
		t.Errorf("second run: %v\n%s", err, out)
	}
	if _, err = runCLI("generate", report, "--for", "servicemonitor", "--mimir-url", "http://x", "--write", path); err == nil {
		t.Error("--write with servicemonitor should fail")
	}
}

func TestGenerateFlagCompletion(t *testing.T) {
	var out bytes.Buffer
	cmd := generateCommand()
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"__complete", "--for", ""})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSpace(out.String()), "\n")
	want := []string{forCollector, forServiceMonitor, forPrometheus, ":4"}
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}
