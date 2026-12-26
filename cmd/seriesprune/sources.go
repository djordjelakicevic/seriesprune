package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/djordjelakicevic/seriesprune/internal/promql"
	"github.com/djordjelakicevic/seriesprune/internal/recommend"
	"github.com/djordjelakicevic/seriesprune/internal/source/cardinality"
	"github.com/djordjelakicevic/seriesprune/internal/source/grafana"
	"github.com/djordjelakicevic/seriesprune/internal/source/promapi"
	"github.com/djordjelakicevic/seriesprune/internal/source/querylog"
	"github.com/djordjelakicevic/seriesprune/internal/source/ruler"
	"github.com/djordjelakicevic/seriesprune/internal/usage"
)

// accessHelp is part of the help text of every command that reads servers.
const accessHelp = `It only ever sends GET requests. Tokens are read from the environment, never from flags:
  GRAFANA_TOKEN or GRAFANA_TOKEN_FILE   service account token, role Viewer.
                                        It must be able to see every dashboard,
                                        including those in restricted folders.
  MIMIR_TOKEN or MIMIR_TOKEN_FILE       optional bearer token
  LOKI_TOKEN or LOKI_TOKEN_FILE         optional bearer token`

// sourceOptions say what to read.
type sourceOptions struct {
	grafanaURL   string
	mimirURL     string
	tenant       string
	lokiURL      string
	lokiSelector string
	lokiTenant   string
	lokiDays     int
}

// addFlags adds the flags for the sources to a command.
func (o *sourceOptions) addFlags(cmd *cobra.Command) {
	flags := cmd.Flags()
	flags.StringVar(&o.grafanaURL, "grafana-url", "", "Grafana to read dashboards and alert rules from")
	flags.StringVar(&o.mimirURL, "mimir-url", "", "Mimir to read rules and series counts from, as in a Grafana data source (ends in /prometheus)")
	flags.StringVar(&o.tenant, "tenant", "", "Mimir tenant (X-Scope-OrgID)")
	flags.StringVar(&o.lokiURL, "loki-url", "", "Loki to read Mimir's query log from")
	flags.StringVar(&o.lokiSelector, "loki-selector", "", `Loki selector for Mimir's logs, for example '{namespace="mimir"}'`)
	flags.StringVar(&o.lokiTenant, "loki-tenant", "", "Loki tenant (X-Scope-OrgID)")
	flags.IntVar(&o.lokiDays, "loki-days", 30, "how many days of query log to read")
}

func (o *sourceOptions) check() error {
	if o.lokiURL != "" && o.lokiSelector == "" {
		return errors.New(`--loki-url also needs --loki-selector, for example '{namespace="mimir"}'`)
	}
	if o.lokiDays < 1 {
		return errors.New("--loki-days must be at least 1")
	}
	return nil
}

// analysis collects what the sources say.
type analysis struct {
	log        io.Writer
	warnings   []string // everything that was passed to warn
	checked    recommend.Checked
	model      usage.Model
	unreadable int // queries that could not be parsed

	// shapes of the queries in dashboards, rules and alerts, to recognize them
	// in the query log
	shapes map[string]bool

	mimir      *promapi.Client // nil if Mimir isn't read
	series     map[string]int  // active series per metric; nil if not read
	recorded   map[string]bool // metrics that are made by recording rules
	keepLabels map[string]bool // labels whose values a dashboard lists for all metrics together

	// unnamed are the uses of selectors such as {job="api"}, see resolveUnnamed
	unnamed []unnamedUse
	// mentions are the queries that can't be parsed
	mentions []mention
	// anyMetric are the sources with a query that can read any metric
	anyMetric map[usage.Source]bool
}

type unnamedUse struct {
	source   usage.Source
	selector promql.Selector
}

type mention struct {
	source usage.Source
	query  string
}

// readSources reads all the sources in opts.
func readSources(ctx context.Context, log io.Writer, opts sourceOptions) (*analysis, error) {
	a := &analysis{
		log: log, shapes: map[string]bool{}, recorded: map[string]bool{},
		keepLabels: map[string]bool{}, anyMetric: map[usage.Source]bool{},
	}
	if opts.grafanaURL != "" {
		if err := a.addGrafana(ctx, opts.grafanaURL); err != nil {
			return nil, err
		}
	}
	if opts.mimirURL != "" {
		if err := a.addMimir(ctx, opts.mimirURL, opts.tenant); err != nil {
			return nil, err
		}
	}
	if opts.lokiURL != "" {
		if err := a.addQueryLog(ctx, opts); err != nil {
			return nil, err
		}
	}
	for _, m := range a.mentions {
		a.model.Add(m.source, a.mentioned(m.query))
	}
	if err := a.resolveUnnamed(ctx); err != nil {
		return nil, err
	}
	if a.unreadable > 0 {
		a.warn("%d queries could not be understood. The metrics that they mention count as used.", a.unreadable)
	}
	return a, nil
}

// warn prints a warning, and keeps it for the report.
func (a *analysis) warn(format string, args ...any) {
	text := fmt.Sprintf(format, args...)
	a.warnings = append(a.warnings, text)
	fmt.Fprintf(a.log, "Warning: %s\n", text)
}

// add records that source uses the given selectors.
func (a *analysis) add(source usage.Source, selectors []promql.Selector) {
	var named []promql.Selector
	for _, s := range selectors {
		if s.Unnamed() {
			a.unnamed = append(a.unnamed, unnamedUse{source, s})
		} else {
			named = append(named, s)
		}
	}
	a.model.Add(source, named)
}

// addUnreadable records that source contains a query that can't be parsed.
func (a *analysis) addUnreadable(source usage.Source, query string) {
	a.unreadable++
	a.mentions = append(a.mentions, mention{source, query})
}

// mentioned returns the metrics that a query which can't be parsed mentions. It
// may need all of them, with all their labels.
func (a *analysis) mentioned(query string) []promql.Selector {
	var selectors []promql.Selector
	for _, word := range promql.Words(query) {
		if _, ok := a.series[word]; ok {
			selectors = append(selectors, promql.Selector{Metric: word, AllLabels: true, EachSeries: true})
		}
	}
	return selectors
}

// resolveUnnamed asks Mimir which metrics selectors without a metric name read.
// {job="api"} reads the metrics of one job, and counts as use of those. But
// {__name__=~".+"} reads everything. Counting that as use would mean that
// nothing is ever unused, so the source goes to anyMetric instead.
func (a *analysis) resolveUnnamed(ctx context.Context) error {
	found := map[string][]string{} // the same selector is often used many times
	for _, use := range a.unnamed {
		if a.mimir == nil {
			a.model.Add(use.source, []promql.Selector{use.selector})
			continue
		}
		for _, lookup := range use.selector.Lookups {
			names, known := found[lookup]
			if !known && lookup != "" {
				var err error
				if names, err = a.mimir.MetricNames(ctx, lookup); err != nil {
					return fmt.Errorf("reading Mimir: finding the metrics of a query: %w", err)
				}
				names = slices.DeleteFunc(names, func(name string) bool { _, ok := a.series[name]; return !ok })
				found[lookup] = names
			}
			if lookup == "" || len(a.series) > 0 && len(names) == len(a.series) {
				a.anyMetric[use.source] = true
				a.model.Add(use.source, []promql.Selector{use.selector})
				continue
			}
			for _, name := range names {
				s := use.selector
				a.model.Add(use.source, []promql.Selector{{Metric: name, Labels: s.Labels, AllLabels: s.AllLabels, EachSeries: s.EachSeries}})
			}
		}
	}
	return nil
}

// addShape remembers a query that a dashboard, rule or alert contains.
func (a *analysis) addShape(query string) {
	if shape, err := promql.Shape(query); err == nil {
		a.shapes[shape] = true
	}
}

// warnMissing warns about sources that aren't read.
func (a *analysis) warnMissing(opts sourceOptions) {
	for _, source := range []struct{ flag, url string }{
		{"--grafana-url", opts.grafanaURL},
		{"--loki-url", opts.lokiURL},
	} {
		if source.url == "" {
			a.warn("no %s given. Metrics that are only used there are shown as unused.", source.flag)
		}
	}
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

	queries := 0
	dashboards, err := client.Dashboards(ctx)
	if err != nil {
		return fmt.Errorf("reading Grafana: %w", err)
	}
	for _, d := range dashboards {
		for _, label := range d.Labels {
			a.keepLabels[label] = true
		}
		for _, q := range d.Queries {
			queries++
			source := usage.Source{Kind: usage.Dashboard, Name: d.Title}
			selectors, err := promql.AnalyzeDashboard(q.Expr, d.Numbers)
			if err != nil {
				a.addUnreadable(source, q.Expr)
				a.warn("dashboard %q, %q: %v", d.Title, q.Panel, err)
				continue
			}
			a.add(source, selectors)
			a.addShape(q.Expr)
		}
	}

	alerts, err := client.Alerts(ctx)
	if err != nil {
		return fmt.Errorf("reading Grafana: %w", err)
	}
	for _, alert := range alerts {
		for _, query := range alert.Queries {
			source := usage.Source{Kind: usage.Alert, Name: alert.Title}
			selectors, err := promql.Analyze(query)
			if err != nil {
				a.addUnreadable(source, query)
				a.warn("Grafana alert %q: %v", alert.Title, err)
				continue
			}
			a.add(source, selectors)
			a.addShape(query)
		}
	}
	a.checked.Dashboards, a.checked.Alerts = len(dashboards), len(alerts)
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
		if r.Records {
			a.recorded[r.Name] = true
		}
		source := usage.Source{Kind: usage.Rule, Name: r.Name}
		selectors, err := promql.Analyze(r.Expr)
		if err != nil {
			a.addUnreadable(source, r.Expr)
			a.warn("rule %q in group %q: %v", r.Name, r.Group, err)
			continue
		}
		a.add(source, selectors)
		a.addShape(r.Expr)
	}
	a.checked.Rules = len(rules)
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

	if a.mimir, err = promapi.New(url, token, tenant); err != nil {
		return fmt.Errorf("--mimir-url: %w", err)
	}
	return nil
}

// addQueryLog adds the queries that were really run, from Mimir's log in Loki.
// Call it last: it tells queries of dashboards, rules and alerts from others by
// comparing them with those already read.
func (a *analysis) addQueryLog(ctx context.Context, opts sourceOptions) error {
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
				a.model.AddOthers(usage.Logged{Count: q.Count, Last: q.Last}, a.mentioned(q.Expr))
				a.warn("a query in the query log: %v", err)
			}
			continue
		}
		logged := usage.Logged{Count: q.Count, Last: q.Last}
		if shape, err := promql.Shape(q.Expr); err == nil && a.shapes[shape] {
			// What an unnamed selector reads is known from the dashboard itself.
			a.model.AddRuns(logged, slices.DeleteFunc(selectors, promql.Selector.Unnamed))
		} else {
			a.model.AddOthers(logged, selectors)
			others += q.Count
		}
	}
	a.unreadable += log.Unreadable
	a.checked.LoggedQueries, a.checked.LogSince = runs, log.Oldest.Format(time.DateOnly)
	fmt.Fprintf(a.log, "Read %d logged queries, %d different ones, since %s. Not counted: %d lookups of names and labels.\n",
		runs, len(log.Queries), log.Oldest.Format(time.DateOnly), log.Lookups)
	if len(a.shapes) > 0 {
		fmt.Fprintf(a.log, "%d of them are not in any dashboard, rule or alert that was read (\"other queries\").\n", others)
	}
	if log.Oldest.After(start.Add(24 * time.Hour)) {
		a.warn("the query log is shorter than %d days. Metrics that were only queried before it starts are not known.", opts.lokiDays)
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
