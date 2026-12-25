package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/djordjelakicevic/seriesprune/internal/promql"
	"github.com/djordjelakicevic/seriesprune/internal/source/grafana"
	"github.com/djordjelakicevic/seriesprune/internal/source/ruler"
	"github.com/djordjelakicevic/seriesprune/internal/usage"
)

type analyzeOptions struct {
	grafanaURL string
	mimirURL   string
	tenant     string
	queries    []string
	sources    bool
}

func analyzeCommand() *cobra.Command {
	var opts analyzeOptions
	cmd := &cobra.Command{
		Use:   "analyze",
		Short: "Work out which metrics and labels are used",
		Long: `analyze reports which metrics are used, which of their labels, and by what.

It reads Grafana dashboards (--grafana-url), Mimir rules (--mimir-url) and
single queries (--query). Give at least one. It only ever sends GET requests.

Tokens are read from the environment, never from flags:
  GRAFANA_TOKEN or GRAFANA_TOKEN_FILE   service account token, role Viewer.
                                        It must be able to see every dashboard,
                                        including those in restricted folders.
  MIMIR_TOKEN or MIMIR_TOKEN_FILE       optional bearer token`,
		Example: `  seriesprune analyze --query 'sum by (job) (rate(http_requests_total{code="500"}[5m]))'
  seriesprune analyze --grafana-url https://grafana.example.com \
    --mimir-url https://mimir.example.com/prometheus --tenant demo`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := analyze(cmd.Context(), cmd.OutOrStdout(), cmd.ErrOrStderr(), opts); err != nil {
				return fmt.Errorf("analyze: %w", err)
			}
			return nil
		},
	}
	flags := cmd.Flags()
	flags.StringVar(&opts.grafanaURL, "grafana-url", "", "Grafana to read dashboards from")
	flags.StringVar(&opts.mimirURL, "mimir-url", "", "Mimir to read rules from, as in a Grafana data source (ends in /prometheus)")
	flags.StringVar(&opts.tenant, "tenant", "", "Mimir tenant (X-Scope-OrgID)")
	flags.BoolVar(&opts.sources, "sources", false, "list the dashboards and rules that use each metric")
	// StringArray, not StringSlice: a slice flag would split queries at commas.
	flags.StringArrayVarP(&opts.queries, "query", "q", nil, "PromQL query to analyze (repeatable)")
	return cmd
}

// analyze reads all requested sources and prints what they use. The table goes
// to out; progress and warnings go to log, so that out can be piped.
func analyze(ctx context.Context, out, log io.Writer, opts analyzeOptions) error {
	if opts.grafanaURL == "" && opts.mimirURL == "" && len(opts.queries) == 0 {
		return errors.New("nothing to read: use --grafana-url, --mimir-url or --query")
	}

	var model usage.Model
	unreadable := 0
	if opts.grafanaURL != "" {
		n, err := addDashboards(ctx, &model, log, opts.grafanaURL)
		if err != nil {
			return err
		}
		unreadable += n
	}
	if opts.mimirURL != "" {
		n, err := addRules(ctx, &model, log, opts.mimirURL, opts.tenant)
		if err != nil {
			return err
		}
		unreadable += n
	}
	for i, query := range opts.queries {
		selectors, err := promql.Analyze(query)
		if err != nil {
			return fmt.Errorf("query %d: %w", i+1, err)
		}
		model.Add(usage.Source{Kind: usage.Query, Name: fmt.Sprintf("--query %d", i+1)}, selectors)
	}
	if unreadable > 0 {
		fmt.Fprintf(log, "Warning: %d queries could not be understood. What they use is missing below.\n", unreadable)
	}
	return printUsage(out, model.Metrics(), opts.sources)
}

// addDashboards adds the use by Grafana dashboards. It returns the number of
// queries that could not be parsed.
func addDashboards(ctx context.Context, model *usage.Model, log io.Writer, url string) (unreadable int, err error) {
	token, err := secret("GRAFANA_TOKEN")
	if err != nil {
		return 0, err
	}
	client, err := grafana.New(url, token)
	if err != nil {
		return 0, fmt.Errorf("--grafana-url: %w", err)
	}
	dashboards, err := client.Dashboards(ctx)
	if err != nil {
		return 0, fmt.Errorf("reading Grafana: %w", err)
	}

	queries := 0
	for _, d := range dashboards {
		for _, q := range d.Queries {
			queries++
			selectors, err := promql.AnalyzeDashboard(q.Expr, d.Numbers)
			if err != nil {
				unreadable++
				fmt.Fprintf(log, "Warning: dashboard %q, %q: %v\n", d.Title, q.Panel, err)
				continue
			}
			model.Add(usage.Source{Kind: usage.Dashboard, Name: d.Title}, selectors)
		}
	}
	// Grafana leaves out dashboards the token may not see without saying so.
	fmt.Fprintf(log, "Read %d dashboards with %d queries. Dashboards hidden from this token are not included.\n",
		len(dashboards), queries)
	return unreadable, nil
}

// addRules adds the use by Mimir recording and alerting rules. It returns the
// number of rules that could not be parsed.
func addRules(ctx context.Context, model *usage.Model, log io.Writer, url, tenant string) (unreadable int, err error) {
	token, err := secret("MIMIR_TOKEN")
	if err != nil {
		return 0, err
	}
	client, err := ruler.New(url, token, tenant)
	if err != nil {
		return 0, fmt.Errorf("--mimir-url: %w", err)
	}
	rules, err := client.Rules(ctx)
	if err != nil {
		return 0, fmt.Errorf("reading Mimir: %w", err)
	}
	for _, r := range rules {
		selectors, err := promql.Analyze(r.Expr)
		if err != nil {
			unreadable++
			fmt.Fprintf(log, "Warning: rule %q in group %q: %v\n", r.Name, r.Group, err)
			continue
		}
		model.Add(usage.Source{Kind: usage.Rule, Name: r.Name}, selectors)
	}
	fmt.Fprintf(log, "Read %d rules.\n", len(rules))
	return unreadable, nil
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

func printUsage(out io.Writer, metrics []usage.Metric, sources bool) error {
	if sources {
		for _, m := range metrics {
			fmt.Fprintf(out, "%s\n  labels: %s\n", m.Name, describeLabels(m))
			for _, s := range m.Sources {
				fmt.Fprintf(out, "  %s: %s\n", s.Kind, s.Name)
			}
		}
		return nil
	}
	table := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(table, "METRIC\tUSED BY\tLABELS USED")
	for _, m := range metrics {
		fmt.Fprintf(table, "%s\t%s\t%s\n", m.Name, countSources(m.Sources), describeLabels(m))
	}
	return table.Flush()
}

// countSources returns, for example, "2 dashboards, 1 rule".
func countSources(sources []usage.Source) string {
	var parts []string
	for _, kind := range []usage.Kind{usage.Dashboard, usage.Rule, usage.Query} {
		n := 0
		for _, s := range sources {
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
	return strings.Join(parts, ", ")
}

func describeLabels(m usage.Metric) string {
	names := strings.Join(m.Labels, ", ")
	switch {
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
