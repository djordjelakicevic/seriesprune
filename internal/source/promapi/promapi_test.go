package promapi

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func fakeMimir(t *testing.T, path, answer string) (*Client, *http.Request) {
	t.Helper()
	var last http.Request
	mux := http.NewServeMux()
	mux.HandleFunc("GET /prometheus/"+path, func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		last = *r
		fmt.Fprint(w, answer)
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	client, err := New(server.URL+"/prometheus", "", "demo")
	if err != nil {
		t.Fatal(err)
	}
	return client, &last
}

func TestNames(t *testing.T) {
	client, request := fakeMimir(t, "api/v1/labels", `{"data":["__name__","job","pod"]}`)
	got, err := client.LabelNames(t.Context(), "up")
	if err != nil || !reflect.DeepEqual(got, []string{"job", "pod"}) {
		t.Errorf("LabelNames() = %q, %v", got, err)
	}
	if match := request.Form.Get("match[]"); match != `{__name__="up"}` || request.Form.Get("start") == "" {
		t.Errorf("asked for %v", request.Form)
	}

	client, request = fakeMimir(t, "api/v1/label/__name__/values", `{"data":["a","b"]}`)
	got, err = client.MetricNames(t.Context(), `{job="x"}`)
	if err != nil || !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Errorf("MetricNames() = %q, %v", got, err)
	}
	if match := request.Form.Get("match[]"); match != `{job="x"}` {
		t.Errorf("asked for %q", match)
	}

	client, request = fakeMimir(t, "api/v1/label/job/values", `{"data":["x"]}`)
	got, err = client.LabelValues(t.Context(), "job")
	if err != nil || !reflect.DeepEqual(got, []string{"x"}) || request.Form.Has("match[]") {
		t.Errorf("LabelValues() = %q, %v; asked for %v", got, err, request.Form)
	}
}

func TestTypes(t *testing.T) {
	client, _ := fakeMimir(t, "api/v1/metadata", `{"data":{"a":[{"type":"counter"},{"type":"counter"}],
		"b":[{"type":"gauge"}],"c":[{"type":"gauge"},{"type":"counter"},{"type":"gauge"}]}}`)
	got, err := client.Types(t.Context())
	want := map[string]string{"a": "counter", "b": "gauge", "c": "unknown"}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("Types() = %v, %v, want %v", got, err, want)
	}

	// Without this API the types are simply not known.
	client, _ = fakeMimir(t, "something/else", "")
	if got, err := client.Types(t.Context()); err != nil || len(got) != 0 {
		t.Errorf("Types() = %v, %v, want nothing", got, err)
	}
}

func TestValue(t *testing.T) {
	tests := []struct {
		result  string
		want    int
		wantErr string
	}{
		{`[{"metric":{},"value":[1700000000,"42"]}]`, 42, ""},
		{`[{"metric":{},"value":[1700000000,"1.2e+06"]}]`, 1200000, ""},
		{`[]`, 0, ""},
		{`[{"value":[1,"1"]},{"value":[1,"2"]}]`, 0, "not a single number"},
	}
	for _, tt := range tests {
		client, _ := fakeMimir(t, "api/v1/query", `{"data":{"result":`+tt.result+`}}`)
		got, err := client.Value(t.Context(), "count(up)")
		if got != tt.want || (err == nil) != (tt.wantErr == "") || err != nil && !strings.Contains(err.Error(), tt.wantErr) {
			t.Errorf("%s: Value() = %d, %v", tt.result, got, err)
		}
	}
}
