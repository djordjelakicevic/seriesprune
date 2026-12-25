// Command seriesprune finds metrics and labels that nobody uses in Grafana
// Mimir or Prometheus, and generates config that removes them.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
)

// Set at build time by the release build, with
// -ldflags "-X main.version=... -X main.commit=... -X main.date=...".
// They must stay variables: the linker cannot replace constants.
var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

// info describes the build that is running.
type info struct {
	version string
	commit  string
	date    string
}

func (i info) String() string {
	return fmt.Sprintf("%s (commit %s, built %s)", i.version, i.commit, i.date)
}

func main() {
	os.Exit(run())
}

// run returns the exit code. It is separate from main because os.Exit would
// skip the deferred call.
func run() int {
	// Ctrl+C cancels ctx, which stops running requests.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	cmd := rootCommand(info{version: version, commit: commit, date: date})
	if err := cmd.ExecuteContext(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 1
	}
	return 0
}
