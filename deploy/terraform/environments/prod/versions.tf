terraform {
  # Cross-variable references inside a `validation` block require 1.9.
  # Without that, the node_domain/root_domain consistency check has to
  # live in a separate dummy variable as a workaround — we want the
  # check on node_domain directly.
  required_version = ">= 1.9"

  required_providers {
    # The DO Terraform provider has churned on uptime + monitoring
    # resources in the last 12 months. Pinning `~> 2.40` so plans don't
    # break on a provider auto-update. Schema reference:
    # https://registry.terraform.io/providers/digitalocean/digitalocean/2.40.0/docs
    # If you bump this, re-verify the digitalocean_uptime_check and
    # digitalocean_uptime_alert attribute names in modules/vpn_node/main.tf.
    digitalocean = {
      source  = "digitalocean/digitalocean"
      version = "~> 2.40"
    }
  }

  # State lives in a DO Spaces bucket via the s3 backend (DO Spaces
  # speaks S3). The bucket `vpn-tf-state` must be created MANUALLY in
  # the DO control panel before `terraform init` — Terraform cannot
  # bootstrap its own backend.
  #
  # Terraform 1.6 rewrote the s3 backend to mirror the v5 AWS provider:
  #   - `endpoint = "..."` (string) → `endpoints = { s3 = "..." }` (map)
  #   - `force_path_style = true` → `use_path_style = true`
  #   - new mandatory skip_* flags for non-AWS endpoints
  # The old names are gone, not just deprecated. The required_version
  # pin above guarantees the new names are what we get.
  #
  # Credentials come from AWS_ACCESS_KEY_ID / AWS_SECRET_ACCESS_KEY env
  # vars (set to the DO Spaces key/secret). NOT declared as TF variables.
  backend "s3" {
    endpoints                   = { s3 = "https://fra1.digitaloceanspaces.com" }
    bucket                      = "vpn-tf-state"
    key                         = "prod/terraform.tfstate"
    region                      = "us-east-1"
    skip_credentials_validation = true
    skip_metadata_api_check     = true
    skip_region_validation      = true
    skip_requesting_account_id  = true
    skip_s3_checksum            = true
    use_path_style              = true
  }
}
