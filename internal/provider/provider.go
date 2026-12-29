package provider

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const (
	envURL         = "PUPPETDB_URL"
	envToken       = "PUPPETDB_TOKEN"
	envCAFile      = "PUPPETDB_CA_FILE"
	defaultTimeout = 60 * time.Second
)

var _ provider.Provider = &puppetdbProvider{}

type puppetdbProvider struct {
	version string
}

type puppetdbProviderModel struct {
	URL     types.String `tfsdk:"url"`
	CAFile  types.String `tfsdk:"ca_file"`
	Token   types.String `tfsdk:"token"`
	Timeout types.String `tfsdk:"timeout"`
}

// New returns the provider constructor.
func New(version string) func() provider.Provider {
	return func() provider.Provider {
		return &puppetdbProvider{version: version}
	}
}

func (p *puppetdbProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "puppetdb"
	resp.Version = p.version
}

func (p *puppetdbProvider) Schema(_ context.Context, _ provider.SchemaRequest, resp *provider.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Read nodes and facts from the PuppetDB v4 query API. Every request is a GET; the provider never writes to PuppetDB.",
		Attributes: map[string]schema.Attribute{
			"url": schema.StringAttribute{
				Description: "PuppetDB base URL, e.g. `https://puppetdb.example.com:8081`, without the `/pdb/query/v4` suffix. Defaults to the `" + envURL + "` environment variable; one of the two is required.",
				Optional:    true,
			},
			"ca_file": schema.StringAttribute{
				Description: "Path to a PEM CA bundle trusted in addition to the system roots. Defaults to the `" + envCAFile + "` environment variable.",
				Optional:    true,
			},
			"token": schema.StringAttribute{
				Description: "Token sent in the `X-Authentication` header. Defaults to the `" + envToken + "` environment variable; unset sends no header.",
				Optional:    true,
				Sensitive:   true,
			},
			"timeout": schema.StringAttribute{
				Description: "Per-request timeout as a Go duration, e.g. `30s` or `2m`. Defaults to `" + defaultTimeout.String() + "`.",
				Optional:    true,
			},
		},
	}
}

func (p *puppetdbProvider) Configure(ctx context.Context, req provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	var config puppetdbProviderModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if config.URL.IsUnknown() || config.CAFile.IsUnknown() || config.Token.IsUnknown() || config.Timeout.IsUnknown() {
		resp.Diagnostics.AddWarning("Provider configuration unknown",
			"A provider attribute is not known until apply; the PuppetDB client is not configured yet.")
		return
	}

	rawURL := orEnv(config.URL, envURL)
	caFile := orEnv(config.CAFile, envCAFile)
	token := strings.TrimSpace(orEnv(config.Token, envToken))

	client := &Client{Token: token}
	if rawURL == "" {
		resp.Diagnostics.AddAttributeError(path.Root("url"), "Missing PuppetDB URL",
			"Set url in the provider block or the "+envURL+" environment variable.")
	} else if u, err := parseBaseURL(rawURL); err != nil {
		resp.Diagnostics.AddAttributeError(path.Root("url"), "Invalid PuppetDB URL", err.Error())
	} else {
		client.BaseURL = u
	}

	timeout := defaultTimeout
	if v := config.Timeout.ValueString(); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			resp.Diagnostics.AddAttributeError(path.Root("timeout"), "Invalid timeout",
				fmt.Sprintf("timeout must be a positive Go duration such as 30s, got %q", v))
		} else {
			timeout = d
		}
	}
	if resp.Diagnostics.HasError() {
		return
	}

	httpClient, err := newHTTPClient(caFile, timeout)
	if err != nil {
		resp.Diagnostics.AddAttributeError(path.Root("ca_file"), "Invalid CA file", err.Error())
		return
	}
	client.HTTPClient = httpClient
	resp.DataSourceData = client
}

func orEnv(v types.String, env string) string {
	if s := v.ValueString(); s != "" {
		return s
	}
	return os.Getenv(env)
}

func (p *puppetdbProvider) Resources(_ context.Context) []func() resource.Resource {
	return nil
}

func (p *puppetdbProvider) DataSources(_ context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{
		NewNodesDataSource,
		NewFactsDataSource,
	}
}
