package cardinality

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// fakeMimir has the given metrics. Like Mimir, it returns no more than limit
// metrics per request, but does say how many there are.
func fakeMimir(t *testing.T, series map[string]int, limit int) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /prometheus/api/v1/label/__name__/values", func(w http.ResponseWriter, _ *http.Request) {
		names := []string{"gone"} // no active series any more
		for name := range series {
			names = append(names, name)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": names})
	})
	mux.HandleFunc("GET /prometheus/api/v1/cardinality/label_values", func(w http.ResponseWriter, r *http.Request) {
		if len(r.URL.String()) > 8000 {
			t.Errorf("URL has %d characters", len(r.URL.String()))
		}
		pattern, err := strconv.Unquote(strings.TrimSuffix(strings.TrimPrefix(r.FormValue("selector"), "{__name__=~"), "}"))
		if err != nil {
			t.Errorf("bad selector %s", r.FormValue("selector"))
		}
		selected := regexp.MustCompile("^(?:" + pattern + ")$")
		var found []string
		total := 0
		for name, n := range series {
			if selected.MatchString(name) {
				total++
				if len(found) < limit {
					found = append(found, fmt.Sprintf(`{"label_value":%q,"series_count":%d}`, name, n))
				}
			}
		}
		fmt.Fprintf(w, `{"labels":[{"label_values_count":%d,"cardinality":[%s]}]}`, total, strings.Join(found, ","))
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

func TestSeriesCounts(t *testing.T) {
	series := map[string]int{"with.dot": 7}
	for i := range 3 * maxMetrics {
		series[fmt.Sprintf("metric_with_a_name_of_normal_length_%d", i)] = i + 1
	}
	client, err := New(fakeMimir(t, series, maxMetrics).URL+"/prometheus", "", "demo")
	if err != nil {
		t.Fatal(err)
	}
	got, err := client.SeriesCounts(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(series) {
		t.Errorf("got %d metrics, want %d", len(got), len(series))
	}
	for name, n := range series {
		if got[name] != n {
			t.Fatalf("%s has %d series, want %d", name, got[name], n)
		}
	}
}

// A Mimir with a lower limit than ours must cause an error, not missing metrics.
func TestSeriesCountsIncomplete(t *testing.T) {
	client, err := New(fakeMimir(t, map[string]int{"a": 1, "b": 1, "c": 1}, 2).URL+"/prometheus", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.SeriesCounts(t.Context()); err == nil || !strings.Contains(err.Error(), "2 of 3 metrics") {
		t.Errorf("error = %v, want it to say that the answer is incomplete", err)
	}
}
