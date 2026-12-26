package usage

import (
	"reflect"
	"testing"
	"time"

	"github.com/djordjelakicevic/seriesprune/internal/promql"
)

// analyze parses a query, because only the parser can create name patterns.
func analyze(t *testing.T, query string) []promql.Selector {
	t.Helper()
	selectors, err := promql.Analyze(query)
	if err != nil {
		t.Fatal(err)
	}
	return selectors
}

func TestMetrics(t *testing.T) {
	a, b := Source{Dashboard, "A"}, Source{Rule, "B"}
	day := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)

	var m Model
	m.Add(b, analyze(t, `sum by (job) (up)`))
	m.Add(a, analyze(t, `sum by (env, job) (up) + sum({__name__=~"node_.*",mode="idle"})`))
	m.Add(a, analyze(t, `up`)) // same dashboard again
	m.AddRuns(Logged{Count: 2, Last: day}, analyze(t, `sum by (job) (up)`))
	m.AddOthers(Logged{Count: 3, Last: day}, analyze(t, `sum by (zone) (up)`))
	m.AddOthers(Logged{Count: 4, Last: day.AddDate(0, 0, -1)}, analyze(t, `sum(up)`))
	m.AddOthers(Logged{Count: 1, Last: day}, analyze(t, `count({__name__=~".+"})`))

	up := Metric{Name: "up", Labels: []string{"env", "job", "zone"}, AllLabels: true, EachSeries: true, Sources: []Source{a, b},
		Runs: Logged{Count: 2, Last: day}, Others: Logged{Count: 7, Last: day}}
	everything := Metric{Name: `{__name__=~".+"}`, Pattern: true, Unnamed: true, EachSeries: true, Others: Logged{Count: 1, Last: day}}
	node := func(name string, pattern bool) Metric {
		return Metric{Name: name, Pattern: pattern, Labels: []string{"mode"}, Sources: []Source{a}}
	}

	tests := []struct {
		name     string
		existing []string
		want     []Metric
	}{
		{"nothing known about Mimir", nil,
			[]Metric{up, everything, node(`{__name__=~"node_.*"}`, true)}},
		{"pattern fits some metrics", []string{"node_a", "node_b", "other"},
			[]Metric{node("node_a", false), node("node_b", false), {Name: "other"}, up, everything}},
		{"pattern fits nothing", []string{"up"},
			[]Metric{up, everything, node(`{__name__=~"node_.*"}`, true)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Twice, because working out the result must not change the model.
			for range 2 {
				if got := m.Metrics(tt.existing); !reflect.DeepEqual(got, tt.want) {
					t.Fatalf("Metrics() =\n%+v\nwant\n%+v", got, tt.want)
				}
			}
		})
	}

	for _, metric := range m.Metrics([]string{"other", "up"}) {
		if want := metric.Name != "other"; metric.Used() != want {
			t.Errorf("%s: Used() = %v, want %v", metric.Name, metric.Used(), want)
		}
	}
}
