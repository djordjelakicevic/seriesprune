package grafana

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

// fakeGrafana serves count dashboards, d0, d1, ... Each has one panel of its own
// and the shared library panel "lib".
func fakeGrafana(t *testing.T, count int, libraryRequests *atomic.Int32) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/search", func(w http.ResponseWriter, r *http.Request) {
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		var items []string
		for i := (page - 1) * limit; i < min(page*limit, count); i++ {
			items = append(items, fmt.Sprintf(`{"uid":"d%d","title":"Dashboard %d"}`, i, i))
		}
		fmt.Fprintf(w, "[%s]", strings.Join(items, ","))
	})
	mux.HandleFunc("GET /api/dashboards/uid/{uid}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("uid") == "d3" && count == 4 {
			http.Error(w, "", http.StatusForbidden)
			return
		}
		fmt.Fprintf(w, `{"dashboard":{"panels":[{"targets":[{"expr":"metric_%s"}]},{"libraryPanel":{"uid":"lib"}}]}}`, r.PathValue("uid"))
	})
	mux.HandleFunc("GET /api/library-elements/lib", func(w http.ResponseWriter, _ *http.Request) {
		libraryRequests.Add(1)
		fmt.Fprint(w, `{"result":{"model":{"title":"Shared","targets":[{"expr":"shared_metric"}]}}}`)
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

func TestDashboards(t *testing.T) {
	const count = pageSize + 5 // needs a second page
	var libraryRequests atomic.Int32
	client, err := New(fakeGrafana(t, count, &libraryRequests).URL, "token")
	if err != nil {
		t.Fatal(err)
	}
	dashboards, err := client.Dashboards(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(dashboards) != count {
		t.Fatalf("got %d dashboards, want %d", len(dashboards), count)
	}
	for i, d := range dashboards {
		want := []Query{{"dashboard", fmt.Sprintf("metric_d%d", i)}, {"Shared", "shared_metric"}}
		if d.Title != fmt.Sprintf("Dashboard %d", i) || fmt.Sprint(d.Queries) != fmt.Sprint(want) {
			t.Fatalf("dashboard %d = %+v, want queries %v", i, d, want)
		}
	}
	if n := libraryRequests.Load(); n != 1 {
		t.Errorf("library panel was requested %d times, want 1", n)
	}
}

// One unreadable dashboard must fail the whole read, not be skipped.
func TestDashboardsFailsIfOneIsUnreadable(t *testing.T) {
	var libraryRequests atomic.Int32
	client, err := New(fakeGrafana(t, 4, &libraryRequests).URL, "token")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Dashboards(t.Context()); err == nil || !strings.Contains(err.Error(), "Dashboard 3") {
		t.Errorf("error = %v, want it to name Dashboard 3", err)
	}
}
