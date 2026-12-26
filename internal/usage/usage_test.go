package usage

import (
	"reflect"
	"testing"
	"time"

	"github.com/djordjelakicevic/seriesprune/internal/promql"
)

func TestModel(t *testing.T) {
	a, b := Source{Dashboard, "A"}, Source{Rule, "B"}

	var m Model
	m.Add(b, []promql.Selector{{Metric: "up", Labels: []string{"job"}}})
	m.Add(a, []promql.Selector{{Metric: "up", Labels: []string{"env", "job"}}, {Pattern: `{__name__=~"x.*"}`}})
	m.Add(a, []promql.Selector{{Metric: "up", AllLabels: true}}) // same dashboard again

	day := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	m.AddLogged(Logged{Count: 2, Last: day}, []promql.Selector{{Metric: "up", Labels: []string{"zone"}}})
	m.AddLogged(Logged{Count: 3, Last: day.AddDate(0, 0, -1)}, []promql.Selector{{Metric: "up"}})

	want := []Metric{
		{Name: "up", Labels: []string{"env", "job", "zone"}, AllLabels: true,
			Sources: []Source{a, b}, Logged: Logged{Count: 5, Last: day}},
		{Name: `{__name__=~"x.*"}`, Sources: []Source{a}},
	}
	if got := m.Metrics(); !reflect.DeepEqual(got, want) {
		t.Errorf("Metrics() =\n%+v\nwant\n%+v", got, want)
	}
}
