// Package promapi asks Mimir about metrics through the standard Prometheus
// query API: what their labels and types are, and how many series they have.
package promapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/djordjelakicevic/seriesprune/internal/source/httpapi"
)

// Client reads from one Mimir tenant.
type Client struct {
	api *httpapi.Client

	// now is the time all questions are about. It stays the same for the whole
	// run, so that numbers can be compared with each other.
	now time.Time
}

// New returns a client for Mimir's Prometheus API, for example
// http://mimir:8080/prometheus. tenant may be empty if Mimir has no tenants.
func New(baseURL, token, tenant string) (*Client, error) {
	api, err := httpapi.New(baseURL, httpapi.Header(token, tenant))
	if err != nil {
		return nil, err
	}
	return &Client{api: api, now: time.Now()}, nil
}

// MetricNames returns the metrics of the last hour that a selector such as
// {job="api"} fits.
func (c *Client) MetricNames(ctx context.Context, selector string) ([]string, error) {
	return c.names(ctx, "api/v1/label/__name__/values", selector)
}

// LabelNames returns the names of the labels that a metric had in the last
// hour, without the metric name itself.
func (c *Client) LabelNames(ctx context.Context, metric string) ([]string, error) {
	names, err := c.names(ctx, "api/v1/labels", Selector(metric))
	return slices.DeleteFunc(names, func(name string) bool { return name == "__name__" }), err
}

// LabelValues returns the values that a label had in the last hour.
func (c *Client) LabelValues(ctx context.Context, label string) ([]string, error) {
	return c.names(ctx, "api/v1/label/"+url.PathEscape(label)+"/values", "")
}

func (c *Client) names(ctx context.Context, path, selector string) ([]string, error) {
	var response struct {
		Data []string `json:"data"`
	}
	query := url.Values{
		"start": {strconv.FormatInt(c.now.Add(-time.Hour).Unix(), 10)},
		"end":   {strconv.FormatInt(c.now.Unix(), 10)},
	}
	if selector != "" {
		query.Set("match[]", selector)
	}
	err := c.api.GetJSON(ctx, path, query, &response)
	return response.Data, err
}

// Types returns the type of each metric, such as "counter" or "gauge", as far
// as Mimir knows them. Not every setup sends types to Mimir. A metric with
// different types in different places gets the type "unknown".
func (c *Client) Types(ctx context.Context) (map[string]string, error) {
	var response struct {
		Data map[string][]struct {
			Type string `json:"type"`
		} `json:"data"`
	}
	err := c.api.GetJSON(ctx, "api/v1/metadata", nil, &response)
	var status httpapi.StatusError
	if errors.As(err, &status) && status.Code == http.StatusNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading metric types: %w", err)
	}
	types := map[string]string{}
	for name, entries := range response.Data {
		for _, entry := range entries {
			if known, ok := types[name]; ok && known != entry.Type {
				types[name] = "unknown"
				break
			}
			types[name] = entry.Type
		}
	}
	return types, nil
}

// Value runs a query that returns a single number, such as count(up). It
// returns 0 if the result is empty.
func (c *Client) Value(ctx context.Context, query string) (int, error) {
	var response struct {
		Data struct {
			Result []struct {
				Value [2]any `json:"value"` // time, and the value as text
			} `json:"result"`
		} `json:"data"`
	}
	err := c.api.GetJSON(ctx, "api/v1/query", url.Values{
		"query": {query},
		"time":  {strconv.FormatInt(c.now.Unix(), 10)},
	}, &response)
	if err != nil || len(response.Data.Result) == 0 {
		return 0, err
	}
	text, _ := response.Data.Result[0].Value[1].(string)
	value, err := strconv.ParseFloat(text, 64)
	if err != nil || len(response.Data.Result) > 1 {
		return 0, errors.New("the answer to a query is not a single number")
	}
	return int(value), nil
}

// Selector returns the PromQL selector for a metric. This form also works for
// names with unusual characters.
func Selector(metric string) string {
	return LabelSelector("__name__", metric)
}

// LabelSelector returns the PromQL selector for one value of a label.
func LabelSelector(label, value string) string {
	return "{" + label + "=" + strconv.Quote(value) + "}"
}
