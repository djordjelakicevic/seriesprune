package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/djordjelakicevic/seriesprune/internal/promql"
	"github.com/djordjelakicevic/seriesprune/internal/usage"
)

type analyzeOptions struct {
	sourceOptions // embedded: its fields and methods can be used directly

	queries []string
	sources bool
	unused  bool
}

func analyzeCommand() *cobra.Command {
	var opts analyzeOptions
	cmd := &cobra.Command{
		Use:   "analyze",
		Short: "Work out which metrics and labels are used",
		Long: `analyze reports which metrics are used, which of their labels, and by what.
With --mimir-url it also lists the metrics that nothing uses, and puts the
metrics with the most series first.

It reads Grafana dashboards and alert rules (--grafana-url), Mimir rules and
series counts (--mimir-url), Mimir's query log in Loki (--loki-url) and single
queries (--query). Give at least one.

` + accessHelp,
		Example: `  seriesprune analyze --query 'sum by (job) (rate(http_requests_total{code="500"}[5m]))'
  seriesprune analyze --grafana-url https://grafana.example.com \
    --mimir-url https://mimir.example.com/prometheus --tenant demo \
    --loki-url https://loki.example.com --loki-selector '{namespace="mimir"}'`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := analyze(cmd.Context(), cmd.OutOrStdout(), cmd.ErrOrStderr(), opts); err != nil {
				return fmt.Errorf("analyze: %w", err)
			}
			return nil
		},
	}
	opts.addFlags(cmd)
	flags := cmd.Flags()
	flags.BoolVar(&opts.sources, "sources", false, "list the dashboards and rules that use each metric")
	flags.BoolVar(&opts.unused, "unused", false, "list only the metrics that nothing uses (needs --mimir-url)")
	cmd.MarkFlagsMutuallyExclusive("sources", "unused")
	// StringArray, not StringSlice: a slice flag would split queries at commas.
	flags.StringArrayVarP(&opts.queries, "query", "q", nil, "PromQL query to analyze (repeatable)")
	return cmd
}

// analyze reads all requested sources and prints what they use. The table goes
// to out; progress and warnings go to log, so that out can be piped.
func analyze(ctx context.Context, out, log io.Writer, opts analyzeOptions) error {
	if opts.grafanaURL == "" && opts.mimirURL == "" && opts.lokiURL == "" && len(opts.queries) == 0 {
		return errors.New("nothing to read: use --grafana-url, --mimir-url, --loki-url or --query")
	}
	if err := opts.check(); err != nil {
		return err
	}
	if opts.unused && opts.mimirURL == "" {
		return errors.New("--unused also needs --mimir-url, to know which metrics exist")
	}

	a, err := readSources(ctx, log, opts.sourceOptions)
	if err != nil {
		return err
	}
	for i, query := range opts.queries {
		selectors, err := promql.Analyze(query)
		if err != nil {
			return fmt.Errorf("query %d: %w", i+1, err)
		}
		a.model.Add(usage.Source{Kind: usage.Query, Name: fmt.Sprintf("--query %d", i+1)}, selectors)
	}
	metrics := a.model.Metrics(slices.Collect(maps.Keys(a.series)))
	if a.series != nil {
		slices.SortStableFunc(metrics, func(x, y usage.Metric) int {
			return cmp.Compare(a.series[y.Name], a.series[x.Name]) // most series first
		})
		a.reportUnused(metrics, opts)
	}
	switch {
	case opts.unused:
		return printUnused(out, metrics, a.series)
	case opts.sources:
		printSources(out, metrics, a.series)
		return nil
	default:
		return printTable(out, metrics, a.series)
	}
}

// reportUnused sums up what nothing uses, and warns about anything that could
// make a metric look unused although it isn't.
func (a *analysis) reportUnused(metrics []usage.Metric, opts analyzeOptions) {
	a.warnMissing(opts.sourceOptions)
	unused, unusedSeries, total := 0, 0, 0
	for _, m := range metrics {
		total += a.series[m.Name]
		if m.Unnamed {
			a.warn("%s doesn't name the metrics it reads, so it doesn't count as use of any. Found in: %s.", m.Name, describeUse(m))
		}
		if !m.Used() {
			unused++
			unusedSeries += a.series[m.Name]
		}
	}
	percent := 0.0
	if total > 0 {
		percent = 100 * float64(unusedSeries) / float64(total)
	}
	fmt.Fprintf(a.log, "Nothing uses %d of the %d metrics. They have %d of the %d active series (%.0f%%).\n",
		unused, len(a.series), unusedSeries, total, percent)
}

func printTable(out io.Writer, metrics []usage.Metric, series map[string]int) error {
	table := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	if series == nil {
		fmt.Fprintln(table, "METRIC\tUSED BY\tLABELS USED")
	} else {
		fmt.Fprintln(table, "METRIC\tSERIES\tUSED BY\tLABELS USED")
	}
	for _, m := range metrics {
		fmt.Fprintf(table, "%s\t", m.Name)
		if series != nil {
			fmt.Fprintf(table, "%s\t", describeSeries(m, series))
		}
		fmt.Fprintf(table, "%s\t%s\n", describeUse(m), describeLabels(m))
	}
	return table.Flush()
}

// printUnused prints the metrics that nothing uses.
func printUnused(out io.Writer, metrics []usage.Metric, series map[string]int) error {
	table := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(table, "UNUSED METRIC\tSERIES")
	for _, m := range metrics {
		if !m.Used() {
			fmt.Fprintf(table, "%s\t%d\n", m.Name, series[m.Name])
		}
	}
	return table.Flush()
}

// printSources prints each metric with everything that uses it.
func printSources(out io.Writer, metrics []usage.Metric, series map[string]int) {
	for _, m := range metrics {
		fmt.Fprintln(out, m.Name)
		if series != nil {
			fmt.Fprintf(out, "  series: %s\n", describeSeries(m, series))
		}
		if !m.Used() {
			fmt.Fprintln(out, "  used by nothing")
			continue
		}
		fmt.Fprintf(out, "  labels: %s\n", describeLabels(m))
		for _, s := range m.Sources {
			fmt.Fprintf(out, "  %s: %s\n", s.Kind, s.Name)
		}
		if m.Runs.Count > 0 {
			fmt.Fprintf(out, "  query log, queries of dashboards, rules or alerts: %d times, last on %s\n", m.Runs.Count, m.Runs.Last.Format(time.DateOnly))
		}
		if m.Others.Count > 0 {
			fmt.Fprintf(out, "  query log, other queries: %d times, last on %s\n", m.Others.Count, m.Others.Last.Format(time.DateOnly))
		}
	}
}

// describeSeries returns the number of series, or "-" for a name pattern.
func describeSeries(m usage.Metric, series map[string]int) string {
	if m.Pattern {
		return "-"
	}
	return strconv.Itoa(series[m.Name])
}

// describeUse returns, for example, "2 dashboards, 1 rule, other queries".
// "Other queries" are in the query log, but in no dashboard, rule or alert.
func describeUse(m usage.Metric) string {
	if !m.Used() {
		return "nothing"
	}
	var parts []string
	for _, kind := range []usage.Kind{usage.Dashboard, usage.Rule, usage.Alert, usage.Query} {
		n := 0
		for _, s := range m.Sources {
			if s.Kind == kind {
				n++
			}
		}
		switch {
		case n == 1:
			parts = append(parts, fmt.Sprintf("1 %s", kind))
		case n > 1 && kind == usage.Query:
			parts = append(parts, fmt.Sprintf("%d queries", n))
		case n > 1:
			parts = append(parts, fmt.Sprintf("%d %ss", n, kind))
		}
	}
	if m.Others.Count > 0 {
		parts = append(parts, "other queries")
	}
	return strings.Join(parts, ", ")
}

func describeLabels(m usage.Metric) string {
	names := strings.Join(m.Labels, ", ")
	switch {
	case !m.Used():
		return "-"
	case m.AllLabels && names != "":
		return "all (names " + names + ")"
	case m.AllLabels:
		return "all"
	case names == "":
		return "none"
	default:
		return names
	}
}
