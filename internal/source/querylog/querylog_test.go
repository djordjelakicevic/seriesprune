package querylog

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"testing"
	"time"
)

var start = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// fakeLoki returns the given lines, respecting the time range and the limit.
func fakeLoki(t *testing.T, lines []line) *Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		from, _ := strconv.ParseInt(r.FormValue("start"), 10, 64)
		to, _ := strconv.ParseInt(r.FormValue("end"), 10, 64)
		limit, _ := strconv.Atoi(r.FormValue("limit"))
		values := [][2]string{}
		for _, l := range lines {
			if ns := l.time.UnixNano(); ns >= from && ns < to && len(values) < limit {
				values = append(values, [2]string{strconv.FormatInt(ns, 10), l.text})
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"result": []any{map[string]any{"values": values}}}})
	}))
	t.Cleanup(server.Close)
	client, err := New(server.URL, "", "")
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func TestRead(t *testing.T) {
	at := func(hours int) time.Time { return start.Add(time.Duration(hours) * time.Hour) }
	client := fakeLoki(t, []line{
		{at(1), `success /prometheus/api/v1/query up`},
		{at(2), `failed /prometheus/api/v1/query_range sum(`},
		{at(3), `failed /prometheus/api/v1/query slow_metric`},
		{at(4), `success /prometheus/api/v1/labels ts=1 msg="query stats" param_match[]=up`},
		{at(5), `success /prometheus/api/v1/read ts=1 msg="query stats" param_matchers_0="{__name__=\"a\"}" param_matchers_1="{__name__=\"b\"}"`},
		{at(6), `success /prometheus/api/v1/query ts=1 msg="query stats" cut off`},
		{at(7), `  {"msg":"query stats"}`}, // another log format
		{at(30), `success /prometheus/api/v1/query_range up`},
		{at(31), "success /prometheus/api/v1/query sum(\n  up\n)"},
		{at(47), `failed /prometheus/api/v1/query up`},
		{at(48), `success /prometheus/api/v1/query too_late`},
	})
	got, err := client.Read(t.Context(), `{a="b"}`, "", start, at(48))
	if err != nil {
		t.Fatal(err)
	}
	for i := range got.Queries {
		got.Queries[i].Last = got.Queries[i].Last.UTC()
	}
	got.Oldest = got.Oldest.UTC()
	want := Log{
		Oldest: at(1), Lookups: 1, Unreadable: 2,
		Queries: []Query{
			{"slow_metric", 1, at(3), true},
			{"sum(", 1, at(2), true},
			{"sum(\n  up\n)", 1, at(31), false},
			{"up", 3, at(47), false},
			{`{__name__="a"}`, 1, at(5), false},
			{`{__name__="b"}`, 1, at(5), false},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Read() =\n%+v\nwant\n%+v", got, want)
	}
}

// Every line must be counted once, also around the borders between pages.
func TestReadManyLines(t *testing.T) {
	var lines []line
	for i := range 2*pageSize + 100 {
		// Groups of 7 lines have exactly the same time.
		lines = append(lines, line{start.Add(time.Duration(i/7) * time.Millisecond), "success /api/v1/query up"})
	}
	got, err := fakeLoki(t, lines).Read(t.Context(), `{a="b"}`, "", start, start.Add(window))
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Queries) != 1 || got.Queries[0].Count != len(lines) {
		t.Errorf("got %+v, want one query, counted %d times", got.Queries, len(lines))
	}
}

func TestLogQL(t *testing.T) {
	want := `{app="mimir"} |= "query stats" | logfmt user, user_agent, path, status, param_query | user_agent!~"seriesprune.*"` +
		` | user=~"(.*\\|)?team\\.a(\\|.*)?"` +
		` | line_format "{{.status}} {{.path}} {{if .param_query}}{{.param_query}}{{else}}{{__line__}}{{end}}" | keep none`
	if got := logQL(`{app="mimir"}`, "team.a"); got != want {
		t.Errorf("logQL() =\n%s\nwant\n%s", got, want)
	}
}
