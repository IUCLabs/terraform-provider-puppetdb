terraform {
  required_providers {
    puppetdb = {
      source = "IUCLabs/puppetdb"
    }
  }
}

provider "puppetdb" {
  url = "https://puppetdb.example.com:8081"
  # url defaults to the PUPPETDB_URL environment variable
  # token defaults to the PUPPETDB_TOKEN environment variable
}
