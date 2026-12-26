// Package httpapi is the small HTTP client shared by the packages that read
// from Grafana, Mimir and Loki. It can only send GET requests, which is how
// seriesprune guarantees that it never changes the systems it reads.
package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// requestTimeout limits a single request, including reading the response.
const requestTimeout = 30 * time.Second

// UserAgent is the name we give with every request. Mimir writes it to its
// query log, where package querylog uses it to leave out our own queries.
const UserAgent = "seriesprune"

// Client reads from one HTTP API.
type Client struct {
	base   *url.URL
	header http.Header
	http   *http.Client
}

// New returns a client for the API at baseURL, for example
// https://grafana.example.com. The header is sent with every request.
func New(baseURL string, header http.Header) (*Client, error) {
	base, err := url.Parse(baseURL)
	if err != nil {
		// url.Parse errors repeat the URL, which could contain a password.
		return nil, fmt.Errorf("invalid URL")
	}
	if base.Scheme != "http" && base.Scheme != "https" || base.Host == "" {
		return nil, fmt.Errorf("invalid URL: must start with http:// or https://")
	}
	if base.User != nil {
		return nil, fmt.Errorf("invalid URL: must not contain a user name or password")
	}
	client := &http.Client{
		Timeout: requestTimeout,
		// A redirect usually means a login page. Following it would also send
		// our headers, including the token, to wherever it points.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return &Client{base: base, header: header, http: client}, nil
}

// Bearer returns a header with a bearer token, or no header if token is empty.
func Bearer(token string) http.Header {
	header := http.Header{}
	if token != "" {
		header.Set("Authorization", "Bearer "+token)
	}
	return header
}

// Header returns the headers for Mimir and Loki: a bearer token and a tenant.
// Either may be empty.
func Header(token, tenant string) http.Header {
	header := Bearer(token)
	if tenant != "" {
		header.Set("X-Scope-OrgID", tenant)
	}
	return header
}

// StatusError is an answer with a status other than 200 OK.
type StatusError struct {
	Path string
	Code int
}

func (e StatusError) Error() string {
	return fmt.Sprintf("GET %s: %d %s%s", e.Path, e.Code, http.StatusText(e.Code), hint(e.Code))
}

// Get requests a path below the base URL and returns the response body.
func (c *Client) Get(ctx context.Context, path string, query url.Values) ([]byte, error) {
	target := c.base.JoinPath(path)
	target.RawQuery = query.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header = c.header.Clone()
	req.Header.Set("User-Agent", UserAgent)

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, StatusError{Path: target.Path, Code: resp.StatusCode}
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", target.Path, err)
	}
	return body, nil
}

// GetJSON is like Get, and decodes the response into out.
func (c *Client) GetJSON(ctx context.Context, path string, query url.Values, out any) error {
	body, err := c.Get(ctx, path, query)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("GET %s: response is not the expected JSON: %w", path, err)
	}
	return nil
}

// hint suggests the likely cause of an error status.
func hint(status int) string {
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return " (check the token and the tenant)"
	case status >= 300 && status < 400:
		return " (redirected, probably to a login page: check the URL and the token)"
	case status == http.StatusNotFound:
		return " (check the URL)"
	default:
		return ""
	}
}

// PathJoin builds a path from parts, escaping each one.
func PathJoin(parts ...string) string {
	escaped := make([]string, len(parts))
	for i, part := range parts {
		escaped[i] = url.PathEscape(part)
	}
	return strings.Join(escaped, "/")
}
