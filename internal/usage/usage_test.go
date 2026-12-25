package usage

import (
	"reflect"
	"testing"

	"github.com/djordjelakicevic/seriesprune/internal/promql"
)

func TestModel(t *testing.T) {
	a, b := Source{Dashboard, "A"}, Source{Rule, "B"}

	var m Model
	m.Add(b, []promql.Selector{{Metric: "up", Labels: []string{"job"}}})
	m.Add(a, []promql.Selector{{Metric: "up", Labels: []string{"env", "job"}}, {Pattern: `{__name__=~"x.*"}`}})
	m.Add(a, []promql.Selector{{Metric: "up", AllLabels: true}}) // same dashboard again

	want := []Metric{
		{Name: "up", Labels: []string{"env", "job"}, AllLabels: true, Sources: []Source{a, b}},
		{Name: `{__name__=~"x.*"}`, Sources: []Source{a}},
	}
	if got := m.Metrics(); !reflect.DeepEqual(got, want) {
		t.Errorf("Metrics() =\n%+v\nwant\n%+v", got, want)
	}
}
