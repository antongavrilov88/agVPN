output "node_ip" {
  value       = module.vpn_node.droplet_ip
  description = "Public IPv4 of the Droplet. Use this for SSH and for `make node-logs`."
}

output "node_domain" {
  value       = module.vpn_node.node_domain
  description = "FQDN that the DNS A record points at."
}

output "ssh_command" {
  value       = "ssh root@${module.vpn_node.droplet_ip}"
  description = "Convenience: copy-paste this to SSH in."
}
