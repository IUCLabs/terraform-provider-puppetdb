package provider

import (
	"context"
	"crypto/tls"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

func providerSchema(t *testing.T) provider.SchemaResponse {
	t.Helper()
	resp := provider.SchemaResponse{}
	New("test")().Schema(context.Background(), provider.SchemaRequest{}, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("schema diagnostics: %v", resp.Diagnostics)
	}
	return resp
}

func strVal(v *string) tftypes.Value {
	if v == nil {
		return tftypes.NewValue(tftypes.String, nil)
	}
	return tftypes.NewValue(tftypes.String, *v)
}

type cfg struct {
	url, caFile, token, timeout tftypes.Value
}

func nullCfg() cfg {
	return cfg{strVal(nil), strVal(nil), strVal(nil), strVal(nil)}
}

func configure(t *testing.T, c cfg) *provider.ConfigureResponse {
	t.Helper()
	ctx := context.Background()
	s := providerSchema(t).Schema
	raw := tftypes.NewValue(s.Type().TerraformType(ctx), map[string]tftypes.Value{
		"url":     c.url,
		"ca_file": c.caFile,
		"token":   c.token,
		"timeout": c.timeout,
	})
	resp := &provider.ConfigureResponse{}
	New("test")().Configure(ctx, provider.ConfigureRequest{Config: tfsdk.Config{Schema: s, Raw: raw}}, resp)
	return resp
}

func clearEnv(t *testing.T) {
	t.Setenv(envURL, "")
	t.Setenv(envToken, "")
	t.Setenv(envCAFile, "")
}

func errorSummaries(resp *provider.ConfigureResponse) string {
	var got []string
	for _, d := range resp.Diagnostics.Errors() {
		got = append(got, d.Summary())
	}
	return strings.Join(got, "|")
}

func TestProviderMetadata(t *testing.T) {
	resp := &provider.MetadataResponse{}
	New("1.2.3")().Metadata(context.Background(), provider.MetadataRequest{}, resp)
	if resp.TypeName != "puppetdb" || resp.Version != "1.2.3" {
		t.Errorf("metadata = %+v", resp)
	}
}

func TestProviderSchema(t *testing.T) {
	s := providerSchema(t).Schema
	for _, name := range []string{"url", "ca_file", "token", "timeout"} {
		a, ok := s.Attributes[name]
		if !ok || a.IsRequired() || !a.IsOptional() {
			t.Errorf("%s must exist and be optional", name)
		}
	}
	if !s.Attributes["token"].IsSensitive() {
		t.Error("token must be sensitive")
	}
}

func TestConfigureFromAttributes(t *testing.T) {
	clearEnv(t)
	c := nullCfg()
	c.url = strVal(sp("https://pdb.example.com"))
	c.token = strVal(sp(" tok \n"))
	c.timeout = strVal(sp("15s"))
	resp := configure(t, c)
	if resp.Diagnostics.HasError() {
		t.Fatalf("diagnostics: %v", resp.Diagnostics)
	}
	cl, ok := resp.DataSourceData.(*Client)
	if !ok {
		t.Fatalf("DataSourceData = %T", resp.DataSourceData)
	}
	if cl.BaseURL.String() != "https://pdb.example.com" || cl.Token != "tok" || cl.HTTPClient.Timeout != 15*time.Second {
		t.Errorf("client = %+v", cl)
	}
	if resp.ResourceData != nil {
		t.Error("provider has no resources")
	}
}

func TestConfigureEnvFallback(t *testing.T) {
	clearEnv(t)
	t.Setenv(envURL, "https://env.example.com")
	t.Setenv(envToken, "envtok")
	resp := configure(t, nullCfg())
	if resp.Diagnostics.HasError() {
		t.Fatalf("diagnostics: %v", resp.Diagnostics)
	}
	cl := resp.DataSourceData.(*Client)
	if cl.BaseURL.String() != "https://env.example.com" || cl.Token != "envtok" || cl.HTTPClient.Timeout != defaultTimeout {
		t.Errorf("client = %+v", cl)
	}
}

func TestConfigureAttributesOverrideEnv(t *testing.T) {
	clearEnv(t)
	t.Setenv(envURL, "https://env.example.com")
	c := nullCfg()
	c.url = strVal(sp("https://cfg.example.com"))
	resp := configure(t, c)
	if resp.Diagnostics.HasError() {
		t.Fatalf("diagnostics: %v", resp.Diagnostics)
	}
	cl := resp.DataSourceData.(*Client)
	if cl.BaseURL.String() != "https://cfg.example.com" || cl.Token != "" {
		t.Errorf("client = %+v", cl)
	}
}

func TestConfigureErrors(t *testing.T) {
	dir := t.TempDir()
	notPEM := filepath.Join(dir, "bad.pem")
	if err := os.WriteFile(notPEM, []byte("not a cert"), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name                 string
		url, caFile, timeout *string
		want                 string
	}{
		{"missing url", nil, nil, nil, "Missing PuppetDB URL"},
		{"empty url", sp(""), nil, nil, "Missing PuppetDB URL"},
		{"bad scheme", sp("ftp://pdb.example.com"), nil, nil, "Invalid PuppetDB URL"},
		{"no scheme", sp("pdb.example.com"), nil, nil, "Invalid PuppetDB URL"},
		{"bad timeout", sp("https://pdb.example.com"), nil, sp("soon"), "Invalid timeout"},
		{"zero timeout", sp("https://pdb.example.com"), nil, sp("0s"), "Invalid timeout"},
		{"negative timeout", sp("https://pdb.example.com"), nil, sp("-5s"), "Invalid timeout"},
		{"both", nil, nil, sp("x"), "Missing PuppetDB URL|Invalid timeout"},
		{"missing ca", sp("https://pdb.example.com"), sp(filepath.Join(dir, "nope.pem")), nil, "Invalid CA file"},
		{"non-pem ca", sp("https://pdb.example.com"), sp(notPEM), nil, "Invalid CA file"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearEnv(t)
			resp := configure(t, cfg{strVal(tc.url), strVal(tc.caFile), strVal(nil), strVal(tc.timeout)})
			if resp.DataSourceData != nil {
				t.Error("client configured despite errors")
			}
			if got := errorSummaries(resp); got != tc.want {
				t.Errorf("errors = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestConfigureUnknownSkips(t *testing.T) {
	clearEnv(t)
	c := nullCfg()
	c.url = tftypes.NewValue(tftypes.String, tftypes.UnknownValue)
	resp := configure(t, c)
	if resp.Diagnostics.HasError() || resp.DataSourceData != nil {
		t.Fatalf("diagnostics = %v, data = %v", resp.Diagnostics, resp.DataSourceData)
	}
}

func TestConfigureCAFileTrusted(t *testing.T) {
	clearEnv(t)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[]`))
	}))
	defer srv.Close()
	caFile := filepath.Join(t.TempDir(), "ca.pem")
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	if err := os.WriteFile(caFile, pemBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	c := nullCfg()
	c.url = strVal(&srv.URL)
	resp := configure(t, c)
	if resp.Diagnostics.HasError() {
		t.Fatal(resp.Diagnostics)
	}
	if _, err := resp.DataSourceData.(*Client).Nodes(context.Background(), ""); err == nil {
		t.Error("untrusted certificate accepted without ca_file")
	}

	t.Setenv(envCAFile, caFile)
	resp = configure(t, c)
	if resp.Diagnostics.HasError() {
		t.Fatal(resp.Diagnostics)
	}
	cl := resp.DataSourceData.(*Client)
	if tr, ok := cl.HTTPClient.Transport.(*http.Transport); !ok || tr.TLSClientConfig.MinVersion != tls.VersionTLS12 {
		t.Errorf("transport = %+v", cl.HTTPClient.Transport)
	}
	if _, err := cl.Nodes(context.Background(), ""); err != nil {
		t.Errorf("request with ca_file: %v", err)
	}
}

func TestDataSourcesRegistered(t *testing.T) {
	ctx := context.Background()
	p := New("test")()
	var got []string
	for _, f := range p.DataSources(ctx) {
		resp := &datasource.MetadataResponse{}
		f().Metadata(ctx, datasource.MetadataRequest{ProviderTypeName: "puppetdb"}, resp)
		got = append(got, resp.TypeName)
	}
	if strings.Join(got, ",") != "puppetdb_nodes,puppetdb_facts" {
		t.Errorf("data sources = %v", got)
	}
	if len(p.Resources(ctx)) != 0 {
		t.Error("no resources expected")
	}
}
