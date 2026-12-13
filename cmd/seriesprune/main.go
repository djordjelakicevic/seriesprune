// Command seriesprune is for finding metrics and labels that nobody uses
// from reading Mimir, Prometheus and Grafana
package main

import (
	"fmt"
)

var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

type info struct {
	version string
	commit  string
	date    string
}

func (i info) String() string {
	return fmt.Sprintf("Version: %s (commit %s, built %s)", i.version, i.commit, i.date)
}

func main() {
	i := info{version, commit, date}
	fmt.Println(i)
}
