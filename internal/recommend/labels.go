package recommend

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/sync/errgroup"

	"github.com/djordjelakicevic/seriesprune/internal/source/httpapi"
	"github.com/djordjelakicevic/seriesprune/internal/source/promapi"
	"github.com/djordjelakicevic/seriesprune/internal/usage"
)

// concurrency is the number of metrics that are checked at the same time. The
// questions are real queries, so more would be felt by the users of Mimir.
const concurrency = 4

// Mimir answers questions about metrics. It is implemented by promapi.Client.
type Mimir interface {
	LabelNames(ctx context.Context, metric string) ([]string, error)
	Value(ctx context.Context, query string) (int, error)
}

// addLabels looks for labels that no query needs and that cost series.
func (r *Report) addLabels(ctx context.Context, in Input, families []family, mimir Mimir) error {
	target, err := targetLabels(ctx, mimir)
	if err != nil {
		return fmt.Errorf("finding out what identifies a target: %w", err)
	}
	if target == nil {
		r.Warnings = append(r.Warnings, "Mimir has no metric \"up\", so scrape targets can't be told apart. No labels are recommended for removal.")
	}

	var mu sync.Mutex // protects r
	group, ctx := errgroup.WithContext(ctx)
	group.SetLimit(concurrency)
	for _, f := range families {
		c, ok := candidate(in, f)
		if !ok {
			continue
		}
		group.Go(func() error {
			drop, aggregate, err := c.check(ctx, mimir, target)
			mu.Lock()
			defer mu.Unlock()
			// Mimir refuses queries over too many series. That says nothing
			// about the other metrics, so continue with those.
			var status httpapi.StatusError
			if errors.As(err, &status) {
				r.Unchecked = append(r.Unchecked, Metric{Name: f.name, Series: c.series, Reason: err.Error()})
				return nil
			}
			if err != nil {
				return fmt.Errorf("checking the labels of %s: %w", f.name, err)
			}
			switch {
			case drop == nil:
			case drop.Reason == "":
				r.DropLabels = append(r.DropLabels, *drop)
			default:
				r.ReviewLabels = append(r.ReviewLabels, *drop)
			}
			if aggregate != nil {
				r.Aggregate = append(r.Aggregate, *aggregate)
			}
			return nil
		})
	}
	return group.Wait()
}

// targetLabels returns the labels that tell scrape targets apart. Usually these
// are job and instance, but not always: the kubelet, for example, is scraped
// several times with different paths. The metric "up" has exactly one series
// per target, so it shows which labels are needed. The result is nil if there
// is no such metric.
func targetLabels(ctx context.Context, mimir Mimir) ([]string, error) {
	up := []string{"up"}
	targets, err := count(ctx, mimir, up, nil)
	if err != nil || targets == 0 {
		return nil, err
	}
	names, err := mimir.LabelNames(ctx, "up")
	if err != nil {
		return nil, err
	}
	others := without(names, []string{"job", "instance"})
	unneeded, err := largestWithout(ctx, mimir, up, others, targets)
	if err != nil {
		return nil, err
	}
	return append([]string{"job", "instance"}, without(others, unneeded)...), nil
}

// largestWithout returns labels that can be removed together without having
// fewer than the given number of series left.
func largestWithout(ctx context.Context, mimir Mimir, metrics, labels []string, series int) ([]string, error) {
	var removed []string
	for _, label := range labels {
		try := append(slices.Clone(removed), label)
		n, err := count(ctx, mimir, metrics, try)
		if err != nil {
			return nil, err
		}
		if n == series {
			removed = try
		}
	}
	return removed, nil
}

// labelCandidate is a metric or histogram whose labels are worth a look.
type labelCandidate struct {
	family family
	kind   string // the type of the metric
	names  []string
	series int
	needed map[string]bool
	usedBy map[usage.Source]bool
	others int // runs of queries that are only in the query log
}

// candidate sums up what the queries need from a family. ok is false if they
// need all labels, or if there is nothing to save.
func candidate(in Input, f family) (c labelCandidate, ok bool) {
	c = labelCandidate{
		family: f,
		kind:   typeOf(in.Types, f),
		// These two are part of what a histogram and a summary are.
		needed: map[string]bool{"le": true, "quantile": true},
		usedBy: map[usage.Source]bool{},
	}
	maps.Copy(c.needed, in.KeepLabels)
	for _, m := range f.parts {
		if !m.Used() {
			continue // will be dropped as a whole
		}
		if m.AllLabels || m.EachSeries || notScraped(m.Name) != "" {
			return c, false
		}
		c.names = append(c.names, m.Name)
		c.series += in.Series[m.Name]
		c.others += m.Others.Count
		for _, label := range m.Labels {
			c.needed[label] = true
		}
		for _, s := range m.Sources {
			c.usedBy[s] = true
		}
	}
	return c, c.series > 1
}

// typeOf returns the type of a family. If Mimir doesn't know it, the name often
// tells: counters end in _total.
func typeOf(types map[string]string, f family) string {
	for _, name := range append([]string{f.name}, partNames(f)...) {
		if t := types[name]; t != "" && t != "unknown" {
			return t
		}
	}
	names := partNames(f)
	switch {
	case slices.Contains(names, f.name+"_bucket"):
		return "histogram"
	case slices.Contains(names, f.name+"_count"):
		return "summary"
	case strings.HasSuffix(f.name, "_total"):
		return "counter"
	default:
		return "unknown"
	}
}

func partNames(f family) []string {
	names := make([]string, len(f.parts))
	for i, m := range f.parts {
		names[i] = m.Name
	}
	return names
}

// check counts how many series would be left without the labels that nobody
// needs. target are the labels that tell scrape targets apart.
//
// drop is what can be saved inside each target: the target sends all these
// series at once, so whatever scrapes it can add them up. aggregate is what can
// be saved on top of that by adding up series of different targets. This needs
// a program that sees all of them. Both are nil if there is nothing to save.
func (c labelCandidate) check(ctx context.Context, mimir Mimir, target []string) (drop, aggregate *LabelDrop, err error) {
	all := map[string]bool{}
	for _, name := range c.names {
		names, err := mimir.LabelNames(ctx, name)
		if err != nil {
			return nil, nil, err
		}
		for _, label := range names {
			all[label] = true
		}
	}
	needed := slices.Sorted(maps.Keys(c.needed))
	unneeded := without(slices.Sorted(maps.Keys(all)), needed)
	if len(unneeded) == 0 {
		return nil, nil, nil
	}

	before, err := count(ctx, mimir, c.names, nil)
	if err != nil {
		return nil, nil, err
	}
	left := before
	var dropped []string
	// Without job and instance on the metric, there is no telling which series
	// come from the same target.
	if target != nil && all["job"] && all["instance"] {
		if dropped, left, err = c.cheapest(ctx, mimir, nil, without(unneeded, target), before); err != nil {
			return nil, nil, err
		}
		if left < before {
			drop = c.result(dropped, needed, all, before, left)
			if drop.Reason, err = c.doubt(ctx, mimir, dropped); err != nil {
				return nil, nil, err
			}
		}
	}
	labels, after, err := c.cheapest(ctx, mimir, dropped, without(unneeded, dropped), left)
	if err != nil {
		return nil, nil, err
	}
	if after < left {
		aggregate = c.result(labels, needed, all, left, after)
	}
	return drop, aggregate, nil
}

// doubt returns why adding up the series without the given labels may be wrong,
// or "" if there is no reason to think so.
func (c labelCandidate) doubt(ctx context.Context, mimir Mimir, labels []string) (string, error) {
	if c.kind != "counter" && c.kind != "histogram" {
		return "not known to be a counter or a histogram", nil
	}
	// The parts of a histogram come and go together, so one of them is enough.
	// _bucket has the most series: take another one if possible.
	metric := c.names[0]
	for _, name := range c.names {
		if !strings.HasSuffix(name, "_bucket") {
			metric = name
		}
	}
	n, err := mimir.Value(ctx, fallingSums(metric, labels))
	if err != nil {
		return "", err
	}
	if n > 0 {
		return fmt.Sprintf("sums that would have fallen without a restart in the last 6 hours: %d", n), nil
	}
	return "", nil
}

// fallingSums returns a query that counts the sums that would have gone wrong
// in the last 6 hours, had the series been added up without the given labels.
//
// A sum goes wrong when one of its series disappears while others go on. It
// falls, rate() takes that for a restart of the counter, and shows a peak that
// never was. A real restart is no problem, because then all series start again:
// the last part of the query leaves those out.
func fallingSums(metric string, labels []string) string {
	m, l := promapi.Selector(metric), quoteLabels(labels)
	gone := fmt.Sprintf("count without (%s) (%s offset 1m unless %s)", l, m, m)
	others := fmt.Sprintf("count without (%s) (%s and %s offset 1m)", l, m, m)
	restarted := fmt.Sprintf("count without (%s) (resets(%s[3m]) > 0)", l, m)
	return fmt.Sprintf("count(count_over_time((%s and %s unless %s)[6h:1m]))", gone, others, restarted)
}

// cheapest counts the series that are left after removing labels, in addition
// to those already removed; before is the number without removing them. Many
// labels don't make a difference, because they have the same value on all
// series of a target. Those are left out of the result: removing them saves
// nothing.
func (c labelCandidate) cheapest(ctx context.Context, mimir Mimir, removed, labels []string, before int) ([]string, int, error) {
	if len(labels) == 0 {
		return nil, before, nil
	}
	left, err := count(ctx, mimir, c.names, slices.Concat(removed, labels))
	if err != nil {
		return nil, 0, err
	}
	if left == before {
		return nil, before, nil
	}
	needed := labels
	for _, label := range labels {
		try := without(needed, []string{label})
		n, err := count(ctx, mimir, c.names, slices.Concat(removed, try))
		if err != nil {
			return nil, 0, err
		}
		if n == left {
			needed = try
		}
	}
	return needed, left, nil
}

func (c labelCandidate) result(labels, needed []string, existing map[string]bool, before, after int) *LabelDrop {
	return &LabelDrop{
		Name: c.family.name, Type: c.kind, Metrics: c.names, Labels: labels, Before: before, After: after,
		Needed: slices.DeleteFunc(slices.Clone(needed), func(label string) bool { return !existing[label] }),
		UsedBy: slices.SortedFunc(maps.Keys(c.usedBy), func(a, b usage.Source) int {
			return strings.Compare(string(a.Kind)+a.Name, string(b.Kind)+b.Name)
		}),
		Queries: c.others,
	}
}

// without returns the labels that are not in remove.
func without(labels, remove []string) []string {
	return slices.DeleteFunc(slices.Clone(labels), func(l string) bool { return slices.Contains(remove, l) })
}

// plainLabelRE matches label names that need no quotes in PromQL.
var plainLabelRE = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)

// quoteLabels writes a list of labels as PromQL wants it.
func quoteLabels(labels []string) string {
	quoted := make([]string, len(labels))
	for i, label := range labels {
		quoted[i] = label
		if !plainLabelRE.MatchString(label) {
			quoted[i] = strconv.Quote(label)
		}
	}
	return strings.Join(quoted, ", ")
}

// count returns how many series the metrics have together, once the given
// labels are removed.
func count(ctx context.Context, mimir Mimir, metrics, removed []string) (int, error) {
	total := 0
	for _, metric := range metrics {
		query := "count(" + promapi.Selector(metric) + ")"
		if len(removed) > 0 {
			query = fmt.Sprintf("count(count without (%s) (%s))", quoteLabels(removed), promapi.Selector(metric))
		}
		n, err := mimir.Value(ctx, query)
		if err != nil {
			return 0, err
		}
		total += n
	}
	return total, nil
}
