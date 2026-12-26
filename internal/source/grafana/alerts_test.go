package grafana

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestAlerts(t *testing.T) {
	const rules = `{"Folder":[{"name":"g","rules":[{"grafana_alert":{"title":"Errors","data":[
		{"datasourceUid":"m","model":{"expr":"sum(errors)"}},
		{"datasourceUid":"l","model":{"expr":"count_over_time({a=\"b\"}[5m])"}},
		{"datasourceUid":"__expr__","model":{"type":"threshold","expression":"A"}}]}}]}]}`
	const logQuery = `count_over_time({a="b"}[5m])`
	tests := []struct {
		name                           string
		rulesStatus, datasourcesStatus int
		want                           []Alert
		wantErr                        bool
	}{
		{"reads only Prometheus queries", 200, 200, []Alert{{"Errors", []string{"sum(errors)"}}}, false},
		{"unknown data sources count as Prometheus", 200, 403, []Alert{{"Errors", []string{"sum(errors)", logQuery}}}, false},
		{"alerting turned off", 404, 200, nil, false},
		{"no access to rules", 403, 200, nil, true},
		{"data sources fail", 200, 500, nil, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.HandleFunc("GET /api/ruler/grafana/api/v1/rules", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.rulesStatus)
				fmt.Fprint(w, rules)
			})
			mux.HandleFunc("GET /api/datasources", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.datasourcesStatus)
				fmt.Fprint(w, `[{"uid":"m","type":"prometheus"},{"uid":"l","type":"loki"}]`)
			})
			server := httptest.NewServer(mux)
			defer server.Close()

			client, err := New(server.URL, "")
			if err != nil {
				t.Fatal(err)
			}
			got, err := client.Alerts(t.Context())
			if (err != nil) != tt.wantErr {
				t.Fatalf("Alerts() error = %v, wantErr %v", err, tt.wantErr)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Alerts() = %v, want %v", got, tt.want)
			}
		})
	}
}
