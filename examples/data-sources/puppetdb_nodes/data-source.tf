data "puppetdb_nodes" "production" {
  query = jsonencode(["=", "catalog_environment", "production"])
}

output "production_certnames" {
  value = data.puppetdb_nodes.production.certnames
}

output "failed_nodes" {
  value = [for n in data.puppetdb_nodes.production.nodes : n.certname if n.latest_report_status == "failed"]
}
