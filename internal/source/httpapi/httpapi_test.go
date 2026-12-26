package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNewRejectsBadURLs(t *testing.T) {
	for _, url := range []string{"", "grafana.example.com", "ftp://example.com", "https://", "https://user:hunter2@example.com", "http://hunter2 bad"} {
		_, err := New(url, nil)
		if err == nil {
			t.Errorf("New(%q) succeeded, want an error", url)
		} else if strings.Contains(err.Error(), "hunter2") {
			t.Errorf("New(%q) error reveals the password: %v", url, err)
		}
	}
}

func TestGet(t *testing.T) {
	const token = "very-secret"
	elsewhere := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("followed a redirect, with Authorization %q", r.Header.Get("Authorization"))
	}))
	defer elsewhere.Close()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("method = %s, want GET", r.Method)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer "+token {
			t.Errorf("Authorization = %q", got)
		}
		if got := r.Header.Get("User-Agent"); got != UserAgent {
			t.Errorf("User-Agent = %q", got)
		}
		switch r.URL.Path {
		case "/prefix/ok":
			_, _ = w.Write([]byte(`{"a":1}`))
		case "/prefix/text":
			_, _ = w.Write([]byte(`<html>`))
		case "/prefix/redirect":
			http.Redirect(w, r, elsewhere.URL, http.StatusFound)
		case "/prefix/denied":
			http.Error(w, "no", http.StatusForbidden)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client, err := New(server.URL+"/prefix/", Bearer(token))
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct{ path, wantErr string }{
		{"ok", ""},
		{"text", "not the expected JSON"},
		{"redirect", "login page"},
		{"denied", "check the token"},
		{"missing", "check the URL"},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			var out struct{ A int }
			err := client.GetJSON(t.Context(), tt.path, nil, &out)
			if tt.wantErr == "" {
				if err != nil || out.A != 1 {
					t.Fatalf("GetJSON = %+v, %v", out, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("GetJSON error = %v, want it to contain %q", err, tt.wantErr)
			}
			if strings.Contains(err.Error(), token) {
				t.Errorf("error reveals the token: %v", err)
			}
		})
	}
}
