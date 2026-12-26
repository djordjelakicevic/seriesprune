// Package cardinality reads how many series each metric has from Mimir.
package cardinality

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/djordjelakicevic/seriesprune/internal/source/httpapi"
)

const (
	// maxMetrics is the most metrics Mimir returns per request by default. If
	// there are more it leaves the rest out, so we never ask for more.
	maxMetrics = 500
	// maxSelector limits the length of a selector, and so of the URL. Proxies
	// often refuse URLs of more than 8 KB.
	maxSelector = 4000
	concurrency = 4
)

// Client reads from one Mimir tenant.
type Client struct {
	api *httpapi.Client
}

// New returns a client for Mimir's Prometheus API, for example
// http://mimir:8080/prometheus. tenant may be empty if Mimir has no tenants.
func New(baseURL, token, tenant string) (*Client, error) {
	api, err := httpapi.New(baseURL, httpapi.Header(token, tenant))
	if err != nil {
		return nil, err
	}
	return &Client{api: api}, nil
}

// SeriesCounts returns the number of active series of every metric. Active
// means that Mimir received a sample recently, by default in the last 20
// minutes. Metrics without active series are left out.
func (c *Client) SeriesCounts(ctx context.Context) (map[string]int, error) {
	names, err := c.metricNames(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing metrics: %w", err)
	}

	counts := map[string]int{}
	var mu sync.Mutex // protects counts
	group, ctx := errgroup.WithContext(ctx)
	group.SetLimit(concurrency)
	for _, selector := range selectors(names) {
		group.Go(func() error {
			part, err := c.count(ctx, selector)
			if err != nil {
				return fmt.Errorf("counting series: %w", err)
			}
			mu.Lock()
			defer mu.Unlock()
			for name, n := range part {
				counts[name] = n
			}
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return nil, err
	}
	return counts, nil
}

// metricNames returns the names of all metrics of the last hour. The
// cardinality API can't list them all: it stops at maxMetrics.
func (c *Client) metricNames(ctx context.Context) ([]string, error) {
	now := time.Now()
	var response struct {
		Data []string `json:"data"`
	}
	err := c.api.GetJSON(ctx, "api/v1/label/__name__/values", url.Values{
		"start": {strconv.FormatInt(now.Add(-time.Hour).Unix(), 10)},
		"end":   {strconv.FormatInt(now.Unix(), 10)},
	}, &response)
	return response.Data, err
}

// selectors splits names over selectors such as {__name__=~"a|b|c"}, each small
// enough for one request.
func selectors(names []string) []string {
	var result, batch []string
	length := 0
	flush := func() {
		if len(batch) > 0 {
			result = append(result, fmt.Sprintf("{__name__=~%s}", strconv.Quote(strings.Join(batch, "|"))))
		}
		batch, length = nil, 0
	}
	for _, name := range names {
		name = regexp.QuoteMeta(name)
		if len(batch) == maxMetrics || length+len(name) > maxSelector {
			flush()
		}
		batch = append(batch, name)
		length += len(name) + 1
	}
	flush()
	return result
}

func (c *Client) count(ctx context.Context, selector string) (map[string]int, error) {
	var response struct {
		Labels []struct {
			Total   int `json:"label_values_count"`
			Metrics []struct {
				Name   string `json:"label_value"`
				Series int    `json:"series_count"`
			} `json:"cardinality"`
		} `json:"labels"`
	}
	err := c.api.GetJSON(ctx, "api/v1/cardinality/label_values", url.Values{
		"label_names[]": {"__name__"},
		"selector":      {selector},
		"count_method":  {"active"},
		"limit":         {strconv.Itoa(maxMetrics)},
	}, &response)
	var status httpapi.StatusError
	if errors.As(err, &status) && status.Code == http.StatusBadRequest {
		return nil, fmt.Errorf("%w (is cardinality_analysis_enabled set in Mimir's limits?)", err)
	}
	if err != nil {
		return nil, err
	}

	counts := map[string]int{}
	for _, label := range response.Labels {
		if label.Total > len(label.Metrics) {
			return nil, fmt.Errorf("incomplete answer from Mimir: %d of %d metrics", len(label.Metrics), label.Total)
		}
		for _, metric := range label.Metrics {
			counts[metric.Name] = metric.Series
		}
	}
	return counts, nil
}
