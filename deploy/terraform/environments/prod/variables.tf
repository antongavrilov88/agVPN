variable "do_token" {
  type        = string
  sensitive   = true
  description = "DigitalOcean API token with droplets/domains/firewalls/ssh_keys/monitoring write scope."
}

variable "ssh_public_key" {
  type        = string
  description = "OpenSSH public-key string. Sourced from your local id_ed25519.pub or equivalent."
}

variable "admin_ip" {
  type        = string
  description = "Your IP in CIDR form for SSH and Marzban panel access, e.g. 1.2.3.4/32."
}

variable "region" {
  type        = string
  default     = "fra1"
  description = "DO region slug for the Droplet."
}

variable "node_size" {
  type        = string
  default     = "s-1vcpu-1gb"
  description = "DO Droplet size slug. s-1vcpu-1gb is enough for a single-node deploy."
}

variable "root_domain" {
  type        = string
  description = "Root domain managed in DO DNS, e.g. example.com. Nameservers must already point at DO."
}

variable "node_domain" {
  type        = string
  description = "FQDN for this VPN node, e.g. node1.vpn.example.com. Must end with .<root_domain>."

  # Cross-variable validation (referencing var.root_domain from inside
  # var.node_domain's validation block) was introduced in Terraform 1.9.
  # Without this check, the locals.subdomain `replace()` trick in the
  # vpn_node module silently produces a wrong subdomain when
  # node_domain doesn't end with .root_domain.
  validation {
    condition     = endswith(var.node_domain, ".${var.root_domain}")
    error_message = "node_domain must end with .${var.root_domain}."
  }
}

variable "secret_path" {
  type        = string
  sensitive   = true
  description = "32-char URL-safe slug for the XHTTP inbound path. Store in a password manager — recoverable from state only via decryption."
}

variable "panel_path" {
  type        = string
  sensitive   = true
  description = "32-char URL-safe slug for the Marzban panel path. Same secrecy expectations as secret_path."
}

variable "marzban_user" {
  type        = string
  sensitive   = true
  description = "Initial Marzban admin username. Rotate via the panel after first deploy."
}

variable "marzban_pass" {
  type        = string
  sensitive   = true
  description = "Initial Marzban admin password. Rotate via the panel after first deploy."
}

variable "alert_email" {
  type        = string
  description = "Email for the DO uptime alert when the node goes down."
}

# Let's Encrypt staging CA — default ON for iterative deploys.
# LE prod limit is 5 certs per registered domain per week. Three failed
# Droplet-replace cycles during iteration can exhaust it. Staging issues
# unlimited untrusted certs that still prove the ACME wiring works.
# Flip to false ONLY after a green staging run.
variable "caddy_acme_staging" {
  type        = bool
  default     = true
  description = "true = LE staging CA (unlimited, untrusted). false = prod CA (rate-limited, trusted)."
}
