provider "digitalocean" {
  token = var.do_token
}

module "vpn_node" {
  source = "../../modules/vpn_node"

  region             = var.region
  node_size          = var.node_size
  ssh_public_key     = var.ssh_public_key
  admin_ip           = var.admin_ip
  root_domain        = var.root_domain
  node_domain        = var.node_domain
  secret_path        = var.secret_path
  panel_path         = var.panel_path
  marzban_user       = var.marzban_user
  marzban_pass       = var.marzban_pass
  alert_email        = var.alert_email
  caddy_acme_staging = var.caddy_acme_staging
}
