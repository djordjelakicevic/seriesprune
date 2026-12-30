package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"time"

	"github.com/spf13/cobra"

	"github.com/djordjelakicevic/seriesprune/internal/deliver"
	"github.com/djordjelakicevic/seriesprune/internal/generate/otel"
	"github.com/djordjelakicevic/seriesprune/internal/generate/promop"
	"github.com/djordjelakicevic/seriesprune/internal/recommend"
	"github.com/djordjelakicevic/seriesprune/internal/source/promapi"
)

// The kinds of config that generate can write.
const (
	forCollector      = "otel-collector"
	forServiceMonitor = "servicemonitor"
	forPrometheus     = "prometheus"
)

// maxReportAge is how old a report can be before generate warns about it.
const maxReportAge = 7 * 24 * time.Hour

type generateOptions struct {
	serverOptions

	target string
	write  string
}

func generateCommand() *cobra.Command {
	var opts generateOptions
	cmd := &cobra.Command{
		Use:   "generate report.json",
		Short: "Generate config that applies the recommendations",
		Long: `generate turns a report of "recommend --format json" into config that applies it.
It prints the config, or changes a file that you have with --write.

  --for otel-collector   Processors for the OpenTelemetry Collector that scrapes the
                         metrics. They drop metrics and remove labels.
  --for servicemonitor   metricRelabelings for ServiceMonitors and PodMonitors, by
                         job. They only drop metrics, because removing labels needs
                         adding up. The server with the metrics is asked which
                         job has which metric.
  --for prometheus       The same as metric_relabel_configs, for a Prometheus with a
                         config file of its own.

With --write, the processors go into the collector config in that file, and into its
metrics pipelines that scrape. Nothing else in the file changes, and what an earlier
run removes stays removed. The config can be the whole file, the config section of an
OpenTelemetryCollector or of Helm values, or text in a ConfigMap. Committing the change
is up to you.

Use one of them, not several. If you don't want one of the recommendations, delete
its whole entry in drop_metrics or drop_labels from the report first.

Tokens are read from the environment, never from flags:
  MIMIR_TOKEN or MIMIR_TOKEN_FILE       optional bearer token
  PROMETHEUS_TOKEN or PROMETHEUS_TOKEN_FILE   the same
  THANOS_TOKEN or THANOS_TOKEN_FILE     the same`,
		Example: `  seriesprune generate report.json --for otel-collector > seriesprune.yaml
  seriesprune generate report.json --for otel-collector --write collector.yaml
  seriesprune generate report.json --for servicemonitor \
    --mimir-url https://mimir.example.com/prometheus --tenant demo > relabelings.yaml
  seriesprune generate report.json --for prometheus \
    --prometheus-url https://prometheus.example.com > relabelings.yaml`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := runGenerate(cmd.Context(), cmd.OutOrStdout(), cmd.ErrOrStderr(), args[0], opts); err != nil {
				return fmt.Errorf("generate: %w", err)
			}
			return nil
		},
	}
	flags := cmd.Flags()
	flags.StringVar(&opts.target, "for", "", forCollector+", "+forServiceMonitor+" or "+forPrometheus)
	// Add a completion registration for the --for flag.
	_ = cmd.RegisterFlagCompletionFunc("for", cobra.FixedCompletions([]string{forCollector, forServiceMonitor, forPrometheus}, cobra.ShellCompDirectiveNoFileComp))
	flags.StringVar(&opts.write, "write", "", "file with collector config to change, for --for "+forCollector)
	opts.addFlags(cmd)
	return cmd
}

// runGenerate writes the config to out, and remarks to log.
func runGenerate(ctx context.Context, out, log io.Writer, path string, opts generateOptions) error {
	if opts.target != forCollector && opts.target != forServiceMonitor && opts.target != forPrometheus {
		return fmt.Errorf("--for must be %s, %s or %s", forCollector, forServiceMonitor, forPrometheus)
	}
	if opts.target != forCollector && opts.url() == "" {
		return errors.New("--mimir-url, --prometheus-url or --thanos-url is needed, to find out which job has which metric")
	}
	if opts.target != forCollector && opts.write != "" {
		return fmt.Errorf("--write only works with --for %s", forCollector)
	}
	report, err := readReport(path)
	if err != nil {
		return err
	}
	if made, err := time.Parse(time.DateOnly, report.Time); err == nil && time.Since(made) > maxReportAge {
		fmt.Fprintf(log, "Warning: the report is from %s. Something may use these metrics by now; better make a new one.\n", report.Time)
	}
	if len(report.BlockedBy) > 0 {
		return errors.New("the report has no recommendations, because some queries could read any metric; it says which")
	}
	if n := len(report.RemoveRules); n > 0 {
		fmt.Fprintf(log, "Note: the report also names %d recording rules to remove. Do that where your rules are kept.\n", n)
	}
	if report.Server == "Thanos" {
		fmt.Fprintln(log, "Note: Thanos can have the same metric from several places. The config belongs in every Prometheus or collector that scrapes it.")
	}
	if opts.target == forCollector && opts.write != "" {
		return writeCollector(log, report, opts.write)
	}
	if opts.target == forCollector {
		return generateCollector(out, log, report)
	}
	return generateRelabelings(ctx, out, log, report, opts)
}

func readReport(path string) (recommend.Report, error) {
	file, err := os.Open(path) //nolint:gosec // reading the file that the user names is the point
	if err != nil {
		return recommend.Report{}, err
	}
	defer file.Close()
	report, err := recommend.Read(file)
	if err != nil {
		return recommend.Report{}, fmt.Errorf("%s: %w", path, err)
	}
	return report, nil
}

func generateCollector(out, log io.Writer, report recommend.Report) error {
	skipped, ok, err := otel.Write(out, report)
	if err != nil {
		return err
	}
	noteSkipped(log, skipped)
	if !ok {
		return errNothing
	}
	return nil
}

var errNothing = errors.New("the report recommends nothing that the collector could remove")

func noteSkipped(log io.Writer, skipped otel.Skipped) {
	if skipped.Metrics > 0 {
		fmt.Fprintf(log, "Note: %d unused metrics (%d series) stay. They are the counts and sums of histograms whose buckets are in use, "+
			"and the collector can't remove them on their own.\n", skipped.Metrics, skipped.Series)
	}
}

// writeCollector changes the collector config in a file.
func writeCollector(log io.Writer, report recommend.Report, path string) error {
	old, err := os.ReadFile(path) //nolint:gosec // changing the file that the user names is the point
	if err != nil {
		return err
	}
	var skipped otel.Skipped
	changed, places, err := deliver.AddProcessors(old, otel.Names(), func(existing map[string]any) (deliver.Processors, error) {
		names, settings, s, err := otel.Update(report, existing)
		if err == nil && len(names) == 0 {
			err = errNothing
		}
		skipped = s
		return deliver.Processors{Names: names, YAML: settings}, err
	})
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	noteSkipped(log, skipped)
	if bytes.Equal(old, changed) {
		fmt.Fprintf(log, "%s is up to date.\n", path)
		return nil
	}
	// The file exists, so it keeps its owner and permissions.
	if err := os.WriteFile(path, changed, 0o600); err != nil { //nolint:gosec // as above
		return err
	}
	fmt.Fprintf(log, "Changed %s:\n", path)
	for _, place := range places {
		fmt.Fprintf(log, "  %s\n", place)
	}
	fmt.Fprintln(log, "Look at the change with git diff, and check the config with: otelcol validate")
	return nil
}

// generateRelabelings writes config that drops metrics, by job.
func generateRelabelings(ctx context.Context, out, log io.Writer, report recommend.Report, opts generateOptions) error {
	drop, skipped := promop.Metrics(report)
	if len(skipped) > 0 {
		fmt.Fprintf(log, "Note: %d unused metrics stay. They are the counts and sums of histograms that are partly in use.\n", len(skipped))
	}
	if n := len(report.DropLabels); n > 0 {
		fmt.Fprintf(log, "Note: labels of %d metrics are not removed. Only the OpenTelemetry Collector can do that.\n", n)
	}
	api, err := opts.connect(ctx)
	if err != nil {
		return err
	}
	client := promapi.New(api)
	jobs, err := client.LabelValues(ctx, "job")
	if err != nil {
		return fmt.Errorf("reading %s: %w", opts.name(), err)
	}

	metrics := map[string][]string{}
	missing := slices.Clone(drop) // metrics that no job has
	for _, job := range jobs {
		names, err := client.MetricNames(ctx, promapi.LabelSelector("job", job))
		if err != nil {
			return fmt.Errorf("reading %s: %w", opts.name(), err)
		}
		for _, name := range names {
			if _, found := slices.BinarySearch(drop, name); found {
				metrics[job] = append(metrics[job], name)
				missing = slices.DeleteFunc(missing, func(m string) bool { return m == name })
			}
		}
	}
	if len(missing) > 0 {
		fmt.Fprintf(log, "Note: %d metrics are left out, because no job had them in the last hour. The first is %s.\n", len(missing), missing[0])
	}
	if len(metrics) == 0 {
		return errors.New("the report recommends no metric that relabeling could drop")
	}
	if opts.target == forPrometheus {
		return promop.WriteConfigFile(out, report.Time, metrics)
	}
	return promop.Write(out, report.Time, metrics)
}
