// Package grafana reads dashboards and alert rules from the Grafana HTTP API. A service account
// with the Viewer role is enough.
package grafana

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"sync"

	"golang.org/x/sync/errgroup"

	"github.com/djordjelakicevic/seriesprune/internal/source/httpapi"
)

const (
	pageSize    = 1000 // dashboards per search request
	concurrency = 8    // dashboards requested at the same time
)

// Dashboard is a dashboard and everything in it that reads metrics.
type Dashboard struct {
	UID     string
	Title   string
	Queries []Query

	// Numbers holds the names of variables known to contain numbers.
	Numbers map[string]bool

	// Labels are labels whose values a variable lists for all metrics
	// together, as in label_values(job).
	Labels []string
}

// Client reads from one Grafana organization.
type Client struct {
	api *httpapi.Client
}

// New returns a client for the Grafana at baseURL.
func New(baseURL, token string) (*Client, error) {
	api, err := httpapi.New(baseURL, httpapi.Bearer(token))
	if err != nil {
		return nil, err
	}
	return &Client{api: api}, nil
}

// Dashboards returns every dashboard the token may see, sorted as Grafana
// sorts them. If any dashboard cannot be read it fails: with an incomplete
// picture, metrics that are in use could look unused.
func (c *Client) Dashboards(ctx context.Context) ([]Dashboard, error) {
	found, err := c.search(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing dashboards: %w", err)
	}

	dashboards := make([]Dashboard, len(found))
	library := &libraryPanels{api: c.api, panels: map[string]*libraryPanel{}}

	// Read dashboards in parallel. Each goroutine writes only its own element
	// of the slice, so no lock is needed. The first error cancels the rest.
	group, ctx := errgroup.WithContext(ctx)
	group.SetLimit(concurrency)
	for i, d := range found {
		group.Go(func() error {
			dashboard, err := c.dashboard(ctx, d.UID, library)
			if err != nil {
				return fmt.Errorf("dashboard %q (%s): %w", d.Title, d.UID, err)
			}
			dashboard.UID, dashboard.Title = d.UID, d.Title
			dashboards[i] = dashboard
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return nil, err
	}
	return dashboards, nil
}

type searchResult struct {
	UID   string `json:"uid"`
	Title string `json:"title"`
}

func (c *Client) search(ctx context.Context) ([]searchResult, error) {
	var all []searchResult
	for page := 1; ; page++ {
		var results []searchResult
		err := c.api.GetJSON(ctx, "api/search", url.Values{
			"type":  {"dash-db"},
			"limit": {strconv.Itoa(pageSize)},
			"page":  {strconv.Itoa(page)},
		}, &results)
		if err != nil {
			return nil, err
		}
		all = append(all, results...)
		if len(results) < pageSize {
			return all, nil
		}
	}
}

func (c *Client) dashboard(ctx context.Context, uid string, library *libraryPanels) (Dashboard, error) {
	var response struct {
		Dashboard any `json:"dashboard"`
	}
	if err := c.api.GetJSON(ctx, httpapi.PathJoin("api", "dashboards", "uid", uid), nil, &response); err != nil {
		return Dashboard{}, err
	}
	if response.Dashboard == nil {
		return Dashboard{}, fmt.Errorf("the response contains no dashboard")
	}

	content := extract(response.Dashboard)
	for _, panelUID := range content.libraryPanels {
		panel, err := library.get(ctx, panelUID)
		if err != nil {
			return Dashboard{}, fmt.Errorf("library panel %s: %w", panelUID, err)
		}
		content.queries = append(content.queries, extract(panel).queries...)
	}
	return Dashboard{Queries: content.queries, Numbers: content.numbers, Labels: content.labels}, nil
}

// libraryPanels fetches panels that are shared between dashboards. Grafana
// returns only a reference to them inside a dashboard. Each is fetched once.
type libraryPanels struct {
	api    *httpapi.Client
	mu     sync.Mutex // protects panels
	panels map[string]*libraryPanel
}

type libraryPanel struct {
	once  sync.Once
	model any
	err   error
}

func (l *libraryPanels) get(ctx context.Context, uid string) (any, error) {
	l.mu.Lock()
	panel, ok := l.panels[uid]
	if !ok {
		panel = &libraryPanel{}
		l.panels[uid] = panel
	}
	l.mu.Unlock()

	panel.once.Do(func() {
		var response struct {
			Result struct {
				Model any `json:"model"`
			} `json:"result"`
		}
		panel.err = l.api.GetJSON(ctx, httpapi.PathJoin("api", "library-elements", uid), nil, &response)
		panel.model = response.Result.Model
	})
	return panel.model, panel.err
}
