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
	Kind Kind   `json:"kind"`
	Name string `json:"name"`
}

// Metric is the combined use of one metric, or of one name pattern.
type Metric struct {
	Name      string   // a metric name, or a pattern such as {__name__=~"node_.*"}
	Pattern   bool     // Name is a pattern
	Unnamed   bool     // Name is a pattern that fits practically every metric
	Labels    []string // labels that are named somewhere, sorted
	AllLabels bool     // some query needs every label

	// EachSeries: some query looks at single series, so adding series together
	// would change its result (see promql.Selector).
	EachSeries bool

	Sources []Source // sorted, without duplicates

	// What the query log says. Runs counts queries that are in a dashboard,
	// rule or alert; Others counts the rest, such as queries typed by hand.
	Runs, Others Logged
}

// Used reports whether anything uses the metric.
func (m Metric) Used() bool {
	return len(m.Sources) > 0 || m.Runs.Count > 0 || m.Others.Count > 0
}

// Logged says how often something was queried according to the query log.
type Logged struct {
	Count int
	Last  time.Time
}

func (l *Logged) add(other Logged) {
	l.Count += other.Count
	if other.Last.After(l.Last) {
		l.Last = other.Last
	}
}

// Model collects use. The zero value is ready to use.
type Model struct {
	entries map[string]*entry
}

type entry struct {
	selector     promql.Selector // says which metrics a pattern fits
	labels       map[string]bool
	allLabels    bool
	eachSeries   bool
	sources      map[Source]bool
	runs, others Logged
}

func newEntry(s promql.Selector) *entry {
	return &entry{selector: s, labels: map[string]bool{}, sources: map[Source]bool{}}
}

// merge adds the use recorded in other.
func (e *entry) merge(other *entry) {
	maps.Copy(e.labels, other.labels)
	maps.Copy(e.sources, other.sources)
	e.allLabels = e.allLabels || other.allLabels
	e.eachSeries = e.eachSeries || other.eachSeries
	e.runs.add(other.runs)
	e.others.add(other.others)
}

// Add records that source uses the given selectors.
func (m *Model) Add(source Source, selectors []promql.Selector) {
	for _, s := range selectors {
		m.entry(s).sources[source] = true
	}
}

// AddRuns records that the query log contains a query of a dashboard, rule or
// alert, with the given selectors.
func (m *Model) AddRuns(logged Logged, selectors []promql.Selector) {
	for _, s := range selectors {
		m.entry(s).runs.add(logged)
	}
}

// AddOthers records that the query log contains some other query.
func (m *Model) AddOthers(logged Logged, selectors []promql.Selector) {
	for _, s := range selectors {
		m.entry(s).others.add(logged)
	}
}

// entry returns the entry for the metric s selects, after adding its labels.
func (m *Model) entry(s promql.Selector) *entry {
	if m.entries == nil {
		m.entries = map[string]*entry{}
	}
	name := s.Metric + s.Pattern // only one of them is set
	e := m.entries[name]
	if e == nil {
		e = newEntry(s)
		m.entries[name] = e
	}
	for _, label := range s.Labels {
		e.labels[label] = true
	}
	e.allLabels = e.allLabels || s.AllLabels
	e.eachSeries = e.eachSeries || s.EachSeries
	return e
}

// Metrics returns the use of every metric, sorted by name. existing lists the
// metrics that are stored, if known. Those that nothing uses are included, and
// the use of a pattern such as {__name__=~"node_.*"} goes to the metrics it fits.
//
// Two kinds of patterns keep an entry of their own: those that fit none of the
// existing metrics, and unnamed ones such as {__name__=~".+"}. If those counted
// as use, a single one would make every metric look used.
func (m *Model) Metrics(existing []string) []Metric {
	result := map[string]*entry{}
	add := func(name string, use *entry) {
		if result[name] == nil {
			result[name] = newEntry(use.selector)
		}
		result[name].merge(use)
	}

	for _, name := range existing {
		result[name] = newEntry(promql.Selector{Metric: name})
	}
	for name, e := range m.entries {
		if e.selector.Metric != "" || e.selector.Unnamed() {
			add(name, e)
			continue
		}
		fits := false
		for _, metric := range existing {
			if e.selector.Matches(metric) {
				add(metric, e)
				fits = true
			}
		}
		if !fits {
			add(name, e)
		}
	}

	metrics := make([]Metric, 0, len(result))
	for _, name := range slices.Sorted(maps.Keys(result)) {
		e := result[name]
		metrics = append(metrics, Metric{
			Name:       name,
			Pattern:    e.selector.Metric == "",
			Unnamed:    e.selector.Unnamed(),
			Labels:     slices.Sorted(maps.Keys(e.labels)),
			AllLabels:  e.allLabels,
			EachSeries: e.eachSeries,
			Sources: slices.SortedFunc(maps.Keys(e.sources), func(a, b Source) int {
				return strings.Compare(string(a.Kind)+a.Name, string(b.Kind)+b.Name)
			}),
			Runs:   e.runs,
			Others: e.others,
		})
	}
	return metrics
}
