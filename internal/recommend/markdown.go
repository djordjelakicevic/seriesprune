package recommend

import (
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/djordjelakicevic/seriesprune/internal/usage"
)

// maxSources is how many dashboards, rules and alerts are named per metric. The
// JSON report names them all.
const maxSources = 3

// Markdown writes the report for people. JSON is for programs.
func (r *Report) Markdown(out io.Writer) error {
	w := &markdown{total: r.Total.Series}
	w.line("# What can be removed from Mimir")
	w.line("")
	w.line("%s", r.checked())
	w.line("")
	for i, warning := range r.Warnings {
		if i > 0 {
			w.line(">") // starts a new paragraph inside the quote
		}
		w.line("> **Warning:** %s", escape(warning))
	}
	if len(r.Warnings) > 0 {
		w.line("")
	}
	if len(r.BlockedBy) > 0 {
		w.blocked(r)
	} else {
		w.summary(r)
		w.dropMetrics(r.DropMetrics)
		w.dropLabels(r.DropLabels)
		w.removeRules(r)
		w.information(r)
	}
	_, err := io.WriteString(out, w.text.String())
	return err
}

func (r *Report) checked() string {
	c := r.Checked
	text := fmt.Sprintf("%s. Looked for use in %d dashboards, %d Grafana alert rules, %d Mimir rules",
		r.Time, c.Dashboards, c.Alerts, c.Rules)
	if c.LogSince != "" {
		text += fmt.Sprintf(" and %d logged queries since %s", c.LoggedQueries, c.LogSince)
	}
	return text + fmt.Sprintf(". Mimir has %d metrics with %d active series.", r.Total.Metrics, r.Total.Series)
}

type markdown struct {
	text  strings.Builder
	total int // all series in Mimir
}

func (w *markdown) line(format string, args ...any) {
	fmt.Fprintf(&w.text, format+"\n", args...)
}

func (w *markdown) table(columns ...string) {
	w.line("| %s |", strings.Join(columns, " | "))
	w.line("|%s", strings.Repeat(" --- |", len(columns)))
}

// share returns a number of series with its share of the total: "120 (3.4%)".
func (w *markdown) share(series int) string {
	if w.total == 0 {
		return fmt.Sprint(series)
	}
	return fmt.Sprintf("%d (%.1f%%)", series, 100*float64(series)/float64(w.total))
}

func (w *markdown) blocked(r *Report) {
	w.line("## No recommendations")
	w.line("")
	w.line("The queries below don't say which metrics they read. They could read any metric, so nothing is safe to remove:")
	w.line("")
	for _, s := range r.BlockedBy {
		w.line("- %s", describeSource(s))
	}
	w.line("")
	w.line("Look at each of them. If it may lose metrics that nothing else uses, run this again with `--ignore-unnamed` and its name.")
	w.line("Apart from these, nothing uses %d metrics with %s series.", r.Unused.Metrics, w.share(r.Unused.Series))
}

func (w *markdown) summary(r *Report) {
	metrics, metricSeries, labelSeries := 0, 0, 0
	for _, d := range r.DropMetrics {
		metrics += len(d.Metrics)
		metricSeries += d.Series
	}
	for _, d := range r.DropLabels {
		labelSeries += d.Saved()
	}
	w.table("Recommendation", "Count", "Series saved")
	w.line("| Drop metrics that nothing uses | %d | %s |", metrics, w.share(metricSeries))
	w.line("| Remove labels that no query needs | %d | %s |", len(r.DropLabels), w.share(labelSeries))
	w.line("| Remove recording rules whose result nothing uses | %d | %s |", len(r.RemoveRules), w.share(sum(r.RemoveRules)))
	w.line("| **Together** | | **%s** |", w.share(metricSeries+labelSeries+sum(r.RemoveRules)))
	w.line("")
}

func (w *markdown) dropMetrics(drops []MetricDrop) {
	if len(drops) == 0 {
		return
	}
	w.line("## Drop these metrics")
	w.line("")
	w.line("No dashboard, rule, alert or query that was read uses them.")
	w.line("")
	w.table("Metric", "Series saved", "Note")
	for _, d := range drops {
		w.line("| %s | %s | %s |", code(d.Name), w.share(d.Series), describeParts(d))
	}
	w.line("")
}

// describeParts says which parts of a histogram are meant, by their endings.
func describeParts(d MetricDrop) string {
	endings := func(names []string) string {
		short := make([]string, len(names))
		for i, name := range names {
			if short[i] = strings.TrimPrefix(name, d.Name); short[i] == "" {
				short[i] = name
			}
		}
		return codes(short)
	}
	switch {
	case len(d.StillUsed) > 0:
		return "only " + endings(d.Metrics) + "; still in use: " + endings(d.StillUsed)
	case len(d.Metrics) > 1:
		return endings(d.Metrics)
	default:
		return ""
	}
}

func (w *markdown) dropLabels(drops []LabelDrop) {
	if len(drops) == 0 {
		return
	}
	w.line("## Remove these labels")
	w.line("")
	w.line("These metrics are in use, but no query needs the labels. Series that differ only in these labels must be")
	w.line("**added up**, which the OpenTelemetry Collector can do. A plain `labeldrop` would lose data.")
	w.line("")
	w.line("If one of the series that are added up disappears while the others go on, the sum falls. `rate()` takes that for a")
	w.line("restart and shows a peak that never was. This did not happen to these metrics in the last 6 hours.")
	w.line("")
	w.labelTable(drops)
}

func (w *markdown) labelTable(drops []LabelDrop) {
	w.table("Metric", "Remove", "Series", "Saved", "Labels that are needed", "Used by")
	for _, d := range drops {
		w.line("| %s | %s | %d → %d | %s | %s | %s |", code(d.Name), codes(d.Labels), d.Before, d.After,
			w.share(d.Saved()), codes(d.Needed), describeUse(d))
	}
	w.line("")
}

func (w *markdown) removeRules(r *Report) {
	if len(r.RemoveRules) == 0 {
		return
	}
	w.line("## Remove these recording rules")
	w.line("")
	w.line("Nothing uses the metrics that they make.")
	w.line("")
	w.metricTable("Rule", r.RemoveRules)
	if len(r.AfterRules) > 0 {
		w.line("After that, nothing uses these metrics either, because only those rules read them:")
		w.line("")
		w.metricTable("Metric", r.AfterRules)
	}
}

func (w *markdown) information(r *Report) {
	if len(r.ReviewLabels)+len(r.Aggregate)+len(r.Kept)+len(r.Unchecked) == 0 {
		return
	}
	w.line("# For information")
	w.line("")
	w.line("These are not recommendations, and are not part of the numbers above.")
	w.line("")
	if len(r.ReviewLabels) > 0 {
		w.line("## Labels to look at yourself")
		w.line("")
		w.line("Every query found adds the series up, but doing that before they are stored may be wrong:")
		w.line("")
		w.line("- For values that are not counters, such as temperatures, a sum makes no sense in later queries.")
		w.line("- A sum that falls without a restart makes `rate()` show a peak that never was.")
		w.line("")
		w.table("Metric", "Remove", "Series", "Reason")
		for _, d := range r.ReviewLabels {
			w.line("| %s | %s | %d → %d | %s |", code(d.Name), codes(d.Labels), d.Before, d.After, escape(d.Reason))
		}
		w.line("")
	}
	if len(r.Aggregate) > 0 {
		w.line("## Labels that need adding up across targets")
		w.line("")
		w.line("No query needs these labels, but they tell scrape targets apart, such as pods. To remove them, one program must see")
		w.line("the series of all targets and add them up. seriesprune can't generate config for that yet.")
		w.line("")
		w.labelTable(r.Aggregate)
	}
	if len(r.Kept) > 0 {
		w.line("## Unused, but can't be dropped at scrape time")
		w.line("")
		w.metricTable("Metric", r.Kept)
	}
	if len(r.Unchecked) > 0 {
		w.line("## Labels that could not be checked")
		w.line("")
		w.line("Mimir refused to count the series, probably because there are too many.")
		w.line("")
		w.metricTable("Metric", r.Unchecked)
	}
}

func (w *markdown) metricTable(title string, metrics []Metric) {
	withReason := slices.ContainsFunc(metrics, func(m Metric) bool { return m.Reason != "" })
	if withReason {
		w.table(title, "Series", "Reason")
	} else {
		w.table(title, "Series")
	}
	for _, m := range metrics {
		if withReason {
			w.line("| %s | %s | %s |", code(m.Name), w.share(m.Series), escape(m.Reason))
		} else {
			w.line("| %s | %s |", code(m.Name), w.share(m.Series))
		}
	}
	w.line("")
}

func sum(metrics []Metric) int {
	n := 0
	for _, m := range metrics {
		n += m.Series
	}
	return n
}

// describeUse names what uses a metric, or the first few of them.
func describeUse(d LabelDrop) string {
	var parts []string
	for i, s := range d.UsedBy {
		if i == maxSources {
			parts = append(parts, fmt.Sprintf("%d more", len(d.UsedBy)-maxSources))
			break
		}
		parts = append(parts, describeSource(s))
	}
	if d.Queries > 0 {
		parts = append(parts, "other queries")
	}
	return strings.Join(parts, ", ")
}

func describeSource(s usage.Source) string {
	return fmt.Sprintf("%s “%s”", s.Kind, escape(s.Name))
}

func code(name string) string { return "`" + escape(name) + "`" }

func codes(names []string) string {
	if len(names) == 0 {
		return "none"
	}
	quoted := make([]string, len(names))
	for i, name := range names {
		quoted[i] = code(name)
	}
	return strings.Join(quoted, ", ")
}

// escape keeps titles that people chose from breaking the table or adding
// markup of their own: the report may end up in a pull request.
var escaper = strings.NewReplacer("|", `\|`, "\n", " ", "\r", " ", "`", "'", "<", "&lt;", "[", `\[`)

func escape(text string) string { return escaper.Replace(text) }
