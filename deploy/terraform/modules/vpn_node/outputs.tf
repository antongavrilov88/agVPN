output "droplet_ip" {
  value       = digitalocean_droplet.node.ipv4_address
  description = "Public IPv4 of the Droplet."
}

output "droplet_id" {
  value       = digitalocean_droplet.node.id
  description = "Droplet ID — useful for targeted destroy/replace operations."
}

output "node_domain" {
  value       = var.node_domain
  description = "Pass-through so the root env doesn't need to also import var.node_domain for outputs."
}
