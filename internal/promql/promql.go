// Package promql works out what a PromQL query depends on: which metrics it
// reads, and which labels of each metric it needs.
//
// The answers decide what is safe to drop, so whenever a query is ambiguous
// this package reports more use, never less.
package promql

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql/parser"
)

// metricName is the label Prometheus stores the metric name in.
const metricName = "__name__"

// Selector is one metric a query reads, with the labels the query needs.
type Selector struct {
	// Metric is the exact metric name. It is empty when the query selects
	// metrics by pattern; Pattern then describes which ones.
	Metric  string
	Pattern string

	// Labels are the labels the query names: in matchers, by/without, joins
	// and label functions. Sorted, without duplicates.
	Labels []string

	// AllLabels reports that the query needs every label, not only Labels.
	// A plain `up` is an example: its result shows all labels of the metric.
	AllLabels bool

	// EachSeries reports that the query looks at single series, as in max(up)
	// or sum(up > 0). Its result changes when series are added together, even
	// if it names none of the labels that tell them apart. It is false for
	// sum(rate(x[5m])): the sum of sums is the same.
	EachSeries bool

	// Lookups are only set if Unnamed. They are selectors such as {job="api"}
	// that Mimir can turn into metric names. An empty one stands for a part of
	// the query that can read any metric. They contain label values, which must
	// not be printed.
	Lookups []string

	// names holds the matchers on the metric name behind Pattern.
	names []*labels.Matcher
}

// Matches reports whether the selector reads the given metric.
func (s Selector) Matches(metric string) bool {
	if s.Metric != "" {
		return s.Metric == metric
	}
	for _, m := range s.names {
		if !m.Matches(metric) {
			return false
		}
	}
	return true
}

// anyName is a metric name that nobody uses. Only patterns that accept
// practically everything match it.
const anyName = "zqxjkv"

// Unnamed reports whether the selector doesn't say which metrics it reads, as
// in {job="api"} or {__name__=~".+"}.
func (s Selector) Unnamed() bool {
	return s.Metric == "" && s.Matches(anyName)
}

// Analyze returns the metrics a query reads, sorted by name, one entry per
// metric. The query may contain Grafana variables such as $__rate_interval or
// ${job}; see variables.go for how they are handled.
//
// A bare variable after an operator, as in `a / $x`, is taken to be a number.
// Use AnalyzeDashboard when the dashboard's variables are known.
func Analyze(query string) ([]Selector, error) {
	return analyze(query, func(string) bool { return true })
}

// AnalyzeDashboard is like Analyze, for a query from a dashboard. numbers holds
// the names of the dashboard's variables that contain numbers. In `a / $x`, any
// other variable could hold a metric, so it counts as using every metric.
func AnalyzeDashboard(query string, numbers map[string]bool) ([]Selector, error) {
	return analyze(query, func(name string) bool { return numbers[name] })
}

func analyze(query string, isNumber func(name string) bool) ([]Selector, error) {
	expr, err := parse(query, isNumber)
	if err != nil {
		return nil, err
	}
	var c collector
	// A query's result is shown to someone, with whatever labels it has left.
	if err := c.walk(expr, need{all: true, each: true}); err != nil {
		return nil, err
	}
	return c.result(), nil
}

// need is the set of labels the surrounding query needs from an expression.
type need struct {
	all   bool // every label, in addition to names
	each  bool // every single series: adding some of them up changes the result
	names []string
}

// with returns a copy of n that also needs the given labels.
func (n need) with(names ...string) need {
	return need{all: n.all, each: n.each, names: append(slices.Clone(n.names), names...)}
}

// except returns a copy of n that no longer names the given labels.
func (n need) except(names []string) need {
	return need{all: n.all, each: n.each, names: slices.DeleteFunc(slices.Clone(n.names), func(l string) bool {
		return slices.Contains(names, l)
	})}
}

// collector gathers selectors while walking a query.
type collector struct {
	selectors []Selector
}

// walk visits an expression from the outside in. n is what the surrounding
// query needs from e; each case works out what e in turn needs from its parts.
func (c *collector) walk(e parser.Expr, n need) error {
	switch e := e.(type) {
	case *parser.VectorSelector:
		c.add(e, n)
		return nil
	case *parser.MatrixSelector: // metric[5m]
		return c.walk(e.VectorSelector, n)
	case *parser.SubqueryExpr: // expr[1h:5m]
		return c.walk(e.Expr, n)
	case *parser.ParenExpr:
		return c.walk(e.Expr, n)
	case *parser.UnaryExpr:
		return c.walk(e.Expr, n)
	case *parser.StepInvariantExpr:
		return c.walk(e.Expr, n)
	case *parser.AggregateExpr:
		return c.walkAggregate(e, n)
	case *parser.BinaryExpr:
		return c.walkBinary(e, n)
	case *parser.Call:
		return c.walkCall(e, n)
	case *parser.NumberLiteral, *parser.StringLiteral:
		return nil
	default:
		// A kind of expression added by a newer parser. Failing is safer than
		// silently missing the metrics inside it.
		return fmt.Errorf("unsupported PromQL expression %T", e)
	}
}

func (c *collector) walkAggregate(e *parser.AggregateExpr, n need) error {
	var inner need
	switch e.Op {
	case parser.TOPK, parser.BOTTOMK, parser.LIMITK, parser.LIMIT_RATIO:
		// These pick whole series, so the result keeps the original labels.
		inner = n.with(e.Grouping...)
	default:
		// Only the labels in by(...) survive.
		inner = need{names: e.Grouping}
	}
	if e.Without {
		// Groups are formed by every label except the listed ones.
		inner = need{all: true, names: n.names}.with(e.Grouping...)
	}
	// Only a sum stays the same when some of its series are already added up.
	// A maximum, an average or a count does not. (group is always 1.)
	inner.each = e.Op != parser.SUM && e.Op != parser.GROUP
	if e.Param != nil { // the 5 in topk(5, ...)
		if err := c.walk(e.Param, need{}); err != nil {
			return err
		}
	}
	return c.walk(e.Expr, inner)
}

func (c *collector) walkBinary(e *parser.BinaryExpr, n need) error {
	left, right := n, n
	if m := e.VectorMatching; m != nil { // both sides are vectors, so this is a join
		left, right = joinNeeds(e.Op, m, n)
		// a * on (pod) b multiplies all series of a for one pod by the same
		// number, so they may as well be added up first. With group_right it is
		// b that can have several series per pod.
		oneToMany := m.Card == parser.CardOneToMany
		left.each = n.each || oneToMany || e.Op != parser.MUL && e.Op != parser.DIV
		right.each = n.each || !oneToMany || e.Op != parser.MUL
	} else if e.Op != parser.MUL && e.Op != parser.DIV {
		// With a number, only x * 2 and x / 2 give the same total whether they
		// are applied before or after adding up. x > 2 and x + 2 don't.
		left.each, right.each = true, true
	} else if e.Op == parser.DIV {
		right.each = true // 2 / x
	}
	if err := c.walk(e.LHS, left); err != nil {
		return err
	}
	return c.walk(e.RHS, right)
}

// joinNeeds returns what a join needs from its left and right side.
func joinNeeds(op parser.ItemType, m *parser.VectorMatching, n need) (left, right need) {
	if !m.On {
		// Without on(...), series are matched on every label (or every label
		// except those in ignoring).
		all := need{all: true, names: n.names}.with(m.MatchingLabels...).with(m.Include...)
		return all, all
	}

	key := need{names: m.MatchingLabels}
	// The "many" side keeps all its labels, except the ones group_left or
	// group_right copies from the "one" side.
	many := n.except(m.Include).with(m.MatchingLabels...)
	one := key.with(m.Include...)

	switch {
	case op == parser.LOR:
		return n.with(m.MatchingLabels...), n.with(m.MatchingLabels...)
	case op.IsSetOperator(): // and, unless: the result is a subset of the left side
		return n.with(m.MatchingLabels...), key
	case m.Card == parser.CardManyToOne:
		return many, one
	case m.Card == parser.CardOneToMany:
		return one, many
	default: // one-to-one: the result has only the on(...) labels
		return key, key
	}
}

// additive are the functions f for which f(a) + f(b) = f(a + b), so it doesn't
// matter whether series are added up before or after. Those that only change
// labels or the order count too.
var additive = map[string]bool{
	"rate": true, "increase": true, "irate": true, "sum_over_time": true,
	"label_replace": true, "label_join": true,
	"sort": true, "sort_desc": true, "sort_by_label": true, "sort_by_label_desc": true,
}

func (c *collector) walkCall(e *parser.Call, n need) error {
	inner := n
	inner.each = n.each || !additive[e.Func.Name]
	switch e.Func.Name {
	case "absent", "absent_over_time":
		inner = need{} // only asks whether there is anything at all
	case "scalar":
		inner = need{each: true} // the result does not carry the labels of the input
	case "histogram_quantile", "histogram_quantiles", "histogram_fraction":
		inner = inner.with("le")
	case "label_replace": // (vector, dst, replacement, src, regex)
		inner = inner.withStrings(e.Args[3:4])
	case "label_join": // (vector, dst, separator, src...)
		inner = inner.withStrings(e.Args[3:])
	case "sort_by_label", "sort_by_label_desc": // (vector, label...)
		inner = inner.withStrings(e.Args[1:])
	case "info": // joins on identifying labels chosen by the engine
		inner = need{all: true, each: true, names: n.names}
	}
	args := e.Args
	if e.Func.Name == "info" && (len(args) < 2 || !namesMetric(args[1])) {
		// Without a metric name, info reads target_info.
		c.selectors = append(c.selectors, Selector{Metric: "target_info", AllLabels: true, EachSeries: true})
		args = args[:1]
	}
	for _, arg := range args {
		if err := c.walk(arg, inner); err != nil {
			return err
		}
	}
	return nil
}

// namesMetric reports whether e is a selector with a condition on the metric name.
func namesMetric(e parser.Expr) bool {
	v, ok := e.(*parser.VectorSelector)
	return ok && slices.ContainsFunc(v.LabelMatchers, func(m *labels.Matcher) bool { return m.Name == metricName })
}

// withStrings is like with, for labels passed as string arguments.
func (n need) withStrings(args parser.Expressions) need {
	for _, arg := range args {
		if s, ok := arg.(*parser.StringLiteral); ok {
			n = n.with(s.Val)
		} else {
			n.all = true
		}
	}
	return n
}

// add records a metric selector, for example up{job="api"}.
func (c *collector) add(v *parser.VectorSelector, n need) {
	s := Selector{AllLabels: n.all, EachSeries: n.each}
	addLabel := func(name string) {
		switch {
		case name == metricName:
			// The metric name itself, not a label anyone can drop.
		case strings.Contains(name, placeholder):
			s.AllLabels = true // a Grafana variable: it could be any label
		default:
			s.Labels = append(s.Labels, name)
		}
	}
	for _, name := range n.names {
		addLabel(name)
	}
	for _, m := range v.LabelMatchers {
		addLabel(m.Name)
	}

	metrics := exactNames(v.LabelMatchers)
	for _, metric := range metrics {
		s.Metric = metric
		c.selectors = append(c.selectors, s)
	}
	if len(metrics) == 0 {
		s.names = namePatterns(v.LabelMatchers)
		s.Pattern = describe(s.names)
		if s.Unnamed() {
			s.Lookups = []string{lookup(v.LabelMatchers)}
		}
		c.selectors = append(c.selectors, s)
	}
}

// exactNames returns the metric names a selector lists explicitly, as in
// up or {__name__=~"a|b"}. It returns nil if the names are not fully known.
func exactNames(matchers []*labels.Matcher) []string {
	var names []string
	for _, m := range matchers {
		if m.Name != metricName {
			continue
		}
		if names != nil || strings.Contains(m.Value, placeholder) {
			return nil
		}
		switch m.Type {
		case labels.MatchEqual:
			names = []string{m.Value}
		case labels.MatchRegexp:
			names = m.SetMatches()
		}
		if len(names) == 0 || slices.Contains(names, "") {
			return nil
		}
	}
	return names
}

// namePatterns returns the matchers on the metric name, with Grafana variables
// widened to match anything.
func namePatterns(matchers []*labels.Matcher) []*labels.Matcher {
	var out []*labels.Matcher
	for _, m := range matchers {
		if m.Name != metricName {
			continue
		}
		if strings.Contains(m.Value, placeholder) {
			value := m.Value
			switch m.Type {
			case labels.MatchEqual:
				value = regexp.QuoteMeta(value) // leaves the placeholder intact
			case labels.MatchRegexp:
			default:
				continue // "not $var" excludes something unknown: assume nothing
			}
			value = strings.ReplaceAll(value, placeholder, ".*")
			widened, err := labels.NewMatcher(labels.MatchRegexp, metricName, value)
			if err != nil {
				continue // not a valid pattern once widened: match everything
			}
			m = widened
		}
		out = append(out, m)
	}
	return out
}

// lookup returns a selector that finds at least the metrics that the matchers
// fit, or "" if they fit any metric. Conditions with Grafana variables are left
// out, because their value isn't known.
func lookup(matchers []*labels.Matcher) string {
	var parts []string
	limited := false
	for _, m := range matchers {
		if strings.Contains(m.Name, placeholder) || strings.Contains(m.Value, placeholder) {
			continue
		}
		parts = append(parts, m.String())
		// {job!="a"} also fits everything without a job.
		limited = limited || m.Name != metricName && !m.Matches("")
	}
	if !limited {
		return ""
	}
	return "{" + strings.Join(parts, ",") + "}"
}

func describe(names []*labels.Matcher) string {
	if len(names) == 0 {
		return `{__name__=~".*"}`
	}
	parts := make([]string, len(names))
	for i, m := range names {
		parts[i] = m.String()
	}
	return "{" + strings.Join(parts, ",") + "}"
}

// result merges selectors of the same metric and sorts everything, so equal
// queries always give equal output.
func (c *collector) result() []Selector {
	merged := map[string]Selector{}
	for _, s := range c.selectors {
		key := s.Metric + s.Pattern
		if prev, ok := merged[key]; ok {
			s.AllLabels = s.AllLabels || prev.AllLabels
			s.EachSeries = s.EachSeries || prev.EachSeries
			s.Lookups = slices.Concat(prev.Lookups, s.Lookups)
			s.Labels = slices.Concat(prev.Labels, s.Labels)
		}
		merged[key] = s
	}
	out := make([]Selector, 0, len(merged))
	for _, s := range merged {
		s.Labels = slices.Clone(s.Labels)
		slices.Sort(s.Labels)
		s.Labels = slices.Compact(s.Labels)
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b Selector) int {
		return strings.Compare(a.Metric+a.Pattern, b.Metric+b.Pattern)
	})
	return out
}
