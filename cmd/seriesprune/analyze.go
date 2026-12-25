package main

import (
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/djordjelakicevic/seriesprune/internal/promql"
)

func analyzeCommand() *cobra.Command {
	var queries []string
	cmd := &cobra.Command{
		Use:   "analyze",
		Short: "Work out which metrics and labels are used",
		Long: `analyze reports which metrics are used, and which of their labels.

For now it only analyzes PromQL queries given with --query. They may contain
Grafana variables. Reading Grafana and Mimir is not implemented yet.`,
		Example: `  seriesprune analyze --query 'sum by (job) (rate(http_requests_total{code="500"}[5m]))'`,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if len(queries) == 0 {
				return fmt.Errorf("analyze: reading Grafana and Mimir: %w; use --query", errNotImplemented)
			}
			return analyzeQueries(cmd.OutOrStdout(), queries)
		},
	}
	// StringArray, not StringSlice: a slice flag would split queries at commas.
	cmd.Flags().StringArrayVarP(&queries, "query", "q", nil, "PromQL query to analyze (repeatable)")
	return cmd
}

// analyzeQueries prints a table of the metrics and labels the queries use.
func analyzeQueries(out io.Writer, queries []string) error {
	table := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(table, "METRIC\tLABELS USED")
	for i, query := range queries {
		selectors, err := promql.Analyze(query)
		if err != nil {
			return fmt.Errorf("analyze: query %d: %w", i+1, err)
		}
		for _, s := range selectors {
			fmt.Fprintf(table, "%s\t%s\n", s.Metric+s.Pattern, describeLabels(s))
		}
	}
	return table.Flush()
}

func describeLabels(s promql.Selector) string {
	names := strings.Join(s.Labels, ", ")
	switch {
	case s.AllLabels && names != "":
		return "all (names " + names + ")"
	case s.AllLabels:
		return "all"
	case names == "":
		return "none"
	default:
		return names
	}
}
