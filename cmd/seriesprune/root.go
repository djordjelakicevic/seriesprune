package main

import "github.com/spf13/cobra"

// rootCommand builds the whole command tree. It returns a new tree on every
// call, so tests never share state.
func rootCommand(build info) *cobra.Command {
	root := &cobra.Command{
		Use:   "seriesprune",
		Short: "Find unused metrics and labels in Mimir/Prometheus",
		Long: `seriesprune finds metrics and labels that no dashboard, rule or query uses,
and generates config that removes them.

It is read-only: it never writes to Grafana, Mimir, Prometheus or Loki.`,
		Version: build.String(),
		// main prints the error, once. Without these, cobra also prints it,
		// followed by the full usage text.
		SilenceErrors: true,
		SilenceUsage:  true,
	}

	root.AddCommand(
		analyzeCommand(),
		recommendCommand(),
		generateCommand(),
	)
	return root
}
