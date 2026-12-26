// Package querylog finds out which queries were really run. Mimir writes a
// "query stats" line to its log for every query; this package reads those
// lines from Loki. They show use that no dashboard or rule reveals, such as
// queries typed by hand or sent by scripts.
package querylog

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/djordjelakicevic/seriesprune/internal/source/httpapi"
)

const (
	pageSize    = 5000           // lines per request; Loki's default maximum
	window      = 24 * time.Hour // time range per request
	concurrency = 4
)

// Query is a query that was run, possibly many times.
type Query struct {
	Expr   string // PromQL
	Count  int
	Last   time.Time
	Failed bool // it never succeeded
}

// Log is what the query log contains.
type Log struct {
	Queries    []Query   // sorted by Expr
	Oldest     time.Time // time of the first line; zero if there are no lines
	Lookups    int       // requests for names and label values, not for data
	Unreadable int       // lines about queries in which no query was found
}

// Client reads from one Loki tenant.
type Client struct {
	api *httpapi.Client
}

// New returns a client for the Loki at baseURL. tenant is the Loki tenant, and
// may be empty if Loki has no tenants.
func New(baseURL, token, tenant string) (*Client, error) {
	api, err := httpapi.New(baseURL, httpapi.Header(token, tenant))
	if err != nil {
		return nil, err
	}
	return &Client{api: api}, nil
}

// Read reads the log from start to end. selector is the Loki selector for
// Mimir's logs, such as {namespace="mimir"}. If mimirTenant is not empty, only
// queries of that Mimir tenant count.
func (c *Client) Read(ctx context.Context, selector, mimirTenant string, start, end time.Time) (Log, error) {
	expr := logQL(selector, mimirTenant)
	all := collector{queries: map[string]*Query{}}

	group, ctx := errgroup.WithContext(ctx)
	group.SetLimit(concurrency)
	for from := start; from.Before(end); from = from.Add(window) {
		to := from.Add(window)
		if to.After(end) {
			to = end
		}
		group.Go(func() error { return c.readWindow(ctx, expr, from, to, &all) })
	}
	if err := group.Wait(); err != nil {
		return Log{}, err
	}
	return all.log(), nil
}

// logQL returns the Loki query. Loki does the work of finding the few useful
// fields, so that much less data is sent. Each resulting line is
//
//	<status> <path> <the query, or else the whole original line>
func logQL(selector, mimirTenant string) string {
	expr := selector + ` |= "query stats" | logfmt user, user_agent, path, status, param_query`
	// Queries that seriesprune ran itself, to count series, are not use.
	expr += " | user_agent!~" + strconv.Quote(httpapi.UserAgent+".*")
	if mimirTenant != "" {
		// A query over several tenants has all their names, separated by "|".
		tenant := `(.*\|)?` + regexp.QuoteMeta(mimirTenant) + `(\|.*)?`
		expr += " | user=~" + strconv.Quote(tenant)
	}
	expr += ` | line_format "{{.status}} {{.path}} {{if .param_query}}{{.param_query}}{{else}}{{__line__}}{{end}}"`
	// Without labels, all lines arrive as one stream, in order of time. Loki
	// has no "drop all labels"; keeping one that doesn't exist does the same.
	return expr + " | keep none"
}

// readWindow reads all lines from start up to, but not including, end.
func (c *Client) readWindow(ctx context.Context, expr string, start, end time.Time, all *collector) error {
	for {
		lines, err := c.page(ctx, expr, start, end)
		if err != nil {
			return fmt.Errorf("reading query logs: %w", err)
		}
		if len(lines) < pageSize {
			all.add(lines)
			return nil
		}
		// There may be more. The next page starts at the time of the last line,
		// because other lines can have exactly the same time. To count none of
		// them twice, leave them all to the next page.
		last := lines[len(lines)-1].time
		first := slices.IndexFunc(lines, func(l line) bool { return l.time.Equal(last) })
		if first == 0 {
			return fmt.Errorf("reading query logs: more than %d lines at %s", pageSize, last.Format(time.RFC3339Nano))
		}
		all.add(lines[:first])
		start = last
	}
}

type line struct {
	time time.Time
	text string
}

func (c *Client) page(ctx context.Context, expr string, start, end time.Time) ([]line, error) {
	var response struct {
		Data struct {
			Result []struct {
				Values [][2]string `json:"values"` // time in nanoseconds, text
			} `json:"result"`
		} `json:"data"`
	}
	err := c.api.GetJSON(ctx, "loki/api/v1/query_range", url.Values{
		"query":     {expr},
		"start":     {strconv.FormatInt(start.UnixNano(), 10)},
		"end":       {strconv.FormatInt(end.UnixNano(), 10)},
		"limit":     {strconv.Itoa(pageSize)},
		"direction": {"forward"},
	}, &response)
	var status httpapi.StatusError
	if errors.As(err, &status) && status.Code == http.StatusBadRequest {
		return nil, fmt.Errorf(`%w (is the selector valid? Example: {namespace="mimir"})`, err)
	}
	if err != nil {
		return nil, err
	}

	var lines []line
	for _, stream := range response.Data.Result {
		for _, value := range stream.Values {
			ns, err := strconv.ParseInt(value[0], 10, 64)
			if err != nil {
				return nil, fmt.Errorf("unexpected time in the answer from Loki")
			}
			lines = append(lines, line{time: time.Unix(0, ns), text: value[1]})
		}
	}
	slices.SortStableFunc(lines, func(a, b line) int { return a.time.Compare(b.time) })
	return lines, nil
}

// collector combines lines from requests that run in parallel.
type collector struct {
	mu         sync.Mutex // protects everything below
	queries    map[string]*Query
	oldest     time.Time
	lookups    int
	unreadable int
}

func (c *collector) add(lines []line) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, l := range lines {
		if c.oldest.IsZero() || l.time.Before(c.oldest) {
			c.oldest = l.time
		}
		status, rest, _ := strings.Cut(l.text, " ")
		path, text, _ := strings.Cut(rest, " ")
		failed := status == "failed"

		exprs, isQuery := queriesIn(path, text)
		switch {
		case !isQuery:
			c.lookups++
		case len(exprs) == 0 && !failed:
			c.unreadable++
		}
		for _, expr := range exprs {
			q := c.queries[expr]
			if q == nil {
				q = &Query{Expr: expr, Failed: true}
				c.queries[expr] = q
			}
			q.Count++
			q.Failed = q.Failed && failed
			if l.time.After(q.Last) {
				q.Last = l.time
			}
		}
	}
}

// matchersRE finds what a remote read request asked for, for example
// param_matchers_0="{__name__=\"up\"}". One request can contain several.
var matchersRE = regexp.MustCompile(`\bparam_matchers_\d+=("(?:\\.|[^"\\])*")`)

// queriesIn returns the queries in a line. isQuery is false for requests that
// don't read data, such as the list of label names an editor offers.
func queriesIn(path, text string) (exprs []string, isQuery bool) {
	switch path[strings.LastIndex(path, "/")+1:] {
	case "query", "query_range", "query_exemplars":
		if strings.Contains(text, `msg="query stats"`) {
			return nil, true // the whole line, so it has no query field
		}
		return []string{text}, true
	case "read": // remote read, used by other Prometheus servers
		for _, m := range matchersRE.FindAllStringSubmatch(text, -1) {
			if expr, err := strconv.Unquote(m[1]); err == nil {
				exprs = append(exprs, expr)
			}
		}
		return exprs, true
	case "": // no path at all: not the format we know
		return nil, true
	default:
		return nil, false
	}
}

func (c *collector) log() Log {
	log := Log{Oldest: c.oldest, Lookups: c.lookups, Unreadable: c.unreadable}
	for _, expr := range slices.Sorted(maps.Keys(c.queries)) {
		log.Queries = append(log.Queries, *c.queries[expr])
	}
	return log
}
