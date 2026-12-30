package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/djordjelakicevic/seriesprune/internal/recommend"
	"github.com/djordjelakicevic/seriesprune/internal/usage"
)

type recommendOptions struct {
	sourceOptions

	format        string
	ignoreUnnamed []string
	price         float64
	currency      string
	keep          []string
}

func recommendCommand() *cobra.Command {
	var opts recommendOptions
	cmd := &cobra.Command{
		Use:   "recommend",
		Short: "Recommend metrics and labels to drop",
		Long: `recommend writes a report of what can be removed from Mimir, Prometheus or Thanos,
why, and how many active series that saves: metrics that nothing uses, labels that no query needs,
and recording rules whose result nothing uses. It changes nothing.

With --price, the report also says how much money that saves. Give what you pay for
1,000 active series per month; the README has examples.

It needs Grafana, and Mimir, Prometheus or Thanos. Give it the query log too, otherwise it
can't know about queries that people type by hand.

To find out what a label costs, it runs count queries, at most four at a time. They
are recognized in the query log and don't count as use.

` + accessHelp,
		Example: `  seriesprune recommend --grafana-url https://grafana.example.com \
    --mimir-url https://mimir.example.com/prometheus --tenant demo \
    --loki-url https://loki.example.com --loki-selector '{namespace="mimir"}' > report.md
  seriesprune recommend --grafana-url https://grafana.example.com \
    --prometheus-url https://prometheus.example.com --query-log query.log > report.md`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			// Checked before anything is read, because that can take minutes.
			if _, err := recommend.ParseKeep(opts.keep); err != nil {
				return fmt.Errorf("recommend: --keep: %w", err)
			}
			if cmd.Flags().Changed("price") {
				if err := new(recommend.Report).SetPrice(opts.price, opts.currency); err != nil {
					return fmt.Errorf("recommend: --price: %w", err)
				}
			} else if cmd.Flags().Changed("currency") {
				return errors.New("recommend: --currency also needs --price")
			}
			if err := runRecommend(cmd.Context(), cmd.OutOrStdout(), cmd.ErrOrStderr(), opts); err != nil {
				return fmt.Errorf("recommend: %w", err)
			}
			return nil
		},
	}
	opts.addFlags(cmd)
	flags := cmd.Flags()
	flags.StringVar(&opts.format, "format", "markdown", "markdown or json")
	// Add a completion registration for the --format flag.
	_ = cmd.RegisterFlagCompletionFunc("format", cobra.FixedCompletions([]string{"markdown", "json"}, cobra.ShellCompDirectiveNoFileComp))
	flags.Float64Var(&opts.price, "price", 0, "what you pay for 1,000 active series per month, to show the savings in money")
	flags.StringVar(&opts.currency, "currency", "USD", "currency of --price")
	flags.StringArrayVar(&opts.ignoreUnnamed, "ignore-unnamed", nil,
		"title of a dashboard, rule or alert that may read any metric, once you have checked that this is no problem (repeatable)")
	flags.StringArrayVar(&opts.keep, "keep", nil,
		"metric to keep as it is even if nothing seems to use it, or a regular expression such as 'billing_.*' (repeatable)")
	return cmd
}

// runRecommend writes the report to out. Progress and warnings go to log.
func runRecommend(ctx context.Context, out, log io.Writer, opts recommendOptions) error {
	if opts.grafanaURL == "" || opts.url() == "" {
		return errors.New("--grafana-url, and --mimir-url, --prometheus-url or --thanos-url, are needed: without them, metrics that are in use look unused")
	}
	if opts.format != "markdown" && opts.format != "json" {
		return errors.New("--format must be markdown or json")
	}
	if err := opts.check(); err != nil {
		return err
	}

	keep, err := recommend.ParseKeep(opts.keep)
	if err != nil {
		return fmt.Errorf("--keep: %w", err)
	}

	a, err := readSources(ctx, log, opts.sourceOptions)
	if err != nil {
		return err
	}
	a.warnMissing(opts.sourceOptions)
	types, err := a.server.Types(ctx)
	if err != nil {
		return fmt.Errorf("reading %s: %w", opts.name(), err)
	}

	fmt.Fprintln(log, "Checking which labels can go. This can take a few minutes.")
	report, err := recommend.Build(ctx, recommend.Input{
		Server:     opts.name(),
		Metrics:    a.model.Metrics(slices.Collect(maps.Keys(a.series))),
		Series:     a.series,
		Types:      types,
		Recorded:   a.recorded,
		KeepLabels: a.keepLabels,
		AnyMetric:  a.blockers(opts.ignoreUnnamed),
		Keep:       keep,
	}, a.server)
	if err != nil {
		return err
	}
	report.Time = time.Now().Format(time.DateOnly)
	report.Checked = a.checked
	report.Warnings = slices.Concat(a.warnings, report.Warnings)
	if opts.price != 0 {
		if err := report.SetPrice(opts.price, opts.currency); err != nil {
			return fmt.Errorf("--price: %w", err)
		}
	}

	if opts.format == "json" {
		encoder := json.NewEncoder(out)
		encoder.SetIndent("", "  ")
		return encoder.Encode(report)
	}
	return report.Markdown(out)
}

// blockers returns the sources that can read any metric, except those that the
// user has checked.
func (a *analysis) blockers(checked []string) []usage.Source {
	sources := slices.SortedFunc(maps.Keys(a.anyMetric), func(x, y usage.Source) int {
		return strings.Compare(string(x.Kind)+x.Name, string(y.Kind)+y.Name)
	})
	for _, name := range checked {
		if !slices.ContainsFunc(sources, func(s usage.Source) bool { return s.Name == name }) {
			a.warn("--ignore-unnamed %q has no effect: there is no such dashboard, rule or alert that could read any metric.", name)
		}
	}
	return slices.DeleteFunc(sources, func(s usage.Source) bool { return slices.Contains(checked, s.Name) })
}
