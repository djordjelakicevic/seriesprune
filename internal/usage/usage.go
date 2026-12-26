// Package usage combines what many queries use into one picture: for every
// metric, which labels are needed and who needs them.
package usage

import (
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/djordjelakicevic/seriesprune/internal/promql"
)

// Kind says what sort of thing uses a metric.
type Kind string

// The kinds of sources.
const (
	Dashboard Kind = "dashboard"
	Rule      Kind = "rule"
	Alert     Kind = "Grafana alert"
	Query     Kind = "query"
)

// Source is one user of a metric: the evidence that it is needed.
type Source struct {
	Kind Kind
	Name string
}

// Metric is the combined use of one metric, or of one name pattern.
type Metric struct {
	Name      string   // a metric name, or a pattern such as {__name__=~"node_.*"}
	Labels    []string // labels that are named somewhere, sorted
	AllLabels bool     // some query needs every label
	Sources   []Source // sorted, without duplicates
	Logged    Logged   // use found in the query log
}

// Logged says how often a metric was queried according to the query log.
type Logged struct {
	Count int
	Last  time.Time
}

// Model collects use. The zero value is ready to use.
type Model struct {
	metrics map[string]*entry
}

type entry struct {
	labels    map[string]bool
	allLabels bool
	sources   map[Source]bool
	logged    Logged
}

// Add records that source uses the given selectors.
func (m *Model) Add(source Source, selectors []promql.Selector) {
	for _, s := range selectors {
		m.entry(s).sources[source] = true
	}
}

// AddLogged records that a query with the given selectors is in the query log.
func (m *Model) AddLogged(logged Logged, selectors []promql.Selector) {
	for _, s := range selectors {
		e := m.entry(s)
		e.logged.Count += logged.Count
		if logged.Last.After(e.logged.Last) {
			e.logged.Last = logged.Last
		}
	}
}

// entry returns the entry for the metric s selects, after adding its labels.
func (m *Model) entry(s promql.Selector) *entry {
	if m.metrics == nil {
		m.metrics = map[string]*entry{}
	}
	name := s.Metric + s.Pattern // only one of them is set
	e := m.metrics[name]
	if e == nil {
		e = &entry{labels: map[string]bool{}, sources: map[Source]bool{}}
		m.metrics[name] = e
	}
	for _, label := range s.Labels {
		e.labels[label] = true
	}
	e.allLabels = e.allLabels || s.AllLabels
	return e
}

// Metrics returns everything recorded so far, sorted by name.
func (m *Model) Metrics() []Metric {
	metrics := make([]Metric, 0, len(m.metrics))
	for _, name := range slices.Sorted(maps.Keys(m.metrics)) {
		e := m.metrics[name]
		metrics = append(metrics, Metric{
			Name:      name,
			Labels:    slices.Sorted(maps.Keys(e.labels)),
			AllLabels: e.allLabels,
			Sources: slices.SortedFunc(maps.Keys(e.sources), func(a, b Source) int {
				return strings.Compare(string(a.Kind)+a.Name, string(b.Kind)+b.Name)
			}),
			Logged: e.logged,
		})
	}
	return metrics
}
