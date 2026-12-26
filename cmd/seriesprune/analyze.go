package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/djordjelakicevic/seriesprune/internal/promql"
	"github.com/djordjelakicevic/seriesprune/internal/source/cardinality"
	"github.com/djordjelakicevic/seriesprune/internal/source/grafana"
	"github.com/djordjelakicevic/seriesprune/internal/source/querylog"
	"github.com/djordjelakicevic/seriesprune/internal/source/ruler"
	"github.com/djordjelakicevic/seriesprune/internal/usage"
)

type analyzeOptions struct {
	grafanaURL   string
	mimirURL     string
	tenant       string
	lokiURL      string
	lokiSelector string
	lokiTenant   string
	lokiDays     int
	queries      []string
	sources      bool
	unused       bool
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
queries (--query). Give at least one. It only ever sends GET requests.

Tokens are read from the environment, never from flags:
  GRAFANA_TOKEN or GRAFANA_TOKEN_FILE   service account token, role Viewer.
                                        It must be able to see every dashboard,
                                        including those in restricted folders.
  MIMIR_TOKEN or MIMIR_TOKEN_FILE       optional bearer token
  LOKI_TOKEN or LOKI_TOKEN_FILE         optional bearer token`,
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
	flags := cmd.Flags()
	flags.StringVar(&opts.grafanaURL, "grafana-url", "", "Grafana to read dashboards and alert rules from")
	flags.StringVar(&opts.mimirURL, "mimir-url", "", "Mimir to read rules and series counts from, as in a Grafana data source (ends in /prometheus)")
	flags.StringVar(&opts.tenant, "tenant", "", "Mimir tenant (X-Scope-OrgID)")
	flags.StringVar(&opts.lokiURL, "loki-url", "", "Loki to read Mimir's query log from")
	flags.StringVar(&opts.lokiSelector, "loki-selector", "", `Loki selector for Mimir's logs, for example '{namespace="mimir"}'`)
	flags.StringVar(&opts.lokiTenant, "loki-tenant", "", "Loki tenant (X-Scope-OrgID)")
	flags.IntVar(&opts.lokiDays, "loki-days", 30, "how many days of query log to read")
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
	if opts.lokiURL != "" && opts.lokiSelector == "" {
		return errors.New(`--loki-url also needs --loki-selector, for example '{namespace="mimir"}'`)
	}
	if opts.lokiDays < 1 {
		return errors.New("--loki-days must be at least 1")
	}

	if opts.unused && opts.mimirURL == "" {
		return errors.New("--unused also needs --mimir-url, to know which metrics exist")
	}

	a := analysis{log: log, shapes: map[string]bool{}}
	if opts.grafanaURL != "" {
		if err := a.addGrafana(ctx, opts.grafanaURL); err != nil {
			return err
		}
	}
	if opts.mimirURL != "" {
		if err := a.addMimir(ctx, opts.mimirURL, opts.tenant); err != nil {
			return err
		}
	}
	if opts.lokiURL != "" {
		if err := a.addQueryLog(ctx, opts); err != nil {
			return err
		}
	}
	for i, query := range opts.queries {
		selectors, err := promql.Analyze(query)
		if err != nil {
			return fmt.Errorf("query %d: %w", i+1, err)
		}
		a.model.Add(usage.Source{Kind: usage.Query, Name: fmt.Sprintf("--query %d", i+1)}, selectors)
	}
	if a.unreadable > 0 {
		fmt.Fprintf(log, "Warning: %d queries could not be understood. What they use is not known.\n", a.unreadable)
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

// analysis collects what the sources say.
type analysis struct {
	log        io.Writer
	model      usage.Model
	series     map[string]int // active series per metric; nil if not read
	unreadable int            // queries that could not be parsed

	// shapes of the queries in dashboards, rules and alerts, to recognize them
	// in the query log
	shapes map[string]bool
}

// addShape remembers a query that a dashboard, rule or alert contains.
func (a *analysis) addShape(query string) {
	if shape, err := promql.Shape(query); err == nil {
		a.shapes[shape] = true
	}
}

// reportUnused sums up what nothing uses, and warns about anything that could
// make a metric look unused although it isn't.
func (a *analysis) reportUnused(metrics []usage.Metric, opts analyzeOptions) {
	for _, source := range []struct{ flag, url string }{
		{"--grafana-url", opts.grafanaURL},
		{"--loki-url", opts.lokiURL},
	} {
		if source.url == "" {
			fmt.Fprintf(a.log, "Warning: no %s given. Metrics that are only used there are shown as unused.\n", source.flag)
		}
	}

	unused, unusedSeries, total := 0, 0, 0
	for _, m := range metrics {
		total += a.series[m.Name]
		if m.Unnamed {
			fmt.Fprintf(a.log, "Warning: %s doesn't name the metrics it reads, so it doesn't count as use of any. Found in: %s.\n", m.Name, describeUse(m))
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

// addGrafana adds the use by dashboards and by alert rules stored in Grafana.
func (a *analysis) addGrafana(ctx context.Context, url string) error {
	token, err := secret("GRAFANA_TOKEN")
	if err != nil {
		return err
	}
	client, err := grafana.New(url, token)
	if err != nil {
		return fmt.Errorf("--grafana-url: %w", err)
	}

	dashboards, err := client.Dashboards(ctx)
	if err != nil {
		return fmt.Errorf("reading Grafana: %w", err)
	}
	queries := 0
	for _, d := range dashboards {
		for _, q := range d.Queries {
			queries++
			selectors, err := promql.AnalyzeDashboard(q.Expr, d.Numbers)
			if err != nil {
				a.unreadable++
				fmt.Fprintf(a.log, "Warning: dashboard %q, %q: %v\n", d.Title, q.Panel, err)
				continue
			}
			a.model.Add(usage.Source{Kind: usage.Dashboard, Name: d.Title}, selectors)
			a.addShape(q.Expr)
		}
	}

	alerts, err := client.Alerts(ctx)
	if err != nil {
		return fmt.Errorf("reading Grafana: %w", err)
	}
	for _, alert := range alerts {
		for _, query := range alert.Queries {
			selectors, err := promql.Analyze(query)
			if err != nil {
				a.unreadable++
				fmt.Fprintf(a.log, "Warning: Grafana alert %q: %v\n", alert.Title, err)
				continue
			}
			a.model.Add(usage.Source{Kind: usage.Alert, Name: alert.Title}, selectors)
			a.addShape(query)
		}
	}
	// Grafana leaves out what the token may not see without saying so.
	fmt.Fprintf(a.log, "Read %d dashboards with %d queries, and %d Grafana alert rules. Those hidden from this token are not included.\n",
		len(dashboards), queries, len(alerts))
	return nil
}

// addMimir adds the use by recording and alerting rules stored in Mimir, and
// reads the number of series per metric.
func (a *analysis) addMimir(ctx context.Context, url, tenant string) error {
	token, err := secret("MIMIR_TOKEN")
	if err != nil {
		return err
	}
	rulerClient, err := ruler.New(url, token, tenant)
	if err != nil {
		return fmt.Errorf("--mimir-url: %w", err)
	}
	rules, err := rulerClient.Rules(ctx)
	if err != nil {
		return fmt.Errorf("reading Mimir: %w", err)
	}
	for _, r := range rules {
		selectors, err := promql.Analyze(r.Expr)
		if err != nil {
			a.unreadable++
			fmt.Fprintf(a.log, "Warning: rule %q in group %q: %v\n", r.Name, r.Group, err)
			continue
		}
		a.model.Add(usage.Source{Kind: usage.Rule, Name: r.Name}, selectors)
		a.addShape(r.Expr)
	}
	fmt.Fprintf(a.log, "Read %d rules.\n", len(rules))

	cardinalityClient, err := cardinality.New(url, token, tenant)
	if err != nil {
		return fmt.Errorf("--mimir-url: %w", err)
	}
	a.series, err = cardinalityClient.SeriesCounts(ctx)
	if err != nil {
		return fmt.Errorf("reading Mimir: %w", err)
	}
	total := 0
	for _, n := range a.series {
		total += n
	}
	fmt.Fprintf(a.log, "Mimir has %d metrics with %d active series.\n", len(a.series), total)
	return nil
}

// addQueryLog adds the queries that were really run, from Mimir's log in Loki.
// Call it last: it tells queries of dashboards, rules and alerts from others by
// comparing them with those already read.
func (a *analysis) addQueryLog(ctx context.Context, opts analyzeOptions) error {
	token, err := secret("LOKI_TOKEN")
	if err != nil {
		return err
	}
	client, err := querylog.New(opts.lokiURL, token, opts.lokiTenant)
	if err != nil {
		return fmt.Errorf("--loki-url: %w", err)
	}
	end := time.Now()
	start := end.AddDate(0, 0, -opts.lokiDays)
	log, err := client.Read(ctx, opts.lokiSelector, opts.tenant, start, end)
	if err != nil {
		return fmt.Errorf("reading Loki: %w", err)
	}
	if log.Oldest.IsZero() {
		return errors.New("reading Loki: no query log found: check --loki-selector, --loki-tenant and --tenant")
	}

	runs, others := 0, 0
	for _, q := range log.Queries {
		runs += q.Count
		selectors, err := promql.Analyze(q.Expr)
		if err != nil {
			if !q.Failed { // a query that Mimir didn't understand either uses nothing
				a.unreadable++
				fmt.Fprintf(a.log, "Warning: a query in the query log: %v\n", err)
			}
			continue
		}
		logged := usage.Logged{Count: q.Count, Last: q.Last}
		if shape, err := promql.Shape(q.Expr); err == nil && a.shapes[shape] {
			a.model.AddRuns(logged, selectors)
		} else {
			a.model.AddOthers(logged, selectors)
			others += q.Count
		}
	}
	a.unreadable += log.Unreadable
	fmt.Fprintf(a.log, "Read %d logged queries, %d different ones, since %s. Not counted: %d lookups of names and labels.\n",
		runs, len(log.Queries), log.Oldest.Format(time.DateOnly), log.Lookups)
	if len(a.shapes) > 0 {
		fmt.Fprintf(a.log, "%d of them are not in any dashboard, rule or alert that was read (\"other queries\").\n", others)
	}
	if log.Oldest.After(start.Add(24 * time.Hour)) {
		fmt.Fprintf(a.log, "Warning: the query log is shorter than %d days. Metrics that were only queried before it starts are not known.\n", opts.lokiDays)
	}
	return nil
}

// secret reads a secret from the environment variable name, or from the file
// that the variable name_FILE points to. It returns "" if neither is set.
func secret(name string) (string, error) {
	if value := os.Getenv(name); value != "" {
		return value, nil
	}
	path := os.Getenv(name + "_FILE")
	if path == "" {
		return "", nil
	}
	data, err := os.ReadFile(path) //nolint:gosec // the user chooses the file
	if err != nil {
		return "", fmt.Errorf("%s_FILE: %w", name, err)
	}
	return strings.TrimSpace(string(data)), nil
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
