package grafana

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestExtract(t *testing.T) {
	tests := []struct {
		name, dashboard string
		want            []Query
	}{
		{"panel", `{"title":"D","panels":[{"title":"P","targets":[{"expr":"up"},{"expr":" "}]}]}`,
			[]Query{{"P", "up"}}},
		{"panel inside a collapsed row", `{"panels":[{"type":"row","title":"R","panels":[{"title":"P","targets":[{"expr":"up"}]}]}]}`,
			[]Query{{"P", "up"}}},
		{"old rows format", `{"rows":[{"panels":[{"title":"P","targets":[{"expr":"up"}]}]}]}`,
			[]Query{{"P", "up"}}},
		{"newer elements format", `{"elements":{"panel-1":{"kind":"Panel","spec":{"title":"P","data":{"spec":{"queries":[
			{"spec":{"query":{"kind":"DataQuery","group":"prometheus","spec":{"expr":"up"}}}},
			{"spec":{"query":{"kind":"DataQuery","group":"loki","spec":{"expr":"{a=\"b\"}"}}}}]}}}}}}`,
			[]Query{{"P", "up"}}},
		{"annotation", `{"annotations":{"list":[{"name":"Deploys","expr":"changes(x[5m])"}]}}`,
			[]Query{{"dashboard", "changes(x[5m])"}}},
		{"Loki panel is ignored", `{"panels":[{"datasource":{"type":"loki"},"targets":[{"expr":"{a=\"b\"}"}]}]}`, nil},
		{"mixed panel", `{"panels":[{"title":"P","datasource":{"type":"datasource","uid":"-- Mixed --"},"targets":[
			{"datasource":{"type":"loki"},"expr":"{a=\"b\"}"},{"datasource":{"type":"prometheus"},"expr":"up"}]}]}`,
			[]Query{{"P", "up"}}},
		{"data source given by name only", `{"panels":[{"title":"P","datasource":"Main","targets":[{"expr":"up"}]}]}`,
			[]Query{{"P", "up"}}},
		{"cloud Prometheus", `{"panels":[{"title":"P","datasource":{"type":"grafana-amazonprometheus-datasource"},"targets":[{"expr":"up"}]}]}`,
			[]Query{{"P", "up"}}},

		{"variable, stored twice", `{"templating":{"list":[{"name":"i","type":"query","definition":"label_values(up{a=\"b,c\"}, instance)","query":{"query":"label_values(up{a=\"b,c\"}, instance)","refId":"A"}}]}}`,
			[]Query{{"variable", `group by (instance) (up{a="b,c"})`}}},
		{"variable from a query result", `{"templating":{"list":[{"name":"i","query":"query_result(topk(5, up))"}]}}`,
			[]Query{{"variable", "topk(5, up)"}}},
		{"variable without a metric", `{"templating":{"list":[{"name":"i","query":"label_values(job)"}]}}`, nil},
		{"variable from Loki", `{"templating":{"list":[{"name":"i","datasource":{"type":"loki"},"query":"label_values({a=\"b\"}, job)"}]}}`, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var dashboard any
			if err := json.Unmarshal([]byte(tt.dashboard), &dashboard); err != nil {
				t.Fatal(err)
			}
			if got := extract(dashboard).queries; !slices.Equal(got, tt.want) {
				t.Errorf("queries = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestExtractLabels(t *testing.T) {
	var dashboard any
	err := json.Unmarshal([]byte(`{"templating":{"list":[
		{"name":"a","query":"label_values(job)","definition":"label_values(job)"},
		{"name":"b","query":"label_values(up, pod)"},
		{"name":"c","datasource":{"type":"loki"},"query":"label_values(app)"}]}}`), &dashboard)
	if err != nil {
		t.Fatal(err)
	}
	if got := extract(dashboard).labels; !slices.Equal(got, []string{"job"}) {
		t.Errorf("labels = %q, want job", got)
	}
}

func TestExtractNumbers(t *testing.T) {
	tests := []struct {
		current string
		want    bool
	}{
		{`{"value":"1000"}`, true},
		{`{"value":0.5}`, true},
		{`{"value":["1","2"]}`, true},
		{`{"value":["1","up"]}`, false},
		{`{"value":"up"}`, false},
		{`{"value":""}`, false},
		{`{"value":[]}`, false},
		{`{}`, false},
		{`null`, false},
	}
	for _, tt := range tests {
		var dashboard any
		if err := json.Unmarshal([]byte(`{"templating":{"list":[{"name":"v","current":`+tt.current+`}]}}`), &dashboard); err != nil {
			t.Fatal(err)
		}
		if got := extract(dashboard).numbers["v"]; got != tt.want {
			t.Errorf("current = %s: number = %v, want %v", tt.current, got, tt.want)
		}
	}
}
