package promql

import (
	"errors"
	"regexp"
	"strings"

	"github.com/prometheus/prometheus/promql/parser"
)

// Dashboard queries contain Grafana variables, which are not valid PromQL:
//
//	sum by ($group) (rate(http_requests_total{job="$job"}[$__rate_interval]))
//
// Before parsing, each variable is replaced by a stand-in. What fits depends
// on the position: a duration inside [...], a name after by(...), and so on.
// Where the position alone does not decide it, a variable has several
// candidates and the first combination that parses is used.

// placeholder stands in for a variable's unknown text. Code that reads the
// parsed query checks for it, to know that a name is not a real one.
const placeholder = "GRAFANA_VAR"

// maxAttempts limits how many combinations of candidates are tried.
const maxAttempts = 512

var (
	// $name, ${name}, ${name:format}, ${name.field}, [[name]], [[name:format]].
	// $1 is not a variable: label_replace uses it for regex groups.
	variableRE = regexp.MustCompile(`^(?:\$([A-Za-z_]\w*)|\$\{(\w+)[^}]*\}|\[\[(\w+)(?::\w+)?\]\])`)
	// PromQL keywords may be written in any case, hence (?i).
	offsetRE   = regexp.MustCompile(`(?i)\boffset\s*-?\s*$`)
	groupingRE = regexp.MustCompile(`(?i)^\s*(?:by|without)\b`)
	labelOpRE  = regexp.MustCompile(`^\s*[=!]`)
	callRE     = regexp.MustCompile(`^\s*\(`)
	operatorRE = regexp.MustCompile(`(?i)(?:[-+*/%^<>=]|\bbool)\s*$`)
)

// numericBuiltins are Grafana's own variables that hold a plain number.
var numericBuiltins = map[string]bool{
	"__interval_ms": true, "__range_s": true, "__range_ms": true,
	"__from": true, "__to": true,
}

var promParser = parser.NewParser(parser.Options{
	EnableExperimentalFunctions: true,
	EnableBinopFillModifiers:    true,
})

// segment is a piece of a query: fixed text, or a variable's candidates.
type segment []string

// parse parses a query that may contain Grafana variables. isNumber decides
// whether a variable after an operator is a number or a metric.
func parse(query string, isNumber func(name string) bool) (parser.Expr, error) {
	segments := split(query, isNumber)
	attempts := 0
	var firstErr error

	// try fills in segments left to right and parses once all are chosen.
	var try func(i int, prefix string) parser.Expr
	try = func(i int, prefix string) parser.Expr {
		if i == len(segments) {
			attempts++
			expr, err := promParser.ParseExpr(prefix)
			if err == nil {
				return expr
			}
			if firstErr == nil {
				firstErr = err
			}
			return nil
		}
		for _, candidate := range segments[i] {
			if expr := try(i+1, prefix+candidate); expr != nil {
				return expr
			}
			if attempts >= maxAttempts {
				break
			}
		}
		return nil
	}
	if expr := try(0, ""); expr != nil {
		return expr, nil
	}
	return nil, withoutValues(firstErr)
}

// stringRE finds quoted query strings in the parser's error messages, such as
// unexpected string "\"prod\"".
var stringRE = regexp.MustCompile(`string "(?:\\.|[^"\\])*"`)

// withoutValues removes strings from a parse error. They can be label values,
// which must not end up in logs.
func withoutValues(err error) error {
	return errors.New(stringRE.ReplaceAllString(err.Error(), "string"))
}

// nameRE finds everything in a query that could be a metric name.
var nameRE = regexp.MustCompile(`[A-Za-z_:][A-Za-z0-9_:]*`)

// Words returns everything in a text that could be a metric name. It is for
// queries that can't be parsed: a metric that is mentioned in one may be in use.
func Words(query string) []string {
	return nameRE.FindAllString(query, -1)
}

// split cuts a query into fixed text and variables.
func split(query string, isNumber func(name string) bool) []segment {
	var (
		segments []segment
		text     strings.Builder // fixed text since the last variable
		quote    byte            // the quote character while inside a string
		open     []byte          // brackets that are currently open
	)
	for i := 0; i < len(query); {
		if m := variableRE.FindStringSubmatch(query[i:]); m != nil {
			end := i + len(m[0])
			v := variable{name: m[1] + m[2] + m[3], before: query[:i], after: query[end:], inString: quote != 0}
			v.number = isNumber(v.name)
			if len(open) > 0 {
				v.bracket = open[len(open)-1]
			}
			segments = append(segments, segment{text.String()}, v.candidates())
			text.Reset()
			i = end
			continue
		}

		ch := query[i]
		switch {
		case quote != 0:
			if ch == '\\' && quote != '`' && i+1 < len(query) {
				text.WriteByte(ch)
				i++
				ch = query[i]
			} else if ch == quote {
				quote = 0
			}
		case ch == '"' || ch == '\'' || ch == '`':
			quote = ch
		case ch == '#': // a comment, up to the end of the line
			for i < len(query) && query[i] != '\n' {
				i++
			}
			continue
		case ch == '(' || ch == '[' || ch == '{':
			open = append(open, ch)
		case (ch == ')' || ch == ']' || ch == '}') && len(open) > 0:
			open = open[:len(open)-1]
		}
		text.WriteByte(ch)
		i++
	}
	return append(segments, segment{text.String()})
}

// variable is a Grafana variable and its position in the query.
type variable struct {
	name          string
	before, after string // the query text on either side
	inString      bool
	number        bool // known, or assumed, to contain a number
	bracket       byte // innermost open bracket, 0 if none
}

// candidates returns the stand-ins to try, most likely first.
func (v variable) candidates() segment {
	partOfName := endsInName(v.before) || startsWithName(v.after)
	switch {
	case v.inString:
		return segment{placeholder}
	case numericBuiltins[v.name]:
		return segment{"1"}
	case v.bracket == '[' || offsetRE.MatchString(v.before):
		return segment{"5m", "5", "m"} // [$x], [${x}m], [5$x]
	case v.bracket == '{':
		switch {
		case partOfName || labelOpRE.MatchString(v.after):
			return segment{placeholder} // a label name
		case operatorRE.MatchString(v.before):
			return segment{`"` + placeholder + `"`} // a value, quotes included
		default:
			return segment{placeholder + `!=""`} // one or more whole matchers
		}
	case partOfName || strings.HasPrefix(v.after, "{") || strings.HasPrefix(v.after, "["):
		return segment{placeholder} // a metric name, or part of one
	case groupingRE.MatchString(v.after):
		return segment{"max"} // not sum: it could be any aggregation, see EachSeries
	case callRE.MatchString(v.after):
		// A function. These keep all labels, and promise nothing about sums.
		return segment{"abs", "max_over_time", "max"}
	case operatorRE.MatchString(v.before) && v.number:
		return segment{"1", placeholder}
	default:
		return segment{placeholder, "1", "5m"}
	}
}

func isNameByte(b byte) bool {
	return b == '_' || b == ':' || b == '$' ||
		'0' <= b && b <= '9' || 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z'
}

// endsInName reports whether text ends in the middle of a name. A closing
// brace counts, because it can end the variable before this one: ${a}${b}.
func endsInName(text string) bool {
	if text == "" {
		return false
	}
	last := text[len(text)-1]
	return isNameByte(last) || last == '}'
}

func startsWithName(text string) bool {
	return text != "" && isNameByte(text[0])
}
