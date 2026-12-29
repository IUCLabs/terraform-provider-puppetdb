package provider

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var _ datasource.DataSourceWithConfigure = &nodesDataSource{}

type nodesDataSource struct {
	client *Client
}

type nodesDataSourceModel struct {
	Query     types.String `tfsdk:"query"`
	Nodes     types.List   `tfsdk:"nodes"`
	Certnames types.List   `tfsdk:"certnames"`
}

var nodeAttrTypes = map[string]attr.Type{
	"certname":             types.StringType,
	"report_timestamp":     types.StringType,
	"facts_timestamp":      types.StringType,
	"catalog_environment":  types.StringType,
	"latest_report_status": types.StringType,
	"deactivated":          types.StringType,
	"expired":              types.StringType,
}

// NewNodesDataSource returns the puppetdb_nodes data source.
func NewNodesDataSource() datasource.DataSource {
	return &nodesDataSource{}
}

func (d *nodesDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_nodes"
}

func (d *nodesDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	nullable := func(desc string) schema.StringAttribute {
		return schema.StringAttribute{Description: desc, Computed: true}
	}
	resp.Schema = schema.Schema{
		Description: "Nodes from `/pdb/query/v4/nodes`, sorted by certname. Any non-200 response or undecodable body fails the read. " + completenessNote + "`length(self.certnames) > 0`.",
		Attributes: map[string]schema.Attribute{
			"query": schema.StringAttribute{
				Description: "PuppetDB AST query as a JSON string, e.g. `jsonencode([\"=\", \"catalog_environment\", \"production\"])`. Must be a filter predicate: top-level `extract`, `from`, `group_by`, `order_by`, `limit` and `offset` are rejected. Omit to return every active node.",
				Optional:    true,
			},
			"nodes": schema.ListNestedAttribute{
				Description: "Matching nodes, sorted by certname.",
				Computed:    true,
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"certname":             nullable("Node certname."),
						"report_timestamp":     nullable("Time of the last completed report, or null."),
						"facts_timestamp":      nullable("Time the last fact set was received, or null."),
						"catalog_environment":  nullable("Environment of the last catalog, or null."),
						"latest_report_status": nullable("Status of the latest report (`changed`, `unchanged`, `failed`), or null."),
						"deactivated":          nullable("Time the node was deactivated, or null."),
						"expired":              nullable("Time the node expired, or null."),
					},
				},
			},
			"certnames": schema.ListAttribute{
				Description: "Certnames of the matching nodes, sorted.",
				Computed:    true,
				ElementType: types.StringType,
			},
		},
	}
}

func (d *nodesDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.client = configureClient(req, resp)
}

func (d *nodesDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var state nodesDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if d.client == nil {
		resp.Diagnostics.AddError("Provider not configured", "The puppetdb provider has no client; check the provider configuration.")
		return
	}

	nodes, err := d.client.Nodes(ctx, state.Query.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Failed to query PuppetDB nodes", err.Error())
		return
	}

	nodeType := types.ObjectType{AttrTypes: nodeAttrTypes}
	objs := make([]attr.Value, 0, len(nodes))
	names := make([]attr.Value, 0, len(nodes))
	for _, n := range nodes {
		obj, diags := types.ObjectValue(nodeAttrTypes, map[string]attr.Value{
			"certname":             types.StringValue(n.Certname),
			"report_timestamp":     types.StringPointerValue(n.ReportTimestamp),
			"facts_timestamp":      types.StringPointerValue(n.FactsTimestamp),
			"catalog_environment":  types.StringPointerValue(n.CatalogEnvironment),
			"latest_report_status": types.StringPointerValue(n.LatestReportStatus),
			"deactivated":          types.StringPointerValue(n.Deactivated),
			"expired":              types.StringPointerValue(n.Expired),
		})
		resp.Diagnostics.Append(diags...)
		objs = append(objs, obj)
		names = append(names, types.StringValue(n.Certname))
	}
	if resp.Diagnostics.HasError() {
		return
	}

	var diags diag.Diagnostics
	state.Nodes, diags = types.ListValue(nodeType, objs)
	resp.Diagnostics.Append(diags...)
	state.Certnames, diags = types.ListValue(types.StringType, names)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func configureClient(req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) *Client {
	if req.ProviderData == nil {
		return nil
	}
	client, ok := req.ProviderData.(*Client)
	if !ok {
		resp.Diagnostics.AddError("Unexpected provider data type", fmt.Sprintf("got %T", req.ProviderData))
		return nil
	}
	return client
}
