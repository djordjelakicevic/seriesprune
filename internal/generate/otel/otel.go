// Package otel writes config for the OpenTelemetry Collector that applies the
// recommendations: it drops metrics, and adds up series without the labels that
// nobody needs.
//
// The collector sees metrics differently from Mimir. A histogram is a single
// metric x there, and x_bucket, x_count and x_sum only come into being when it
// is sent to Mimir. This package translates between the two.
package otel

import (
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/djordjelakicevic/seriesprune/internal/recommend"
)

// The oldest collectors that understand the config. Removing labels needs the
// option shared_cache, which is newer than the rest.
const (
	minVersion       = "0.146.0"
	minVersionLabels = "0.160.0"
)

// plan is what the config must do, with the names that the collector uses.
type plan struct {
	drop      set            // metrics to drop
	keepCount set            // histograms and summaries to keep only the count of ...
	keepSum   set            // ... or the sum; both is possible
	addUp     map[string]set // metric -> labels to remove
}

type set = map[string]bool

// Skipped is a part of a histogram that is unused but has to stay, because the
// collector can't remove it on its own.
type Skipped struct {
	Metrics int
	Series  int
}

func newPlan(r recommend.Report) (plan, Skipped) {
	p := plan{drop: set{}, keepCount: set{}, keepSum: set{}, addUp: map[string]set{}}
	var skipped Skipped
	for _, d := range r.DropMetrics {
		buckets := func(name string) bool { return name == d.Name || name == d.Name+"_bucket" }
		switch {
		case len(d.StillUsed) == 0:
			p.drop[d.Name] = true
		case slices.ContainsFunc(d.StillUsed, buckets):
			// The count and the sum can't be taken out of a histogram.
			skipped.Metrics += len(d.Metrics)
			skipped.Series += d.Series
			continue
		default:
			p.keepCount[d.Name] = slices.Contains(d.StillUsed, d.Name+"_count")
			p.keepSum[d.Name] = slices.Contains(d.StillUsed, d.Name+"_sum")
		}
		// Usually the collector doesn't know these names. But a program can also
		// send x_count and x_sum without saying that they are a histogram.
		for _, name := range d.Metrics {
			if name != d.Name {
				p.drop[name] = true
			}
		}
	}
	for _, d := range r.DropLabels {
		names := d.Metrics
		if _, split := p.keepCount[d.Name]; !split && d.Type == "histogram" {
			names = []string{d.Name}
		}
		for _, name := range names {
			p.addUp[name] = set{}
			for _, label := range d.Labels {
				p.addUp[name][label] = true
			}
		}
	}
	return p, skipped
}

// Write writes the config. ok is false, and nothing is written, if there is
// nothing that the collector could remove.
func Write(out io.Writer, r recommend.Report) (skipped Skipped, ok bool, err error) {
	p, skipped := newPlan(r)
	if len(p.drop)+len(p.keepCount)+len(p.addUp) == 0 {
		return skipped, false, nil
	}
	_, err = io.WriteString(out, p.config(r.Time))
	return skipped, true, err
}

// Names of the processors in the config.
const (
	filterName     = "filter/seriesprune"
	transformName  = "transform/seriesprune"
	histogramsName = "filter/seriesprune-histograms"
)

func (p plan) config(date string) string {
	split := set{} // histograms that are replaced by their count or sum
	maps.Copy(split, p.keepCount)

	// The steps only work in this order, so the names are listed in it.
	names := []string{filterName}
	if len(split)+len(p.addUp) > 0 {
		names = append(names, transformName)
	}
	if len(split) > 0 {
		names = append(names, histogramsName)
	}

	version := minVersion
	if len(p.addUp) > 0 {
		version = minVersionLabels
	}
	w := &writer{}
	w.line(0, "# Made by seriesprune from its report of %s. Needs OpenTelemetry Collector %s or newer.", oneLine(date), version)
	w.line(0, "#")
	w.line(0, "# Add these processors to the collector that scrapes the metrics, not to one behind it, and use them in")
	w.line(0, "# its metrics pipeline in this order, before batch:")
	w.line(0, "#")
	w.line(0, "#   processors: [memory_limiter, %s, batch]", strings.Join(names, ", "))
	w.line(0, "#")
	w.line(0, "# To undo it, remove them from the pipeline again.")
	w.line(0, "processors:")
	p.filter(w, split)
	if len(split)+len(p.addUp) > 0 {
		p.transform(w)
	}
	if len(split) > 0 {
		w.line(1, "%s:", histogramsName)
		w.line(2, "error_mode: ignore")
		w.line(2, "metric_conditions:")
		w.line(3, "# Their counts and sums are metrics of their own now.")
		w.expression(3, "", split)
	}
	return w.String()
}

func (p plan) filter(w *writer, split set) {
	w.line(1, "%s:", filterName)
	w.line(2, "error_mode: ignore")
	w.line(2, "metric_conditions:")
	if len(p.drop) > 0 {
		w.line(3, "# Nothing uses these metrics.")
		w.expression(3, "", p.drop)
	}
	changed := set{}
	maps.Copy(changed, split)
	for name := range p.addUp {
		// A metric that is made by the next processor isn't there yet.
		changed[name] = true
	}
	if len(changed) > 0 {
		w.line(3, "# When a series ends, the collector sends a mark instead of a value. The next processor would")
		w.line(3, "# take it for a 0, or lose the whole sum because of it.")
		w.expression(3, "datapoint.flags == FLAG_NO_RECORDED_VALUE and ", changed)
	}
}

func (p plan) transform(w *writer) {
	w.line(1, "%s:", transformName)
	w.line(2, "error_mode: ignore")
	w.line(2, "metric_statements:")
	if len(p.keepCount) > 0 {
		w.line(3, "# Only the count or the sum of these histograms is in use, not the buckets.")
		w.line(3, "- conditions:")
		for _, kind := range []string{"HISTOGRAM", "EXPONENTIAL_HISTOGRAM", "SUMMARY"} {
			w.line(5, "- metric.type == METRIC_DATA_TYPE_%s", kind)
		}
		w.line(4, "statements:")
		// "false" says that the result is not a counter. It is one, but then
		// some exporters would add _total to its name.
		w.expression(5, "extract_count_metric(false) where ", wanted(p.keepCount))
		w.expression(5, "extract_sum_metric(false) where ", wanted(p.keepSum))
	}
	if len(p.addUp) == 0 {
		return
	}
	names := set{}
	for name := range p.addUp {
		names[name] = true
	}
	w.line(3, "# Remove labels that no query needs. Only series with the same time are added up, but some programs,")
	w.line(3, "# such as cAdvisor, send a time of their own for each series. So all get the current time.")
	w.line(3, "- shared_cache: true")
	w.line(4, "conditions:")
	w.expression(5, "", names)
	w.line(4, "statements:")
	w.line(5, `- set(datapoint.cache["now"], UnixNano(Now())) where datapoint.cache["now"] == nil`)
	w.line(5, `- set(datapoint.time_unix_nano, datapoint.cache["now"])`)
	for _, name := range slices.Sorted(maps.Keys(p.addUp)) {
		for _, label := range slices.Sorted(maps.Keys(p.addUp[name])) {
			w.scalar(5, fmt.Sprintf("delete_key(datapoint.attributes, %s) where metric.name == %s", quote(label), quote(name)))
		}
	}
	w.line(3, "# Add up the series that are the same now.")
	w.line(3, "- conditions:")
	w.expression(5, "", names)
	w.line(4, "statements:")
	w.line(5, `- aggregate_on_attributes("sum")`)
}

// wanted returns the names that are set to true.
func wanted(names set) set {
	result := maps.Clone(names)
	maps.DeleteFunc(result, func(_ string, ok bool) bool { return !ok })
	return result
}

// writer writes YAML line by line. A YAML library would work too, but it can't
// place the comments and line breaks that make the config easy to review.
type writer struct{ strings.Builder }

func (w *writer) line(indent int, format string, args ...any) {
	w.WriteString(strings.Repeat("  ", indent))
	fmt.Fprintf(w, format+"\n", args...)
}

// scalar writes a list item with an expression that contains names.
func (w *writer) scalar(indent int, text string) {
	w.line(indent, "- |-")
	w.line(indent+1, "%s", text)
}

// expression writes a list item that is true for the given metrics. One list
// of names is much faster than a condition per name: the collector compares
// every metric of every scrape with it. With one name per line, a change is easy
// to see in Git. Without names, it writes nothing.
func (w *writer) expression(indent int, before string, names set) {
	if len(names) == 0 {
		return
	}
	w.line(indent, "- |-")
	w.line(indent+1, "%sContainsValue([", before)
	sorted := slices.Sorted(maps.Keys(names))
	for i, name := range sorted {
		comma := ","
		if i == len(sorted)-1 {
			comma = ""
		}
		w.line(indent+2, "%s%s", quote(name), comma)
	}
	w.line(indent+1, "], metric.name)")
}

// quote writes a name for use in an expression. The collector replaces
// ${NAME} in its config by an environment variable; $$ stands for a plain $.
func quote(name string) string {
	return strings.ReplaceAll(strconv.Quote(name), "$", "$$")
}

func oneLine(text string) string { return strings.Join(strings.Fields(text), " ") }
