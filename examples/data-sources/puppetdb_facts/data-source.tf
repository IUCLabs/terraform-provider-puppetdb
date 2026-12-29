data "puppetdb_facts" "web" {
  names = ["networking", "os", "processors"]
  query = jsonencode(["~", "certname", "^web[0-9]+\\."])
}

locals {
  web = {
    for certname, facts in data.puppetdb_facts.web.facts : certname => {
      ip     = jsondecode(facts.networking).ip
      family = jsondecode(facts.os).family
      cpus   = try(jsondecode(facts.processors).count, null)
    }
  }
}
