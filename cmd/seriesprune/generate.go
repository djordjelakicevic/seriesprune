package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"

	"github.com/spf13/cobra"

	"github.com/djordjelakicevic/seriesprune/internal/generate/otel"
	"github.com/djordjelakicevic/seriesprune/internal/generate/promop"
	"github.com/djordjelakicevic/seriesprune/internal/recommend"
	"github.com/djordjelakicevic/seriesprune/internal/source/promapi"
)

// The kinds of config that generate can write.
const (
	forCollector      = "otel-collector"
	forServiceMonitor = "servicemonitor"
)

type generateOptions struct {
	target   string
	mimirURL string
	tenant   string
}

func generateCommand() *cobra.Command {
	var opts generateOptions
	cmd := &cobra.Command{
		Use:   "generate report.json",
		Short: "Generate config that applies the recommendations",
		Long: `generate turns a report of "recommend --format json" into config that applies it.
It only prints the config. Adding it to your setup is up to you.

  --for otel-collector   Processors for the OpenTelemetry Collector that scrapes the
                         metrics. They drop metrics and remove labels.
  --for servicemonitor   metricRelabelings for ServiceMonitors and PodMonitors, by
                         job. They only drop metrics, because removing labels needs
                         adding up. Mimir is asked which job has which metric.

Use one of the two, not both. If you don't want one of the recommendations, delete
its whole entry in drop_metrics or drop_labels from the report first.

Tokens are read from the environment, never from flags:
  MIMIR_TOKEN or MIMIR_TOKEN_FILE       optional bearer token`,
		Example: `  seriesprune generate report.json --for otel-collector > seriesprune.yaml
  seriesprune generate report.json --for servicemonitor \
    --mimir-url https://mimir.example.com/prometheus --tenant demo > relabelings.yaml`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := runGenerate(cmd.Context(), cmd.OutOrStdout(), cmd.ErrOrStderr(), args[0], opts); err != nil {
				return fmt.Errorf("generate: %w", err)
			}
			return nil
		},
	}
	flags := cmd.Flags()
	flags.StringVar(&opts.target, "for", "", forCollector+" or "+forServiceMonitor)
	flags.StringVar(&opts.mimirURL, "mimir-url", "", "Mimir to ask for jobs, for --for "+forServiceMonitor)
	flags.StringVar(&opts.tenant, "tenant", "", "Mimir tenant (X-Scope-OrgID)")
	return cmd
}

// runGenerate writes the config to out, and remarks to log.
func runGenerate(ctx context.Context, out, log io.Writer, path string, opts generateOptions) error {
	if opts.target != forCollector && opts.target != forServiceMonitor {
		return fmt.Errorf("--for must be %s or %s", forCollector, forServiceMonitor)
	}
	if opts.target == forServiceMonitor && opts.mimirURL == "" {
		return errors.New("--mimir-url is needed, to find out which job has which metric")
	}
	report, err := readReport(path)
	if err != nil {
		return err
	}
	if len(report.BlockedBy) > 0 {
		return errors.New("the report has no recommendations, because some queries could read any metric; it says which")
	}
	if n := len(report.RemoveRules); n > 0 {
		fmt.Fprintf(log, "Note: the report also names %d recording rules to remove. Do that where your rules are kept.\n", n)
	}
	if opts.target == forCollector {
		return generateCollector(out, log, report)
	}
	return generateServiceMonitor(ctx, out, log, report, opts)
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
	if skipped.Metrics > 0 {
		fmt.Fprintf(log, "Note: %d unused metrics (%d series) stay. They are the counts and sums of histograms whose buckets are in use, "+
			"and the collector can't remove them on their own.\n", skipped.Metrics, skipped.Series)
	}
	if !ok {
		return errors.New("the report recommends nothing that the collector could remove")
	}
	return nil
}

func generateServiceMonitor(ctx context.Context, out, log io.Writer, report recommend.Report, opts generateOptions) error {
	drop, skipped := promop.Metrics(report)
	if len(skipped) > 0 {
		fmt.Fprintf(log, "Note: %d unused metrics stay. They are the counts and sums of histograms that are partly in use.\n", len(skipped))
	}
	if n := len(report.DropLabels); n > 0 {
		fmt.Fprintf(log, "Note: labels of %d metrics are not removed. Only the OpenTelemetry Collector can do that.\n", n)
	}
	token, err := secret("MIMIR_TOKEN")
	if err != nil {
		return err
	}
	client, err := promapi.New(opts.mimirURL, token, opts.tenant)
	if err != nil {
		return fmt.Errorf("--mimir-url: %w", err)
	}
	jobs, err := client.LabelValues(ctx, "job")
	if err != nil {
		return fmt.Errorf("reading Mimir: %w", err)
	}

	metrics := map[string][]string{}
	missing := slices.Clone(drop) // metrics that no job has
	for _, job := range jobs {
		names, err := client.MetricNames(ctx, promapi.LabelSelector("job", job))
		if err != nil {
			return fmt.Errorf("reading Mimir: %w", err)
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
		return errors.New("the report recommends no metric that a ServiceMonitor could drop")
	}
	return promop.Write(out, report.Time, metrics)
}
