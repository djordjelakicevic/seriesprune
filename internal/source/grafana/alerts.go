package grafana

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"

	"github.com/djordjelakicevic/seriesprune/internal/source/httpapi"
)

// Alert is a rule that is stored in Grafana itself, not in Mimir.
type Alert struct {
	Title   string
	Queries []string // PromQL
}

// Alerts returns the Grafana-managed alert and recording rules the token may see.
func (c *Client) Alerts(ctx context.Context) ([]Alert, error) {
	var folders map[string][]struct {
		Rules []struct {
			Alert struct {
				Title string `json:"title"`
				Data  []struct {
					DatasourceUID string `json:"datasourceUid"`
					Model         struct {
						Expr string `json:"expr"`
					} `json:"model"`
				} `json:"data"`
			} `json:"grafana_alert"`
		} `json:"rules"`
	}
	err := c.api.GetJSON(ctx, "api/ruler/grafana/api/v1/rules", nil, &folders)
	var status httpapi.StatusError
	if errors.As(err, &status) && status.Code == http.StatusNotFound {
		return nil, nil // alerting is turned off in this Grafana
	}
	if err != nil {
		return nil, fmt.Errorf("reading alert rules: %w", err)
	}
	if len(folders) == 0 {
		return nil, nil
	}

	types, err := c.datasourceTypes(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing data sources: %w", err)
	}
	var alerts []Alert
	for _, folder := range slices.Sorted(maps.Keys(folders)) {
		for _, group := range folders[folder] {
			for _, rule := range group.Rules {
				alert := Alert{Title: rule.Alert.Title}
				for _, data := range rule.Alert.Data {
					if data.Model.Expr != "" && mayBePrometheus(types[data.DatasourceUID]) {
						alert.Queries = append(alert.Queries, data.Model.Expr)
					}
				}
				alerts = append(alerts, alert)
			}
		}
	}
	return alerts, nil
}

// datasourceTypes returns the type of each data source by UID. Alert rules only
// contain the UID.
func (c *Client) datasourceTypes(ctx context.Context) (map[string]string, error) {
	var datasources []struct {
		UID  string `json:"uid"`
		Type string `json:"type"`
	}
	err := c.api.GetJSON(ctx, "api/datasources", nil, &datasources)
	var status httpapi.StatusError
	if errors.As(err, &status) && status.Code == http.StatusForbidden {
		return nil, nil // all types stay unknown, and unknown counts as Prometheus
	}
	if err != nil {
		return nil, err
	}
	types := map[string]string{}
	for _, d := range datasources {
		types[d.UID] = d.Type
	}
	return types, nil
}
