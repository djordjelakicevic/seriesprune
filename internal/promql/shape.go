package promql

import (
	"time"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql/parser"
)

// Shape returns a query without the parts that change each time a dashboard
// runs it: label values, time ranges and numbers. A dashboard's query and the
// same query in Mimir's log, where Grafana has filled in the variables, have
// the same shape:
//
//	rate(http_requests_total{job="$job"}[$__rate_interval])
//	rate(http_requests_total{job="api"}[1m0s])
//
// Variables that hold a metric or label name change the shape. Such queries
// are not recognized.
func Shape(query string) (string, error) {
	expr, err := parse(query, func(string) bool { return true })
	if err != nil {
		return "", err
	}
	// The visitor never returns an error, so Inspect has none to report.
	parser.Inspect(expr, func(node parser.Node, _ []parser.Node) error {
		switch n := node.(type) {
		case *parser.VectorSelector:
			n.LabelMatchers = withoutLabelValues(n.LabelMatchers)
			n.OriginalOffset, n.OriginalOffsetExpr = 0, nil
			n.Timestamp, n.StartOrEnd = nil, 0
		case *parser.MatrixSelector:
			n.Range, n.RangeExpr = time.Minute, nil
		case *parser.SubqueryExpr:
			n.Range, n.RangeExpr = time.Minute, nil
			n.Step, n.StepExpr = 0, nil
			n.OriginalOffset, n.OriginalOffsetExpr = 0, nil
			n.Timestamp, n.StartOrEnd = nil, 0
		case *parser.NumberLiteral:
			n.Val, n.Duration = 0, false
		}
		return nil
	})
	return expr.String(), nil
}

// withoutLabelValues returns copies of the matchers with empty values. The
// metric name keeps its value: it is what the query is about.
func withoutLabelValues(matchers []*labels.Matcher) []*labels.Matcher {
	out := make([]*labels.Matcher, len(matchers))
	for i, m := range matchers {
		if m.Name == metricName {
			out[i] = m
			continue
		}
		out[i] = &labels.Matcher{Type: m.Type, Name: m.Name}
	}
	return out
}
