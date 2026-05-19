# Module inputs — no defaults; defaults live on the root env's
# variables.tf so the module is a pure pipe and environments stay the
# only place tunables get set.

variable "region" {
  type = string
}

variable "node_size" {
  type = string
}

variable "ssh_public_key" {
  type = string
}

variable "admin_ip" {
  type = string
}

variable "root_domain" {
  type = string
}

variable "node_domain" {
  type = string
}

variable "secret_path" {
  type      = string
  sensitive = true
}

variable "panel_path" {
  type      = string
  sensitive = true
}

variable "marzban_user" {
  type      = string
  sensitive = true
}

variable "marzban_pass" {
  type      = string
  sensitive = true
}

variable "alert_email" {
  type = string
}

variable "caddy_acme_staging" {
  type        = bool
  description = "Threaded through provision_node.sh as the literal \"true\"/\"false\"."
}
