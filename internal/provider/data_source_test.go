package provider

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

func readDataSource(t *testing.T, ds datasource.DataSource, client *Client, values map[string]tftypes.Value) *datasource.ReadResponse {
	t.Helper()
	ctx := context.Background()
	sresp := &datasource.SchemaResponse{}
	ds.Schema(ctx, datasource.SchemaRequest{}, sresp)
	if sresp.Diagnostics.HasError() {
		t.Fatal(sresp.Diagnostics)
	}
	s := sresp.Schema
	objType := s.Type().TerraformType(ctx).(tftypes.Object)
	vals := map[string]tftypes.Value{}
	for name, typ := range objType.AttributeTypes {
		if v, ok := values[name]; ok {
			vals[name] = v
		} else {
			vals[name] = tftypes.NewValue(typ, nil)
		}
	}
	raw := tftypes.NewValue(objType, vals)

	if client != nil {
		cresp := &datasource.ConfigureResponse{}
		ds.(datasource.DataSourceWithConfigure).Configure(ctx, datasource.ConfigureRequest{ProviderData: client}, cresp)
		if cresp.Diagnostics.HasError() {
			t.Fatal(cresp.Diagnostics)
		}
	}
	resp := &datasource.ReadResponse{State: tfsdk.State{Schema: s, Raw: tftypes.NewValue(objType, nil)}}
	ds.Read(ctx, datasource.ReadRequest{Config: tfsdk.Config{Schema: s, Raw: raw}}, resp)
	return resp
}

func TestNodesDataSourceRead(t *testing.T) {
	c, got := newTestClient(t, http.StatusOK, `[
	 {"certname":"b.example","report_timestamp":null,"facts_timestamp":"2026-12-01T00:00:00Z","catalog_environment":null,"latest_report_status":null,"deactivated":null,"expired":null},
	 {"certname":"a.example","report_timestamp":"2026-12-02T00:00:00Z","facts_timestamp":"2026-12-02T00:00:00Z","catalog_environment":"production","latest_report_status":"changed","deactivated":null,"expired":null}
	]`)
	resp := readDataSource(t, NewNodesDataSource(), c, map[string]tftypes.Value{
		"query": tftypes.NewValue(tftypes.String, `["=","catalog_environment","production"]`),
	})
	if resp.Diagnostics.HasError() {
		t.Fatal(resp.Diagnostics)
	}
	if got.query != `["=","catalog_environment","production"]` {
		t.Errorf("query = %s", got.query)
	}
	var state nodesDataSourceModel
	resp.Diagnostics.Append(resp.State.Get(context.Background(), &state)...)
	if resp.Diagnostics.HasError() {
		t.Fatal(resp.Diagnostics)
	}
	var certnames []string
	state.Certnames.ElementsAs(context.Background(), &certnames, false)
	if strings.Join(certnames, ",") != "a.example,b.example" {
		t.Errorf("certnames = %v", certnames)
	}
	var nodes []struct {
		Certname           types.String `tfsdk:"certname"`
		ReportTimestamp    types.String `tfsdk:"report_timestamp"`
		FactsTimestamp     types.String `tfsdk:"facts_timestamp"`
		CatalogEnvironment types.String `tfsdk:"catalog_environment"`
		LatestReportStatus types.String `tfsdk:"latest_report_status"`
		Deactivated        types.String `tfsdk:"deactivated"`
		Expired            types.String `tfsdk:"expired"`
	}
	resp.Diagnostics.Append(state.Nodes.ElementsAs(context.Background(), &nodes, false)...)
	if resp.Diagnostics.HasError() || len(nodes) != 2 {
		t.Fatalf("nodes = %+v, diags = %v", nodes, resp.Diagnostics)
	}
	if nodes[0].Certname.ValueString() != "a.example" || nodes[0].LatestReportStatus.ValueString() != "changed" || nodes[0].CatalogEnvironment.ValueString() != "production" {
		t.Errorf("nodes[0] = %+v", nodes[0])
	}
	if !nodes[1].ReportTimestamp.IsNull() || !nodes[1].CatalogEnvironment.IsNull() || !nodes[1].Deactivated.IsNull() || nodes[1].FactsTimestamp.ValueString() != "2026-12-01T00:00:00Z" {
		t.Errorf("nodes[1] = %+v", nodes[1])
	}
}

func TestNodesDataSourceEmpty(t *testing.T) {
	c, _ := newTestClient(t, http.StatusOK, `[]`)
	resp := readDataSource(t, NewNodesDataSource(), c, nil)
	if resp.Diagnostics.HasError() {
		t.Fatal(resp.Diagnostics)
	}
	var state nodesDataSourceModel
	resp.State.Get(context.Background(), &state)
	if state.Nodes.IsNull() || len(state.Nodes.Elements()) != 0 || state.Certnames.IsNull() || len(state.Certnames.Elements()) != 0 {
		t.Errorf("state = %+v", state)
	}
}

func TestDataSourcesFailHard(t *testing.T) {
	for _, tc := range []struct {
		name   string
		ds     func() datasource.DataSource
		status int
		body   string
		values map[string]tftypes.Value
		want   string
	}{
		{"nodes 502", NewNodesDataSource, http.StatusBadGateway, "bad gateway", nil, "Failed to query PuppetDB nodes"},
		{"nodes malformed", NewNodesDataSource, http.StatusOK, "[", nil, "Failed to query PuppetDB nodes"},
		{"facts 500", NewFactsDataSource, http.StatusInternalServerError, "boom", factsInput("os"), "Failed to query PuppetDB facts"},
		{"facts malformed", NewFactsDataSource, http.StatusOK, "{]", factsInput("os"), "Failed to query PuppetDB facts"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := newTestClient(t, tc.status, tc.body)
			resp := readDataSource(t, tc.ds(), c, tc.values)
			if !resp.Diagnostics.HasError() || resp.Diagnostics.Errors()[0].Summary() != tc.want {
				t.Fatalf("diagnostics = %v", resp.Diagnostics)
			}
			if !resp.State.Raw.IsNull() {
				t.Error("state written despite error")
			}
		})
	}
}

func TestDataSourceUnconfigured(t *testing.T) {
	for _, ds := range []datasource.DataSource{NewNodesDataSource(), NewFactsDataSource()} {
		resp := readDataSource(t, ds, nil, factsInput("os"))
		if !resp.Diagnostics.HasError() || resp.Diagnostics.Errors()[0].Summary() != "Provider not configured" {
			t.Errorf("diagnostics = %v", resp.Diagnostics)
		}
	}
}

func factsInput(names ...string) map[string]tftypes.Value {
	elems := make([]tftypes.Value, 0, len(names))
	for _, n := range names {
		elems = append(elems, tftypes.NewValue(tftypes.String, n))
	}
	return map[string]tftypes.Value{"names": tftypes.NewValue(tftypes.List{ElementType: tftypes.String}, elems)}
}

func TestFactsDataSourceRead(t *testing.T) {
	c, got := newTestClient(t, http.StatusOK, `[
	 {"certname":"a.example","name":"networking","value":{"ip":"10.0.0.1","interfaces":{"eth0":{"mtu":1500}}}},
	 {"certname":"a.example","name":"os","value":{"family":"RedHat","release":{"major":"9"}}},
	 {"certname":"b.example","name":"os","value":{"family":"Debian"}}
	]`)
	in := factsInput("networking", "os")
	in["query"] = tftypes.NewValue(tftypes.String, `["~","certname","example$"]`)
	resp := readDataSource(t, NewFactsDataSource(), c, in)
	if resp.Diagnostics.HasError() {
		t.Fatal(resp.Diagnostics)
	}
	if got.query != `["and",["~","certname","example$"],["in","name",["array",["networking","os"]]]]` {
		t.Errorf("query = %s", got.query)
	}
	var state factsDataSourceModel
	resp.Diagnostics.Append(resp.State.Get(context.Background(), &state)...)
	var facts map[string]map[string]string
	resp.Diagnostics.Append(state.Facts.ElementsAs(context.Background(), &facts, false)...)
	if resp.Diagnostics.HasError() {
		t.Fatal(resp.Diagnostics)
	}
	if len(facts) != 2 || len(facts["a.example"]) != 2 || len(facts["b.example"]) != 1 {
		t.Fatalf("facts = %v", facts)
	}
	var osFact struct {
		Family  string            `json:"family"`
		Release map[string]string `json:"release"`
	}
	if err := json.Unmarshal([]byte(facts["a.example"]["os"]), &osFact); err != nil || osFact.Family != "RedHat" || osFact.Release["major"] != "9" {
		t.Errorf("os = %s (%v)", facts["a.example"]["os"], err)
	}
	if facts["a.example"]["networking"] != `{"interfaces":{"eth0":{"mtu":1500}},"ip":"10.0.0.1"}` {
		t.Errorf("networking = %s", facts["a.example"]["networking"])
	}
}

func TestFactsSchema(t *testing.T) {
	ctx := context.Background()
	sresp := &datasource.SchemaResponse{}
	NewFactsDataSource().Schema(ctx, datasource.SchemaRequest{}, sresp)
	names, ok := sresp.Schema.Attributes["names"].(schema.ListAttribute)
	if !ok || !names.IsRequired() || len(names.Validators) != 2 {
		t.Errorf("names = %+v", sresp.Schema.Attributes["names"])
	}
	if sresp.Schema.Attributes["query"].IsRequired() || !sresp.Schema.Attributes["facts"].IsComputed() {
		t.Error("query must be optional and facts computed")
	}
}

func TestNonEmptyStringValidator(t *testing.T) {
	for _, tc := range []struct {
		v    types.String
		fail bool
	}{
		{types.StringValue("os"), false},
		{types.StringValue(""), true},
		{types.StringNull(), false},
		{types.StringUnknown(), false},
	} {
		resp := &validator.StringResponse{}
		nonEmptyString{}.ValidateString(context.Background(), validator.StringRequest{ConfigValue: tc.v}, resp)
		if resp.Diagnostics.HasError() != tc.fail {
			t.Errorf("%v: diagnostics = %v", tc.v, resp.Diagnostics)
		}
	}
}
