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
}

func recommendCommand() *cobra.Command {
	var opts recommendOptions
	cmd := &cobra.Command{
		Use:   "recommend",
		Short: "Recommend metrics and labels to drop",
		Long: `recommend writes a report of what can be removed from Mimir, why, and how many
active series that saves: metrics that nothing uses, labels that no query needs,
and recording rules whose result nothing uses. It changes nothing.

It needs Grafana and Mimir. Give it Mimir's query log in Loki too, otherwise it
can't know about queries that people type by hand.

To find out what a label costs, it runs count queries in Mimir, at most four at a
time. They are recognized in Mimir's query log and don't count as use.

` + accessHelp,
		Example: `  seriesprune recommend --grafana-url https://grafana.example.com \
    --mimir-url https://mimir.example.com/prometheus --tenant demo \
    --loki-url https://loki.example.com --loki-selector '{namespace="mimir"}' > report.md`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := runRecommend(cmd.Context(), cmd.OutOrStdout(), cmd.ErrOrStderr(), opts); err != nil {
				return fmt.Errorf("recommend: %w", err)
			}
			return nil
		},
	}
	opts.addFlags(cmd)
	flags := cmd.Flags()
	flags.StringVar(&opts.format, "format", "markdown", "markdown or json")
	flags.StringArrayVar(&opts.ignoreUnnamed, "ignore-unnamed", nil,
		"title of a dashboard, rule or alert that may read any metric, once you have checked that this is no problem (repeatable)")
	return cmd
}

// runRecommend writes the report to out. Progress and warnings go to log.
func runRecommend(ctx context.Context, out, log io.Writer, opts recommendOptions) error {
	if opts.grafanaURL == "" || opts.mimirURL == "" {
		return errors.New("--grafana-url and --mimir-url are needed: without them, metrics that are in use look unused")
	}
	if opts.format != "markdown" && opts.format != "json" {
		return errors.New("--format must be markdown or json")
	}
	if err := opts.check(); err != nil {
		return err
	}

	a, err := readSources(ctx, log, opts.sourceOptions)
	if err != nil {
		return err
	}
	a.warnMissing(opts.sourceOptions)
	types, err := a.mimir.Types(ctx)
	if err != nil {
		return fmt.Errorf("reading Mimir: %w", err)
	}

	fmt.Fprintln(log, "Checking which labels can go. This can take a few minutes.")
	report, err := recommend.Build(ctx, recommend.Input{
		Metrics:    a.model.Metrics(slices.Collect(maps.Keys(a.series))),
		Series:     a.series,
		Types:      types,
		Recorded:   a.recorded,
		KeepLabels: a.keepLabels,
		AnyMetric:  a.blockers(opts.ignoreUnnamed),
	}, a.mimir)
	if err != nil {
		return err
	}
	report.Time = time.Now().Format(time.DateOnly)
	report.Checked = a.checked
	report.Warnings = slices.Concat(a.warnings, report.Warnings)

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
