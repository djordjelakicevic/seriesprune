package main

import (
	"errors"
	"fmt"

	"github.com/spf13/cobra"
)

// errNotImplemented marks commands that exist but do nothing yet.
var errNotImplemented = errors.New("not implemented yet")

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
		notImplemented("analyze", "Work out which metrics and labels are used"),
		notImplemented("recommend", "Recommend metrics and labels to drop"),
		notImplemented("generate", "Generate config that applies the recommendations"),
	)
	return root
}

// notImplemented returns a placeholder command that always fails.
func notImplemented(name, short string) *cobra.Command {
	return &cobra.Command{
		Use:   name,
		Short: short,
		Args:  cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			return fmt.Errorf("%s: %w", name, errNotImplemented)
		},
	}
}
