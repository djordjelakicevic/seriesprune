// Package promop writes config for the Prometheus Operator that applies the
// recommendations: metricRelabelings for ServiceMonitors and PodMonitors, which
// drop metrics right after a target was scraped.
//
// Labels are not removed. Without a label, some series become equal and must be
// added up, and relabeling can't do that.
package promop

import (
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/djordjelakicevic/seriesprune/internal/recommend"
)

// Metrics returns the metrics that can be dropped. skipped are the unused ones
// that have to stay.
//
// Of a histogram that is partly in use, only the buckets are dropped. The count
// and the sum are few series, and if the OpenTelemetry Collector does the
// scraping, it throws the whole histogram away when its count is missing.
func Metrics(r recommend.Report) (drop, skipped []string) {
	for _, d := range r.DropMetrics {
		for _, name := range d.Metrics {
			if len(d.StillUsed) > 0 && name != d.Name && name != d.Name+"_bucket" {
				skipped = append(skipped, name)
			} else {
				drop = append(drop, name)
			}
		}
	}
	slices.Sort(drop)
	slices.Sort(skipped)
	return drop, skipped
}

// Write writes the metricRelabelings for each job. metrics are the metrics to
// drop, by the job that has them.
func Write(out io.Writer, date string, metrics map[string][]string) error {
	var w strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&w, format+"\n", args...) }

	line("# Made by seriesprune from its report of %s.", strings.Join(strings.Fields(date), " "))
	line("#")
	line("# There is one part per job. Add it to the endpoints of the ServiceMonitor (or the podMetricsEndpoints of the")
	line("# PodMonitor) that scrapes the job. Usually the job has the name of the Kubernetes Service. If there are")
	line("# metricRelabelings already, add the item to that list. To undo it, remove the item again.")
	for _, job := range slices.Sorted(maps.Keys(metrics)) {
		names := metrics[job]
		line("---")
		line("# Job %s: %d metrics", strconv.Quote(job), len(names))
		line("metricRelabelings:")
		line("  - action: drop")
		line("    sourceLabels: [__name__]")
		// A backslash at the end of a line continues the text on the next line,
		// without a space. So this is one long expression, but with one name per
		// line, which makes changes easy to see in Git.
		line(`    regex: "\`)
		for i, name := range slices.Sorted(slices.Values(names)) {
			end := `|\`
			if i == len(names)-1 {
				end = `"`
			}
			quoted := strconv.Quote(regexp.QuoteMeta(name))
			line("      %s%s", quoted[1:len(quoted)-1], end)
		}
	}
	_, err := io.WriteString(out, w.String())
	return err
}
