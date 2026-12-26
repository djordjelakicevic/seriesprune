// Package recommend works out what can be removed from Mimir, and what that
// saves: metrics that nothing uses, and labels that no query needs.
//
// It only recommends what can't change the result of any query that was found.
// Whatever it is not sure about, it lists separately, with the reason.
package recommend

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/djordjelakicevic/seriesprune/internal/usage"
)

// Input is what is known about the metrics.
type Input struct {
	Metrics []usage.Metric    // the use of every metric
	Series  map[string]int    // active series of every metric in Mimir
	Types   map[string]string // "counter", "gauge", ...; may be incomplete

	// Recorded are the metrics that recording rules in Mimir make.
	Recorded map[string]bool
	// KeepLabels are labels that must stay on every metric.
	KeepLabels map[string]bool
	// AnyMetric are dashboards, rules and alerts with a query that could read
	// any metric. As long as there are some, nothing is safe to remove.
	AnyMetric []usage.Source
}

// Report is the result. The JSON names are part of the program's output: other
// programs may depend on them.
type Report struct {
	Time     string   `json:"time"`
	Checked  Checked  `json:"checked"`
	Warnings []string `json:"warnings"`

	// BlockedBy is Input.AnyMetric. If it isn't empty, there are no
	// recommendations, and Unused says how much is at stake.
	BlockedBy []usage.Source `json:"blocked_by"`

	Total  Size `json:"total"`
	Unused Size `json:"unused"` // everything that nothing uses, removable or not

	DropMetrics []MetricDrop `json:"drop_metrics"`
	DropLabels  []LabelDrop  `json:"drop_labels"`
	RemoveRules []Metric     `json:"remove_rules"`

	// AfterRules would become unused by removing the rules in RemoveRules.
	AfterRules []Metric `json:"unused_after_removing_rules"`

	// The rest is for information, not a recommendation.
	ReviewLabels []LabelDrop `json:"review_labels"` // like DropLabels, but adding up may be wrong
	Aggregate    []LabelDrop `json:"aggregate"`     // needs adding up across targets
	Kept         []Metric    `json:"kept"`          // unused, but can't be dropped where metrics are scraped
	Unchecked    []Metric    `json:"unchecked"`     // Mimir couldn't answer questions about the labels
}

// Checked says where use was looked for.
type Checked struct {
	Dashboards    int    `json:"dashboards"`
	Alerts        int    `json:"grafana_alerts"`
	Rules         int    `json:"rules"`
	LoggedQueries int    `json:"logged_queries"`
	LogSince      string `json:"log_since,omitempty"` // empty if no query log was read
}

// Size is a number of metrics and their series.
type Size struct {
	Metrics int `json:"metrics"`
	Series  int `json:"series"`
}

// Metric is a metric with a remark.
type Metric struct {
	Name   string `json:"name"`
	Series int    `json:"series"`
	Reason string `json:"reason,omitempty"`
}

// MetricDrop recommends to drop a metric, or parts of a histogram.
type MetricDrop struct {
	Name    string   `json:"name"`    // for a histogram, the name without _bucket etc.
	Metrics []string `json:"metrics"` // the names to drop
	Series  int      `json:"series"`  // active series that this saves

	// StillUsed are the parts of the same histogram that must stay.
	StillUsed []string `json:"still_used,omitempty"`
}

// LabelDrop recommends to remove labels from a metric, or from a histogram.
// Series that then look the same must be added up.
type LabelDrop struct {
	Name    string   `json:"name"`
	Type    string   `json:"type"`
	Metrics []string `json:"metrics"`
	Labels  []string `json:"labels"` // the labels to remove
	Before  int      `json:"series_before"`
	After   int      `json:"series_after"`
	Reason  string   `json:"reason,omitempty"` // why this is not a recommendation

	// The evidence: what the queries need, and which queries these are.
	Needed  []string       `json:"needed_labels"`
	UsedBy  []usage.Source `json:"used_by"`
	Queries int            `json:"other_logged_queries"`
}

// Saved returns the number of series that go away.
func (d LabelDrop) Saved() int { return d.Before - d.After }

// Build works out the recommendations. It asks mimir about the labels of the
// metrics that are in use.
func Build(ctx context.Context, in Input, mimir Mimir) (Report, error) {
	r := Report{BlockedBy: in.AnyMetric}
	for _, n := range in.Series {
		r.Total.Metrics++
		r.Total.Series += n
	}
	metrics := map[string]usage.Metric{} // those that Mimir has
	for _, m := range in.Metrics {
		if n, ok := in.Series[m.Name]; ok {
			metrics[m.Name] = m
			if !m.Used() {
				r.Unused.Metrics++
				r.Unused.Series += n
			}
		}
	}
	if len(in.AnyMetric) > 0 {
		r.finish()
		return r, nil
	}

	r.addUnusedRules(in, metrics)
	families := groupFamilies(in, metrics)
	for _, f := range families {
		r.addUnusedMetrics(in, f)
	}
	if err := r.addLabels(ctx, in, families, mimir); err != nil {
		return Report{}, err
	}
	r.finish()
	return r, nil
}

// notScraped returns why a metric can't be dropped where metrics are scraped,
// or "" if it can. Such metrics are made at a later point.
func notScraped(name string) string {
	switch name {
	case "ALERTS", "ALERTS_FOR_STATE":
		return "made by Mimir for alerting rules"
	case "target_info":
		return "made by the OpenTelemetry Collector when it sends metrics"
	case "up", "scrape_duration_seconds", "scrape_samples_scraped", "scrape_samples_post_metric_relabeling",
		"scrape_series_added", "scrape_timeout_seconds", "scrape_sample_limit", "scrape_body_size_bytes":
		return "made for every scrape, after the point where metrics can be dropped"
	default:
		return ""
	}
}

// addUnusedRules lists recorded metrics that nothing uses. Dropping them is not
// possible, they are made in Mimir. The rule that makes them should go.
func (r *Report) addUnusedRules(in Input, metrics map[string]usage.Metric) {
	useless := map[string]bool{} // recorded metrics whose rules can go
	for name, m := range metrics {
		if in.Recorded[name] && !m.Used() {
			useless[name] = true
			r.RemoveRules = append(r.RemoveRules, Metric{Name: name, Series: in.Series[name]})
		}
	}
	// A metric that is only read by rules that can go, can go too. If it is
	// itself made by a rule, that can make more metrics useless: start again.
	after := map[string]bool{}
	for changed := true; changed; {
		changed = false
		for name, m := range metrics {
			if after[name] || !m.Used() || !onlyUsedBy(m, useless) {
				continue
			}
			after[name], changed = true, true
			if in.Recorded[name] {
				useless[name] = true
			}
			r.AfterRules = append(r.AfterRules, Metric{Name: name, Series: in.Series[name]})
		}
	}
}

// onlyUsedBy reports whether the given rules are the only use of a metric.
func onlyUsedBy(m usage.Metric, rules map[string]bool) bool {
	return m.Runs.Count == 0 && m.Others.Count == 0 &&
		!slices.ContainsFunc(m.Sources, func(s usage.Source) bool { return s.Kind != usage.Rule || !rules[s.Name] })
}

// family is a metric, or the metrics that together form a histogram or summary:
// x_bucket, x_count, x_sum, and x itself.
type family struct {
	name  string
	parts []usage.Metric // sorted by name
}

// groupFamilies puts the metrics that come from scraping into families. The
// others are no family's business: they can't be changed at scrape time.
func groupFamilies(in Input, metrics map[string]usage.Metric) []family {
	scraped := func(name string) bool {
		_, ok := metrics[name]
		return ok && !in.Recorded[name] && notScraped(name) == ""
	}
	families := map[string]*family{}
	for _, name := range slices.Sorted(maps.Keys(metrics)) {
		if !scraped(name) {
			if notScraped(name) != "" && !in.Recorded[name] {
				families[name] = &family{name: name, parts: []usage.Metric{metrics[name]}}
			}
			continue
		}
		base := baseName(name, scraped)
		if families[base] == nil {
			families[base] = &family{name: base}
		}
		families[base].parts = append(families[base].parts, metrics[name])
	}
	result := make([]family, 0, len(families))
	for _, name := range slices.Sorted(maps.Keys(families)) {
		result = append(result, *families[name])
	}
	return result
}

// baseName returns x for x_bucket, x_count and x_sum, if they belong together.
func baseName(name string, exists func(string) bool) string {
	for _, suffix := range []string{"_bucket", "_count", "_sum"} {
		if base, ok := strings.CutSuffix(name, suffix); ok &&
			(exists(base+"_bucket") || exists(base+"_count") && exists(base+"_sum")) {
			return base
		}
	}
	return name
}

// addUnusedMetrics recommends to drop what nothing uses.
func (r *Report) addUnusedMetrics(in Input, f family) {
	drop := MetricDrop{Name: f.name}
	for _, m := range f.parts {
		switch {
		case m.Used():
			drop.StillUsed = append(drop.StillUsed, m.Name)
		case notScraped(m.Name) != "":
			r.Kept = append(r.Kept, Metric{Name: m.Name, Series: in.Series[m.Name], Reason: notScraped(m.Name)})
		default:
			drop.Metrics = append(drop.Metrics, m.Name)
			drop.Series += in.Series[m.Name]
		}
	}
	if len(drop.Metrics) > 0 {
		r.DropMetrics = append(r.DropMetrics, drop)
	}
}

// finish puts what saves most first, and makes empty lists show up as [] in
// JSON. Go would write null, which many programs can't loop over.
func (r *Report) finish() {
	r.BlockedBy = notNil(r.BlockedBy)
	r.DropMetrics = notNil(r.DropMetrics)
	r.DropLabels, r.ReviewLabels, r.Aggregate = notNil(r.DropLabels), notNil(r.ReviewLabels), notNil(r.Aggregate)
	r.RemoveRules, r.AfterRules = notNil(r.RemoveRules), notNil(r.AfterRules)
	r.Kept, r.Unchecked = notNil(r.Kept), notNil(r.Unchecked)
	r.Warnings = notNil(r.Warnings)

	slices.SortFunc(r.DropMetrics, func(a, b MetricDrop) int {
		return cmp.Or(cmp.Compare(b.Series, a.Series), cmp.Compare(a.Name, b.Name))
	})
	for _, list := range [][]LabelDrop{r.DropLabels, r.ReviewLabels, r.Aggregate} {
		slices.SortFunc(list, func(a, b LabelDrop) int {
			return cmp.Or(cmp.Compare(b.Saved(), a.Saved()), cmp.Compare(a.Name, b.Name))
		})
	}
	for _, list := range [][]Metric{r.RemoveRules, r.AfterRules, r.Kept, r.Unchecked} {
		slices.SortFunc(list, func(a, b Metric) int {
			return cmp.Or(cmp.Compare(b.Series, a.Series), cmp.Compare(a.Name, b.Name))
		})
	}
}

func notNil[T any](list []T) []T {
	if list == nil {
		return []T{}
	}
	return list
}

// Read reads a report that was written as JSON.
func Read(in io.Reader) (Report, error) {
	decoder := json.NewDecoder(in)
	decoder.DisallowUnknownFields() // finds typing errors, and files that are no report
	var r Report
	if err := decoder.Decode(&r); err != nil {
		return Report{}, fmt.Errorf("this is not a report made with \"recommend --format json\": %w", err)
	}
	return r, nil
}
