// Command seriesprune finds metrics and labels that nobody uses in Grafana
// Mimir or Prometheus, and generates config that removes them.
package main

import (
	"fmt"
	"os"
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
	cmd := rootCommand(info{version: version, commit: commit, date: date})
	if err := cmd.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		os.Exit(1)
	}
}
