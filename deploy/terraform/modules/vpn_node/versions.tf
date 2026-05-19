terraform {
  # Modules must independently declare the source for any non-hashicorp
  # provider they use. Without this, references like `digitalocean_droplet`
  # get rewritten to the default `hashicorp/digitalocean` namespace, which
  # doesn't exist. Version pinning stays on the root config (environments/
  # prod/versions.tf); the module only declares the source mapping.
  required_providers {
    digitalocean = {
      source = "digitalocean/digitalocean"
    }
  }
}
