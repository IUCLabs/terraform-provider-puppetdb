# Terraform Provider PuppetDB

The puppetdb provider reads nodes and facts from the
[PuppetDB / OpenVoxDB v4 query API](https://github.com/OpenVoxProject/openvoxdb/tree/main/documentation/api/query/v4)
as Terraform data sources. Every request is a `GET`; the provider never writes
to PuppetDB. It works with Terraform and OpenTofu, against PuppetDB, OpenVoxDB
or a merging proxy such as [pdbmux](https://github.com/IUCLabs/pdbmux).

## Quick start

Prebuilt provider archives are on the [releases page](https://github.com/IUCLabs/terraform-provider-puppetdb/releases).

```hcl
terraform {
  required_providers {
    puppetdb = {
      source = "IUCLabs/puppetdb"
    }
  }
}

provider "puppetdb" {
  url = "https://puppetdb.example.com:8081"
}

data "puppetdb_facts" "all" {
  names = ["networking", "os"]
}

locals {
  ips = { for certname, facts in data.puppetdb_facts.all.facts : certname => jsondecode(facts.networking).ip }
}
```

| Attribute | Environment variable | Notes                                                                  |
|-----------|----------------------|------------------------------------------------------------------------|
| `url`     | `PUPPETDB_URL`       | Base URL, without `/pdb/query/v4`. Required from one or the other.    |
| `ca_file` | `PUPPETDB_CA_FILE`   | PEM CA bundle trusted in addition to the system roots.                 |
| `token`   | `PUPPETDB_TOKEN`     | Sent as `X-Authentication`; unset sends no header. Sensitive.          |
| `timeout` |                      | Per-request Go duration, default `1m0s`.                               |

The provider block wins over the environment.

## Data sources

- [`puppetdb_nodes`](docs/data-sources/nodes.md): nodes from `/pdb/query/v4/nodes`, with an optional AST query.
- [`puppetdb_facts`](docs/data-sources/facts.md): named top-level facts from `/pdb/query/v4/facts`, keyed by certname, values JSON-encoded for `jsondecode`.

Queries use the [AST query language](https://github.com/OpenVoxProject/openvoxdb/blob/main/documentation/api/query/v4/ast.markdown)
as a JSON string, usually built with `jsonencode`. They must be filter
predicates: `extract`, `from`, `group_by`, `order_by`, `limit` and `offset` at
the top level are rejected because they change the response shape.

Any non-200 response (redirects are not followed, so the token never leaves the
configured host), a body that is not a JSON array, or a record missing its key
fields fails the read.

When pointed at [pdbmux](https://github.com/IUCLabs/pdbmux), a merged response
carries `X-Backends: <contributed>/<configured>`, and pdbmux serves a partial
merge as `200` when some backends fail. The provider fails the read unless the
header is well-formed and `contributed == configured > 0`. A response without
the header is treated as plain PuppetDB and accepted.

An outage therefore never reads as a smaller estate, but an empty result is
still possible from a PuppetDB that is legitimately empty or freshly rebuilt.
A consumer that deletes resources when a node is absent should guard with a
postcondition:

```hcl
data "puppetdb_nodes" "all" {
  lifecycle {
    postcondition {
      condition     = length(self.certnames) > 0
      error_message = "PuppetDB returned no nodes."
    }
  }
}
```

## Requirements

- [Terraform](https://developer.hashicorp.com/terraform/downloads) >= 1.0 or [OpenTofu](https://opentofu.org) >= 1.6
- [Go](https://go.dev/doc/install) >= 1.26 (to build the provider)

## Building

```sh
make build       # or: go build
make test
make lint        # go vet + golangci-lint
make pre-commit
make docs        # regenerate docs/ from the schema and examples/
```

## Documentation

See [`docs/`](docs/index.md) for the provider reference, and
[`examples/`](examples/) for usage.

## License

[MIT](LICENSE)
