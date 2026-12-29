package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework-validators/listvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var _ datasource.DataSourceWithConfigure = &factsDataSource{}

type factsDataSource struct {
	client *Client
}

type factsDataSourceModel struct {
	Names types.List   `tfsdk:"names"`
	Query types.String `tfsdk:"query"`
	Facts types.Map    `tfsdk:"facts"`
}

var factsMapType = types.MapType{ElemType: types.StringType}

// NewFactsDataSource returns the puppetdb_facts data source.
func NewFactsDataSource() datasource.DataSource {
	return &factsDataSource{}
}

func (d *factsDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_facts"
}

func (d *factsDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Top-level facts from `/pdb/query/v4/facts`, keyed by certname then fact name. Values are JSON-encoded; decode them with `jsondecode`. Any non-200 response or undecodable body fails the read; a node appears only with the requested facts it has, and not at all if it has none of them. " + completenessNote + "`length(self.facts) > 0`.",
		Attributes: map[string]schema.Attribute{
			"names": schema.ListAttribute{
				Description: "Top-level fact names to fetch, e.g. `[\"networking\", \"os\"]`.",
				Required:    true,
				ElementType: types.StringType,
				Validators: []validator.List{
					listvalidator.SizeAtLeast(1),
					listvalidator.ValueStringsAre(nonEmptyString{}),
				},
			},
			"query": schema.StringAttribute{
				Description: "PuppetDB AST query as a JSON string, ANDed with `[\"in\", \"name\", [\"array\", names]]`, e.g. `jsonencode([\"=\", \"certname\", \"web1.example.com\"])`. Must be a filter predicate: top-level `extract`, `from`, `group_by`, `order_by`, `limit` and `offset` are rejected.",
				Optional:    true,
			},
			"facts": schema.MapAttribute{
				Description: "Map of certname to a map of fact name to the JSON-encoded fact value.",
				Computed:    true,
				ElementType: factsMapType,
			},
		},
	}
}

func (d *factsDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.client = configureClient(req, resp)
}

func (d *factsDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var state factsDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if d.client == nil {
		resp.Diagnostics.AddError("Provider not configured", "The puppetdb provider has no client; check the provider configuration.")
		return
	}

	var names []string
	resp.Diagnostics.Append(state.Names.ElementsAs(ctx, &names, false)...)
	if resp.Diagnostics.HasError() {
		return
	}

	facts, err := d.client.Facts(ctx, names, state.Query.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Failed to query PuppetDB facts", err.Error())
		return
	}

	nodes := make(map[string]attr.Value, len(facts))
	for certname, values := range facts {
		elems := make(map[string]attr.Value, len(values))
		for name, v := range values {
			elems[name] = types.StringValue(v)
		}
		m, diags := types.MapValue(types.StringType, elems)
		resp.Diagnostics.Append(diags...)
		nodes[certname] = m
	}
	if resp.Diagnostics.HasError() {
		return
	}
	m, diags := types.MapValue(factsMapType, nodes)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	state.Facts = m
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

type nonEmptyString struct{}

func (nonEmptyString) Description(context.Context) string { return "must not be empty" }

func (v nonEmptyString) MarkdownDescription(ctx context.Context) string { return v.Description(ctx) }

func (v nonEmptyString) ValidateString(ctx context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	if req.ConfigValue.ValueString() == "" {
		resp.Diagnostics.AddAttributeError(req.Path, "Empty fact name", v.Description(ctx))
	}
}
