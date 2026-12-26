package ruler

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

func TestRules(t *testing.T) {
	const twoNamespaces = `
b:
  - name: g2
    rules:
      - alert: Down
        expr: up == 0
        for: 5m
a:
  - name: g1
    interval: 1m
    rules:
      - record: job:up:sum
        expr: sum by (job) (up)
`
	tests := []struct {
		name, body string
		status     int
		want       []Rule
		wantErr    bool
	}{
		{name: "two namespaces", body: twoNamespaces, status: 200, want: []Rule{
			{Namespace: "a", Group: "g1", Name: "job:up:sum", Expr: "sum by (job) (up)", Records: true},
			{Namespace: "b", Group: "g2", Name: "Down", Expr: "up == 0"},
		}},
		{name: "no rules", body: "{}\n", status: 200},
		{name: "not YAML", body: "<html>: [", status: 200, wantErr: true},
		{name: "no access", body: "no org id", status: 401, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/prometheus/config/v1/rules" {
					t.Errorf("path = %s", r.URL.Path)
				}
				if got := r.Header.Get("X-Scope-OrgID"); got != "demo" {
					t.Errorf("X-Scope-OrgID = %q, want demo", got)
				}
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.body))
			}))
			defer server.Close()

			client, err := New(server.URL+"/prometheus", "", "demo")
			if err != nil {
				t.Fatal(err)
			}
			got, err := client.Rules(t.Context())
			if (err != nil) != tt.wantErr {
				t.Fatalf("Rules() error = %v, wantErr %v", err, tt.wantErr)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("Rules() = %+v, want %+v", got, tt.want)
			}
		})
	}
}
