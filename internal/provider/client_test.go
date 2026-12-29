package provider

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

type capture struct {
	method, path, query, rawQuery, auth string
	hasAuth                             bool
}

func newTestClient(t *testing.T, status int, body string) (*Client, *capture) {
	t.Helper()
	got := &capture{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.method = r.Method
		got.path = r.URL.Path
		got.rawQuery = r.URL.RawQuery
		got.query = r.URL.Query().Get("query")
		got.auth = r.Header.Get("X-Authentication")
		_, got.hasAuth = r.Header["X-Authentication"]
		w.Header().Set("Content-Type", "application/json;charset=utf-8")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	u, err := parseBaseURL(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	return &Client{BaseURL: u, HTTPClient: &http.Client{Timeout: 5 * time.Second}}, got
}

func sp(s string) *string { return &s }

func TestNodesDecodeAndSort(t *testing.T) {
	body := `[
	 {"certname":"b.example","deactivated":null,"expired":null,"catalog_timestamp":null,
	  "facts_timestamp":"2026-12-01T00:00:00.000Z","report_timestamp":null,
	  "catalog_environment":null,"facts_environment":"production","report_environment":null,
	  "latest_report_status":null,"latest_report_noop":null,"latest_report_noop_pending":null,
	  "latest_report_hash":null,"latest_report_job_id":null,"pdbmux_source":"pdb2"},
	 {"certname":"a.example","deactivated":null,"expired":null,
	  "facts_timestamp":"2026-12-02T00:00:00.000Z","report_timestamp":"2026-12-02T00:01:00.000Z",
	  "catalog_environment":"production","latest_report_status":"unchanged"}
	]`
	c, got := newTestClient(t, http.StatusOK, body)
	nodes, err := c.Nodes(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if got.method != http.MethodGet || got.path != "/pdb/query/v4/nodes" || got.rawQuery != "" {
		t.Errorf("request = %+v", got)
	}
	want := []Node{
		{Certname: "a.example", ReportTimestamp: sp("2026-12-02T00:01:00.000Z"), FactsTimestamp: sp("2026-12-02T00:00:00.000Z"),
			CatalogEnvironment: sp("production"), LatestReportStatus: sp("unchanged")},
		{Certname: "b.example", FactsTimestamp: sp("2026-12-01T00:00:00.000Z")},
	}
	if !reflect.DeepEqual(nodes, want) {
		t.Errorf("nodes = %+v", nodes)
	}
}

func TestNodesQueryEncoding(t *testing.T) {
	c, got := newTestClient(t, http.StatusOK, `[]`)
	q := `["and", ["=", "catalog_environment", "a&b=c+d e"], ["~", "certname", "^web[0-9]+\\.example$"]]`
	nodes, err := c.Nodes(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 0 {
		t.Errorf("nodes = %v", nodes)
	}
	want := `["and",["=","catalog_environment","a&b=c+d e"],["~","certname","^web[0-9]+\\.example$"]]`
	if got.query != want {
		t.Errorf("query = %s, want %s", got.query, want)
	}
	if !strings.HasPrefix(got.rawQuery, "query=") || strings.ContainsAny(got.rawQuery, " \"[]") || strings.Count(got.rawQuery, "&") != 0 {
		t.Errorf("raw query not encoded: %s", got.rawQuery)
	}
	vals, err := url.ParseQuery(got.rawQuery)
	if err != nil || len(vals) != 1 || vals.Get("query") != want {
		t.Errorf("raw query = %s", got.rawQuery)
	}
}

func TestBaseURLPathPreserved(t *testing.T) {
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		_, _ = w.Write([]byte(`[]`))
	}))
	defer srv.Close()
	u, _ := parseBaseURL(srv.URL + "/prefix/")
	c := &Client{BaseURL: u, HTTPClient: srv.Client()}
	if _, err := c.Nodes(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	if path != "/prefix/pdb/query/v4/nodes" {
		t.Errorf("path = %s", path)
	}
}

func TestTokenHeader(t *testing.T) {
	c, got := newTestClient(t, http.StatusOK, `[]`)
	if _, err := c.Nodes(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	if got.hasAuth {
		t.Error("X-Authentication sent without a token")
	}
	c.Token = "s3cret"
	if _, err := c.Nodes(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	if got.auth != "s3cret" {
		t.Errorf("X-Authentication = %q", got.auth)
	}
}

func TestErrorsFailHard(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"502", http.StatusBadGateway, `all backends failed`, "HTTP 502"},
		{"500 json", http.StatusInternalServerError, `[]`, "HTTP 500"},
		{"404", http.StatusNotFound, `not found`, "HTTP 404"},
		{"204 empty", http.StatusNoContent, ``, "HTTP 204"},
		{"malformed", http.StatusOK, `[{"certname":"a"`, "decoding response"},
		{"html", http.StatusOK, `<html>oops</html>`, "not a JSON array"},
		{"null", http.StatusOK, `null`, "not a JSON array"},
		{"empty body", http.StatusOK, ``, "not a JSON array"},
		{"object", http.StatusOK, `{"error":"x"}`, "not a JSON array"},
		{"trailing", http.StatusOK, `[] []`, "trailing data"},
		{"wrong type", http.StatusOK, `[{"certname":1}]`, "decoding node 0"},
		{"no certname", http.StatusOK, `[{"report_timestamp":"x"}]`, "no certname"},
		{"duplicate", http.StatusOK, `[{"certname":"a"},{"certname":"a"}]`, "duplicate node"},
		{"not object", http.StatusOK, `["a"]`, "decoding node 0"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := newTestClient(t, tc.status, tc.body)
			nodes, err := c.Nodes(context.Background(), "")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if nodes != nil {
				t.Errorf("nodes = %v, want nil on error", nodes)
			}
		})
	}
}

func TestFactsErrorsFailHard(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"503", http.StatusServiceUnavailable, `down`, "HTTP 503"},
		{"malformed", http.StatusOK, `[{"certname":"a","name":"os","value":{`, "decoding response"},
		{"missing value", http.StatusOK, `[{"certname":"a","name":"os"}]`, "lacks certname, name or value"},
		{"missing name", http.StatusOK, `[{"certname":"a","value":1}]`, "lacks certname, name or value"},
		{"missing certname", http.StatusOK, `[{"name":"os","value":1}]`, "lacks certname, name or value"},
		{"duplicate", http.StatusOK, `[{"certname":"a","name":"os","value":1},{"certname":"a","name":"os","value":2}]`, "duplicate fact"},
		{"aggregate row", http.StatusOK, `[{"value":"Debian","count":3}]`, "lacks certname, name or value"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := newTestClient(t, tc.status, tc.body)
			facts, err := c.Facts(context.Background(), []string{"os"}, "")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if facts != nil {
				t.Errorf("facts = %v, want nil on error", facts)
			}
		})
	}
}

func TestFactsDecodeStructured(t *testing.T) {
	body := `[
	 {"certname":"a.example","name":"networking","environment":"production",
	  "value":{"ip":"10.0.0.1","interfaces":{"eth0":{"mtu":1500,"bindings":[{"address":"10.0.0.1","netmask":"255.255.255.0"}]}},"fqdn":"a.example"}},
	 {"certname":"a.example","name":"processorcount","value":4},
	 {"certname":"a.example","name":"is_virtual","value":true},
	 {"certname":"a.example","name":"empty","value":null},
	 {"certname":"b.example","name":"networking","value":{"ip":"10.0.0.2"}},
	 {"certname":"b.example","name":"memorysize_mb","value":32768.123456789012},
	 {"certname":"b.example","name":"html","value":"<a&b>"}
	]`
	c, got := newTestClient(t, http.StatusOK, body)
	facts, err := c.Facts(context.Background(), []string{"networking", "processorcount", "is_virtual", "empty", "memorysize_mb", "html"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if got.path != "/pdb/query/v4/facts" {
		t.Errorf("path = %s", got.path)
	}
	want := map[string]map[string]string{
		"a.example": {
			"networking":     `{"fqdn":"a.example","interfaces":{"eth0":{"bindings":[{"address":"10.0.0.1","netmask":"255.255.255.0"}],"mtu":1500}},"ip":"10.0.0.1"}`,
			"processorcount": `4`,
			"is_virtual":     `true`,
			"empty":          `null`,
		},
		"b.example": {
			"networking":    `{"ip":"10.0.0.2"}`,
			"memorysize_mb": `32768.123456789012`,
			"html":          `"<a&b>"`,
		},
	}
	if !reflect.DeepEqual(facts, want) {
		t.Errorf("facts = %#v", facts)
	}

	var net map[string]any
	if err := json.Unmarshal([]byte(facts["a.example"]["networking"]), &net); err != nil {
		t.Fatal(err)
	}
	eth0 := net["interfaces"].(map[string]any)["eth0"].(map[string]any)
	if eth0["mtu"].(float64) != 1500 || eth0["bindings"].([]any)[0].(map[string]any)["address"] != "10.0.0.1" {
		t.Errorf("round-trip = %v", net)
	}
}

func TestFactsEmptyResult(t *testing.T) {
	c, _ := newTestClient(t, http.StatusOK, `[]`)
	facts, err := c.Facts(context.Background(), []string{"os"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if facts == nil || len(facts) != 0 {
		t.Errorf("facts = %v, want empty non-nil map", facts)
	}
}

func TestFactsQueryComposition(t *testing.T) {
	cases := []struct {
		name  string
		names []string
		query string
		want  string
	}{
		{"names only", []string{"os"}, "", `["in","name",["array",["os"]]]`},
		{"names only whitespace query", []string{"os", "networking"}, "  ", `["in","name",["array",["os","networking"]]]`},
		{"and", []string{"os", "networking"}, `["=", "certname", "a.example"]`,
			`["and",["=","certname","a.example"],["in","name",["array",["os","networking"]]]]`},
		{"nested and", []string{"os"}, `["and", ["=", "environment", "production"], ["~", "certname", "^web"]]`,
			`["and",["and",["=","environment","production"],["~","certname","^web"]],["in","name",["array",["os"]]]]`},
		{"subquery", []string{"os"}, `["in", "certname", ["extract", "certname", ["select_nodes", ["=", "catalog_environment", "production"]]]]`,
			`["and",["in","certname",["extract","certname",["select_nodes",["=","catalog_environment","production"]]]],["in","name",["array",["os"]]]]`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, got := newTestClient(t, http.StatusOK, `[]`)
			if _, err := c.Facts(context.Background(), tc.names, tc.query); err != nil {
				t.Fatal(err)
			}
			if got.query != tc.want {
				t.Errorf("query = %s\nwant    %s", got.query, tc.want)
			}
			vals, err := url.ParseQuery(got.rawQuery)
			if err != nil || vals.Get("query") != tc.want {
				t.Errorf("raw query %q did not decode to the AST", got.rawQuery)
			}
		})
	}
}

func TestQueryValidation(t *testing.T) {
	cases := []struct {
		name  string
		names []string
		query string
		want  string
	}{
		{"no names", nil, "", "at least one fact name"},
		{"empty name", []string{"os", ""}, "", "empty string"},
		{"not json", []string{"os"}, `certname = "a"`, "AST JSON array"},
		{"pql", []string{"os"}, `facts { certname = "a" }`, "AST JSON array"},
		{"object", []string{"os"}, `{"op":"="}`, "AST JSON array"},
		{"null", []string{"os"}, `null`, "AST JSON array"},
		{"empty array", []string{"os"}, `[]`, "empty array"},
		{"non-string op", []string{"os"}, `[1, "a"]`, "operator string"},
		{"extract", []string{"os"}, `["extract", ["certname"], ["=", "name", "os"]]`, `"extract"`},
		{"from", []string{"os"}, `["from", "nodes", ["=", "certname", "a"]]`, `"from"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				called = true
				_, _ = w.Write([]byte(`[]`))
			}))
			defer srv.Close()
			u, _ := parseBaseURL(srv.URL)
			c := &Client{BaseURL: u, HTTPClient: srv.Client()}
			_, err := c.Facts(context.Background(), tc.names, tc.query)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if called {
				t.Error("request sent despite invalid input")
			}
		})
	}
	if _, err := (&Client{}).Nodes(context.Background(), `["extract", "certname"]`); err == nil {
		t.Error("nodes accepted an extract query")
	}
}

func TestParseBaseURL(t *testing.T) {
	for _, ok := range []string{"https://pdb.example.com", "http://127.0.0.1:8080", "https://pdb.example.com/prefix/", " https://pdb.example.com "} {
		if _, err := parseBaseURL(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"pdb.example.com", "ftp://pdb.example.com", "https://", "https://pdb.example.com?x=1", "https://pdb.example.com/#f", "://"} {
		if _, err := parseBaseURL(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func newHeaderClient(t *testing.T, header []string, body string) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		for _, v := range header {
			w.Header().Add("X-Backends", v)
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	u, err := parseBaseURL(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	return &Client{BaseURL: u, HTTPClient: &http.Client{Timeout: 5 * time.Second}}
}

func TestBackendsHeader(t *testing.T) {
	cases := []struct {
		name   string
		header []string
		want   string
	}{
		{"absent", nil, ""},
		{"complete", []string{"2/2"}, ""},
		{"complete spaced", []string{" 3/3 "}, ""},
		{"partial", []string{"1/2"}, `partial response: X-Backends "1/2"`},
		{"none contributed", []string{"0/2"}, `partial response: X-Backends "0/2"`},
		{"zero configured", []string{"0/0"}, `partial response: X-Backends "0/0"`},
		{"more than configured", []string{"3/2"}, `partial response: X-Backends "3/2"`},
		{"negative", []string{"-1/-1"}, `partial response: X-Backends "-1/-1"`},
		{"garbage", []string{"garbage"}, `malformed X-Backends header "garbage"`},
		{"empty", []string{""}, `malformed X-Backends header ""`},
		{"no denominator", []string{"2/"}, `malformed X-Backends header "2/"`},
		{"extra part", []string{"2/2/2"}, `malformed X-Backends header "2/2/2"`},
		{"repeated", []string{"2/2", "2/2"}, `malformed X-Backends header "2/2,2/2"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			check := func(t *testing.T, err error) {
				t.Helper()
				if tc.want == "" {
					if err != nil {
						t.Fatalf("err = %v", err)
					}
					return
				}
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("err = %v, want %q", err, tc.want)
				}
			}
			t.Run("nodes", func(t *testing.T) {
				nodes, err := newHeaderClient(t, tc.header, `[{"certname":"a"}]`).Nodes(context.Background(), "")
				check(t, err)
				if tc.want != "" && nodes != nil {
					t.Errorf("nodes = %v, want nil on error", nodes)
				}
			})
			t.Run("facts", func(t *testing.T) {
				facts, err := newHeaderClient(t, tc.header, `[{"certname":"a","name":"os","value":1}]`).Facts(context.Background(), []string{"os"}, "")
				check(t, err)
				if tc.want != "" && facts != nil {
					t.Errorf("facts = %v, want nil on error", facts)
				}
			})
		})
	}
}

func TestRedirectNotFollowed(t *testing.T) {
	var leaked bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, leaked = r.Header["X-Authentication"]
		_, _ = w.Write([]byte(`[]`))
	}))
	t.Cleanup(target.Close)
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+r.URL.Path, http.StatusFound)
	}))
	t.Cleanup(redirector.Close)
	u, err := parseBaseURL(redirector.URL)
	if err != nil {
		t.Fatal(err)
	}
	hc, err := newHTTPClient("", 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c := &Client{BaseURL: u, Token: "s3cret", HTTPClient: hc}
	if _, err := c.Nodes(context.Background(), ""); err == nil || !strings.Contains(err.Error(), "HTTP 302") {
		t.Fatalf("err = %v, want HTTP 302", err)
	}
	if leaked {
		t.Error("redirect followed with token")
	}
}

func TestTruncateRuneBoundary(t *testing.T) {
	body := []byte(strings.Repeat("a", maxErrorBody-1) + "é" + "tail")
	got := truncate(body)
	if !utf8.ValidString(got) {
		t.Fatalf("truncate produced invalid UTF-8: %q", got[len(got)-8:])
	}
	if want := strings.Repeat("a", maxErrorBody-1) + "..."; got != want {
		t.Errorf("truncate = %q..., want cut before the multi-byte rune", got[len(got)-8:])
	}
	short := []byte("  héllo  ")
	if got := truncate(short); got != "héllo" {
		t.Errorf("truncate(short) = %q", got)
	}
}
