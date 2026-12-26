package grafana

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Query is something in a dashboard that reads metrics.
type Query struct {
	Panel string // title of the panel, or a description of where it is
	Expr  string // PromQL
}

// content is what extract finds in a dashboard.
type content struct {
	queries       []Query
	libraryPanels []string        // UIDs
	numbers       map[string]bool // variables that contain numbers
	labels        []string        // labels that a variable lists for all metrics together
}

// extract collects the queries in a dashboard's JSON.
//
// It does not follow the exact structure of a dashboard. That structure differs
// between Grafana versions (rows, nested panels, the newer "elements" format),
// and a query in an unexpected place would be missed. Instead it searches the
// whole document for things that look like queries.
func extract(dashboard any) content {
	c := content{numbers: map[string]bool{}}
	c.visit(dashboard, scope{panel: "dashboard"})
	return c
}

// scope is what is known about the surroundings of a JSON value.
type scope struct {
	panel      string
	datasource string // type of the data source, empty if unknown
}

func (c *content) visit(value any, in scope) {
	switch value := value.(type) {
	case []any:
		for _, item := range value {
			c.visit(item, in)
		}
	case map[string]any:
		c.visitObject(value, in)
	case string:
		c.addVariableQuery(value, in)
	}
}

func (c *content) visitObject(object map[string]any, in scope) {
	if title, ok := object["title"].(string); ok && title != "" {
		in.panel = title
	}
	if datasource := datasourceType(object); datasource != "" {
		in.datasource = datasource
	}
	if panel, ok := object["libraryPanel"].(map[string]any); ok {
		if uid, ok := panel["uid"].(string); ok && uid != "" {
			c.libraryPanels = append(c.libraryPanels, uid)
		}
	}
	if name, ok := object["name"].(string); ok && isNumber(object["current"]) {
		c.numbers[name] = true
	}
	if expr, ok := object["expr"].(string); ok && strings.TrimSpace(expr) != "" && mayBePrometheus(in.datasource) {
		c.queries = append(c.queries, Query{Panel: in.panel, Expr: expr})
	}
	// Go visits map keys in random order; sort them for stable results.
	for _, key := range slices.Sorted(maps.Keys(object)) {
		c.visit(object[key], in)
	}
}

// datasourceType returns the type of the data source an object refers to:
// {"datasource": {"type": "loki"}} or, in the newer format,
// {"kind": "DataQuery", "group": "loki"}.
func datasourceType(object map[string]any) string {
	if datasource, ok := object["datasource"].(map[string]any); ok {
		if name, ok := datasource["type"].(string); ok {
			return name
		}
	}
	if object["kind"] == "DataQuery" {
		if group, ok := object["group"].(string); ok {
			return group
		}
	}
	return ""
}

// mayBePrometheus reports whether a data source could be Prometheus or Mimir.
// Loki queries also use the field "expr" and must be left out. Unknown types
// count as Prometheus, so that nothing is missed.
func mayBePrometheus(datasource string) bool {
	switch datasource {
	case "", "datasource", "mixed": // unknown, or decided per query
		return true
	default:
		return strings.Contains(datasource, "prometheus") // also covers the AWS and Azure variants
	}
}

// Queries of dashboard variables are not PromQL but function calls such as
// label_values(up{job="api"}, instance).
var (
	labelValuesRE = regexp.MustCompile(`(?s)^\s*label_values\(\s*(?:(.*),)?\s*([^,{}()\s]+)\s*\)\s*$`)
	queryResultRE = regexp.MustCompile(`(?s)^\s*query_result\((.*)\)\s*$`)
)

func (c *content) addVariableQuery(text string, in scope) {
	query := Query{Panel: "variable"}
	if m := labelValuesRE.FindStringSubmatch(text); m != nil {
		if strings.TrimSpace(m[1]) == "" {
			// label_values(job) does not ask for any particular metric.
			if mayBePrometheus(in.datasource) && !slices.Contains(c.labels, m[2]) {
				c.labels = append(c.labels, m[2])
			}
			return
		}
		// The same question in PromQL: which values does this label have?
		query.Expr = fmt.Sprintf("group by (%s) (%s)", m[2], strings.TrimSpace(m[1]))
	} else if m := queryResultRE.FindStringSubmatch(text); m != nil {
		query.Expr = strings.TrimSpace(m[1])
	} else {
		return
	}
	// Grafana stores the same text twice, as "query" and as "definition".
	if mayBePrometheus(in.datasource) && !slices.Contains(c.queries, query) {
		c.queries = append(c.queries, query)
	}
}

// isNumber reports whether a variable's current value is a number, or a list
// of numbers.
func isNumber(current any) bool {
	object, ok := current.(map[string]any)
	if !ok {
		return false
	}
	values, ok := object["value"].([]any)
	if !ok {
		values = []any{object["value"]}
	}
	for _, value := range values {
		switch value := value.(type) {
		case float64:
		case string:
			if _, err := strconv.ParseFloat(value, 64); err != nil {
				return false
			}
		default:
			return false
		}
	}
	return len(values) > 0
}
