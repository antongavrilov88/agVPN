###############################################################################
# 1. SSH key
###############################################################################
resource "digitalocean_ssh_key" "node" {
  name       = "vpn-node-key"
  public_key = var.ssh_public_key

  lifecycle {
    # Public-key rotation should not force a Droplet replacement. Trade:
    # changes to ssh_public_key in tfvars won't be pushed to DO — rotate
    # via the DO web UI when actually needed.
    ignore_changes = [public_key]
  }
}

###############################################################################
# 2. Droplet
#
# user_data runs ONCE on first boot. Changing the rendered script on an
# existing Droplet does NOT re-run it — to apply a script or template
# change you must replace the Droplet:
#
#     terraform apply -replace='module.vpn_node.digitalocean_droplet.node'
#
# (`make tf-replace-node` is the convenience wrapper.)
###############################################################################
resource "digitalocean_droplet" "node" {
  name     = "vpn-node-${var.region}"
  image    = "ubuntu-24-04-x64"
  size     = var.node_size
  region   = var.region
  ssh_keys = [digitalocean_ssh_key.node.fingerprint]
  tags     = ["vpn-node"]

  # path.module = .../deploy/terraform/modules/vpn_node — three levels up
  # to reach deploy/, then into scripts/. NOT two — that would resolve
  # to a non-existent deploy/terraform/scripts/.
  user_data = templatefile("${path.module}/../../../scripts/provision_node.sh", {
    NODE_DOMAIN        = var.node_domain
    SECRET_PATH        = var.secret_path
    PANEL_PATH         = var.panel_path
    MARZBAN_USER       = var.marzban_user
    MARZBAN_PASS       = var.marzban_pass
    CADDY_ACME_STAGING = var.caddy_acme_staging ? "true" : "false"
  })
}

###############################################################################
# 3. Firewall
###############################################################################
resource "digitalocean_firewall" "node" {
  name        = "vpn-node-fw"
  droplet_ids = [digitalocean_droplet.node.id]

  inbound_rule {
    protocol         = "tcp"
    port_range       = "22"
    source_addresses = [var.admin_ip]
  }

  # ACME HTTP-01 challenge needs world reachability on :80.
  inbound_rule {
    protocol         = "tcp"
    port_range       = "80"
    source_addresses = ["0.0.0.0/0", "::/0"]
  }

  # HTTPS — fake site + XHTTP VPN traffic.
  inbound_rule {
    protocol         = "tcp"
    port_range       = "443"
    source_addresses = ["0.0.0.0/0", "::/0"]
  }

  # Marzban API — admin-only for now. Narrow to a control-plane IP once
  # that host has a stable address.
  inbound_rule {
    protocol         = "tcp"
    port_range       = "8000"
    source_addresses = [var.admin_ip]
  }

  outbound_rule {
    protocol              = "tcp"
    port_range            = "1-65535"
    destination_addresses = ["0.0.0.0/0", "::/0"]
  }
  outbound_rule {
    protocol              = "udp"
    port_range            = "1-65535"
    destination_addresses = ["0.0.0.0/0", "::/0"]
  }
  outbound_rule {
    protocol              = "icmp"
    destination_addresses = ["0.0.0.0/0", "::/0"]
  }
}

###############################################################################
# 4. DNS A record
###############################################################################
locals {
  # Strip the trailing .${var.root_domain} to get just the subdomain
  # part DO wants. The validation on var.node_domain in the root env
  # variables.tf guarantees node_domain actually ends with .root_domain
  # — without that check this replace() silently produces the wrong
  # record name.
  subdomain = replace(var.node_domain, ".${var.root_domain}", "")
}

resource "digitalocean_record" "node" {
  domain = var.root_domain
  type   = "A"
  name   = local.subdomain
  value  = digitalocean_droplet.node.ipv4_address
  ttl    = 300 # 5 min — short so cutovers (tf-replace-node) propagate fast.
}

###############################################################################
# 5. Uptime monitor + alert
#
# Schema as of digitalocean provider 2.40. If you bump the provider pin
# in versions.tf, re-check the attribute names against
# https://registry.terraform.io/providers/digitalocean/digitalocean/latest/docs/resources/uptime_check
# — they've changed twice in the last 12 months.
###############################################################################
resource "digitalocean_uptime_check" "node" {
  name    = "vpn-node-https"
  target  = "https://${var.node_domain}/"
  type    = "https"
  regions = ["eu_west"]
}

resource "digitalocean_uptime_alert" "node_down" {
  name     = "vpn-node-down"
  check_id = digitalocean_uptime_check.node.id
  type     = "down"

  # For type=down, `threshold` is interpreted as the number of regions
  # reporting "down" and `comparison` MUST be "greater_than" — the only
  # other allowed value (`less_than`) creates a trap with single-region
  # checks. With one region (`["eu_west"]`), `threshold=1, less_than`
  # would NEVER fire (regions-down < 1 is false when the one region is
  # actually down). The intent here is "fire when ANY region reports
  # down", which is `threshold = 0, greater_than`.
  threshold  = 0
  comparison = "greater_than"
  period     = "2m"

  notifications {
    email = [var.alert_email]
  }
}
