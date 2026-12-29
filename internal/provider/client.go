package provider

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	queryPrefix    = "/pdb/query/v4/"
	maxErrorBody   = 512
	backendsHeader = "X-Backends"
)

const completenessNote = "A response carrying an `X-Backends: <contributed>/<configured>` header (from pdbmux) fails the read unless every configured backend contributed; a malformed header also fails it, and a response without the header is treated as plain PuppetDB. " +
	"An empty result can still be legitimate, e.g. from an empty or rebuilt PuppetDB, so a consumer that deletes resources when a node is absent should guard with a lifecycle postcondition such as "

// Client queries the PuppetDB v4 query API with GET requests only.
type Client struct {
	BaseURL    *url.URL
	Token      string
	HTTPClient *http.Client
}

// Node is one record from /pdb/query/v4/nodes.
type Node struct {
	Certname           string  `json:"certname"`
	ReportTimestamp    *string `json:"report_timestamp"`
	FactsTimestamp     *string `json:"facts_timestamp"`
	CatalogEnvironment *string `json:"catalog_environment"`
	LatestReportStatus *string `json:"latest_report_status"`
	Deactivated        *string `json:"deactivated"`
	Expired            *string `json:"expired"`
}

type factRecord struct {
	Certname string          `json:"certname"`
	Name     string          `json:"name"`
	Value    json.RawMessage `json:"value"`
}

func parseBaseURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, err
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("scheme must be http or https, got %q", u.Scheme)
	}
	if u.Host == "" {
		return nil, errors.New("host is empty")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("must not contain a query string or fragment")
	}
	return u, nil
}

func newHTTPClient(caFile string, timeout time.Duration) (*http.Client, error) {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if caFile != "" {
		pem, err := os.ReadFile(caFile)
		if err != nil {
			return nil, err
		}
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("no PEM certificates found in %s", caFile)
		}
		transport.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	}
	return &http.Client{
		Timeout:       timeout,
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}, nil
}

func (c *Client) endpointURL(entity, query string) string {
	u := *c.BaseURL
	u.Path = strings.TrimRight(u.Path, "/") + queryPrefix + entity
	u.RawPath = ""
	if query != "" {
		u.RawQuery = url.Values{"query": {query}}.Encode()
	}
	return u.String()
}

func (c *Client) query(ctx context.Context, entity, query string) ([]json.RawMessage, error) {
	target := c.endpointURL(entity, query)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if c.Token != "" {
		req.Header.Set("X-Authentication", c.Token)
	}
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", entity, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("GET %s: reading body: %w", entity, err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: HTTP %d: %s", entity, resp.StatusCode, truncate(body))
	}
	if err := checkBackends(resp.Header); err != nil {
		return nil, fmt.Errorf("GET %s: %w", entity, err)
	}
	return decodeArray(body)
}

// checkBackends rejects a pdbmux response merged from fewer backends than are
// configured. A response without the header is plain PuppetDB and accepted.
func checkBackends(h http.Header) error {
	values := h.Values(backendsHeader)
	if len(values) == 0 {
		return nil
	}
	raw := strings.Join(values, ",")
	a, b, ok := strings.Cut(strings.TrimSpace(raw), "/")
	contributed, errA := strconv.Atoi(a)
	configured, errB := strconv.Atoi(b)
	if len(values) != 1 || !ok || errA != nil || errB != nil {
		return fmt.Errorf("malformed %s header %q", backendsHeader, raw)
	}
	if configured <= 0 || contributed != configured {
		return fmt.Errorf("partial response: %s %q, want all configured backends", backendsHeader, raw)
	}
	return nil
}

func decodeArray(body []byte) ([]json.RawMessage, error) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil, fmt.Errorf("response is not a JSON array: %s", truncate(body))
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	var out []json.RawMessage
	if err := dec.Decode(&out); err != nil {
		return nil, fmt.Errorf("decoding response: %w", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("decoding response: trailing data after JSON array")
	}
	return out, nil
}

func truncate(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > maxErrorBody {
		cut := maxErrorBody
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		return s[:cut] + "..."
	}
	return s
}

// Nodes returns the nodes matching query, sorted by certname.
func (c *Client) Nodes(ctx context.Context, query string) ([]Node, error) {
	q, err := normaliseQuery(query)
	if err != nil {
		return nil, err
	}
	raw, err := c.query(ctx, "nodes", q)
	if err != nil {
		return nil, err
	}
	nodes := make([]Node, 0, len(raw))
	seen := make(map[string]bool, len(raw))
	for i, r := range raw {
		var n Node
		if err := json.Unmarshal(r, &n); err != nil {
			return nil, fmt.Errorf("decoding node %d: %w", i, err)
		}
		if n.Certname == "" {
			return nil, fmt.Errorf("node %d has no certname: %s", i, truncate(r))
		}
		if seen[n.Certname] {
			return nil, fmt.Errorf("duplicate node %q in response", n.Certname)
		}
		seen[n.Certname] = true
		nodes = append(nodes, n)
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].Certname < nodes[j].Certname })
	return nodes, nil
}

// Facts returns certname -> fact name -> canonical JSON-encoded value for the
// named facts on the nodes matching query.
func (c *Client) Facts(ctx context.Context, names []string, query string) (map[string]map[string]string, error) {
	q, err := factsQuery(names, query)
	if err != nil {
		return nil, err
	}
	raw, err := c.query(ctx, "facts", q)
	if err != nil {
		return nil, err
	}
	out := make(map[string]map[string]string)
	for i, r := range raw {
		var f factRecord
		if err := json.Unmarshal(r, &f); err != nil {
			return nil, fmt.Errorf("decoding fact %d: %w", i, err)
		}
		if f.Certname == "" || f.Name == "" || f.Value == nil {
			return nil, fmt.Errorf("fact %d lacks certname, name or value: %s", i, truncate(r))
		}
		value, err := canonicalJSON(f.Value)
		if err != nil {
			return nil, fmt.Errorf("fact %q on %q: %w", f.Name, f.Certname, err)
		}
		facts, ok := out[f.Certname]
		if !ok {
			facts = make(map[string]string)
			out[f.Certname] = facts
		}
		if _, dup := facts[f.Name]; dup {
			return nil, fmt.Errorf("duplicate fact %q for %q in response", f.Name, f.Certname)
		}
		facts[f.Name] = value
	}
	return out, nil
}

func canonicalJSON(raw json.RawMessage) (string, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return "", err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}

func normaliseQuery(query string) (string, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return "", nil
	}
	var ast []json.RawMessage
	if err := json.Unmarshal([]byte(query), &ast); err != nil || ast == nil {
		return "", fmt.Errorf("query must be a PuppetDB AST JSON array: %s", query)
	}
	if len(ast) == 0 {
		return "", errors.New("query must not be an empty array")
	}
	var op string
	if err := json.Unmarshal(ast[0], &op); err != nil {
		return "", fmt.Errorf("query must start with an operator string: %s", query)
	}
	switch op {
	case "extract", "from", "group_by", "order_by", "limit", "offset":
		return "", fmt.Errorf("query operator %q changes the response shape; pass a filter predicate", op)
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, []byte(query)); err != nil {
		return "", err
	}
	return buf.String(), nil
}

func factsQuery(names []string, query string) (string, error) {
	if len(names) == 0 {
		return "", errors.New("names must contain at least one fact name")
	}
	for _, n := range names {
		if n == "" {
			return "", errors.New("names must not contain an empty string")
		}
	}
	in := []any{"in", "name", []any{"array", names}}
	q, err := normaliseQuery(query)
	if err != nil {
		return "", err
	}
	var combined any = in
	if q != "" {
		combined = []any{"and", json.RawMessage(q), in}
	}
	b, err := json.Marshal(combined)
	if err != nil {
		return "", err
	}
	return string(b), nil
}
