# Step 8B — Terraform IaC + first real deploy

> Paste this as the seed message in a fresh thread. It produces Terraform
> configuration, a deploy runbook, and walks the existing
> `docs/TRANSPORT_VERIFY.md` checklist against a real DigitalOcean Droplet.
>
> This step depends on the `chore/step-8b-prep` PR being merged first — that
> PR removes `${VAR:?}` guards from `provision_node.sh` (incompatible with
> Terraform's `templatefile()`) and documents the heredoc quoting convention.
> If the PR is not yet merged, your first `terraform plan` will fail with
> *"Invalid template interpolation value"* — merge `chore/step-8b-prep` and
> retry.

---

**Context:** Go VPN service monorepo, `main` is at the commit produced by
the `chore/step-8b-prep` merge (Step 8A configs + templatefile-compatible
provisioning script). Step 8B provisions real DigitalOcean infrastructure
and walks the acceptance checklist in `docs/TRANSPORT_VERIFY.md` against a
live node.

**Read first:**

- `AGENTS.md` — Step 8A "Key design notes" block describes what the node
  expects (env vars, ports, paths).
- `docs/TRANSPORT_VERIFY.md` — the acceptance criteria. Step 8 (real client
  through the tunnel) is the only real proof.
- `deploy/scripts/provision_node.sh` — what Terraform will feed into
  `user_data`. The header comment block documents the five templatefile
  variables and the `<<EOF` vs `<<'EOF'` quoting convention. **Do not
  reintroduce `${VAR:?}` guards** — they break templatefile().

**Scope:** Terraform files, a small script edit to support a staging-cert
toggle, a Makefile, and a deploy runbook. **No Go code changes** —
[internal/transport/marzban_types.go](../../internal/transport/marzban_types.go)
already has `marzbanInboundVLESS = "VLESS_XHTTP_INBOUND"` from Step 8A.

---

## Part A — Directory layout

```
deploy/terraform/
├── versions.tf
├── variables.tf
├── outputs.tf
├── modules/
│   └── vpn_node/
│       ├── main.tf
│       ├── variables.tf
│       └── outputs.tf
└── environments/
    └── prod/
        ├── main.tf
        ├── terraform.tfvars.example
        └── .gitignore         # *.tfvars, .terraform/, *.tfstate*, .terraform.lock.hcl
```

`versions.tf` pins providers and configures the DO Spaces S3 backend:

```hcl
terraform {
  required_version = ">= 1.9"

  required_providers {
    # DO Terraform provider has churned on uptime + monitoring resources in
    # the last 12 months. Pin a version and verify the resource schema
    # against
    # https://registry.terraform.io/providers/digitalocean/digitalocean/latest/docs
    # before writing main.tf.
    digitalocean = {
      source  = "digitalocean/digitalocean"
      version = "~> 2.40"
    }
  }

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
    # Terraform 1.6 rewrote the s3 backend to mirror the v5 AWS provider:
    # `force_path_style` was renamed `use_path_style`, the singular
    # `endpoint` became the `endpoints` map, and several `skip_*` flags
    # became mandatory for non-AWS S3 endpoints like DO Spaces. We pin
    # required_version >= 1.9 below so the new names are the only ones
    # that work — the old names are gone, not just deprecated.
    use_path_style              = true
  }
}
```

Backend credentials come from `AWS_ACCESS_KEY_ID` / `AWS_SECRET_ACCESS_KEY`
env vars set to your DO Spaces key/secret. **Export them once in your
shell** before any `make tf-*` command — every Terraform subcommand
(plan, apply, destroy, …) talks to the backend, not just `init`. The
`vpn-tf-state` Space must be created manually before `terraform init` —
Terraform cannot bootstrap its own backend.

---

## Part B — Variables (`deploy/terraform/environments/prod/variables.tf`)

> Location note: the root config Terraform actually loads is the
> environments/prod/ directory — that's where `terraform init/plan/apply`
> runs. Files at `deploy/terraform/` (root of the tree) would be ignored.
> Versions.tf, variables.tf, main.tf, outputs.tf, terraform.tfvars.example,
> and .gitignore all live in `environments/prod/`. The module lives at
> `modules/vpn_node/` and gets its own short `versions.tf` declaring the
> DO provider source (without that, references like `digitalocean_droplet`
> inside the module resolve to the non-existent `hashicorp/digitalocean`
> namespace).
>
> Also: HCL does NOT accept `;` as an argument separator inside a block.
> Multi-attribute variables must use multiple lines, one attribute each.
> The one-line `variable "x" { type = string }` form is fine; the
> two-attribute `variable "x" { type = string; sensitive = true }` form
> is a parse error. Use:
>
>     variable "x" {
>       type      = string
>       sensitive = true
>     }

```hcl
variable "do_token" {
  type      = string
  sensitive = true
}
variable "ssh_public_key" { type = string }
variable "admin_ip" {
  type        = string
  description = "Your IP for SSH / panel access, e.g. 1.2.3.4/32"
}
variable "region"    { type = string }
variable "node_size" { type = string }

# DO Spaces backend creds (AWS_ACCESS_KEY_ID / AWS_SECRET_ACCESS_KEY) are
# read from the shell env by the s3 backend itself; they are deliberately
# NOT declared as Terraform variables. Putting them in variables.tf would
# imply they flow through HCL, which they don't.

variable "root_domain" {
  type        = string
  description = "Root domain managed in DO DNS, e.g. example.com"
}

# Cross-variable references inside a `validation` block require Terraform
# 1.9+ — that's the only reason `versions.tf` pins `>= 1.9`. Without this
# guard the locals.subdomain replace() trick silently produces a wrong DNS
# record when node_domain doesn't end with .root_domain.
variable "node_domain" {
  type        = string
  description = "FQDN for the VPN node, e.g. node1.vpn.example.com"

  validation {
    condition     = endswith(var.node_domain, ".${var.root_domain}")
    error_message = "node_domain must end with .${var.root_domain}"
  }
}

variable "secret_path"  { type = string; sensitive = true; description = "32-char URL-safe slug for XHTTP inbound" }
variable "panel_path"   { type = string; sensitive = true; description = "32-char URL-safe slug for Marzban panel" }
variable "marzban_user" { type = string; sensitive = true }
variable "marzban_pass" { type = string; sensitive = true }
variable "alert_email"  { type = string }

# Let's Encrypt staging CA — use during iterative deploy.
# Prod LE limit is 5 certs / registered domain / week. Three failed
# Droplet-replace cycles can exhaust it; staging issues unlimited
# untrusted certs that prove the ACME wiring works.
variable "caddy_acme_staging" {
  type        = bool
  default     = true
  description = "true = LE staging CA (unlimited, untrusted). false = prod CA (rate-limited, trusted). Flip to false only after a successful staging run."
}
```

---

## Part C — Script edit: add `CADDY_ACME_STAGING` handling

Add a sixth placeholder to `deploy/scripts/provision_node.sh` so the staging
toggle threads through to the Caddyfile. **Pattern matters:** keep the
script as pure bash (passes `bash -n`), use a bash conditional driven by a
templatefile-substituted literal.

> **The header comment block must `$$`-escape every `${...}` reference**
> that isn't a real placeholder we want Terraform to substitute. The whole
> script is parsed by `templatefile()` as one template — comments
> included. A bare `${VAR:?}` in a comment triggers a parse error on the
> `:?` even though it's just documentation. A bare `${...}` (with literal
> dots) also errors. Even valid placeholder references like
> `${NODE_DOMAIN}` will get substituted inside the comment if you don't
> escape — usually harmless but cosmetically clobbers the docstring.
> Rule: in the doc comment block, write `$${NODE_DOMAIN}`, `$${VAR:?}`,
> `$${...}` etc. — that emits a literal `${...}` in the rendered script.

Update the header comment block to list the new placeholder:

```bash
#   CADDY_ACME_STAGING — "true" or "false" literal (Terraform substitutes
#                        the bool). Controls whether the rendered Caddyfile
#                        prepends an acme_ca staging override.
```

Then before the Caddyfile heredoc, capture the templated literal:

```bash
# Terraform substitutes the literal "true" or "false" here at template
# time. Bash compares as a string.
CADDY_ACME_STAGING="${CADDY_ACME_STAGING}"

# Conditionally write the LE-staging global block FIRST (Caddyfile order
# matters: global config must precede site blocks). Default Caddy behaviour
# (prod CA) requires no global block, so the false branch writes nothing.
if [ "$CADDY_ACME_STAGING" = "true" ]; then
    cat > /etc/caddy/Caddyfile <<'STAGING_BLOCK'
{
    acme_ca https://acme-staging-v02.api.letsencrypt.org/directory
}
STAGING_BLOCK
else
    : > /etc/caddy/Caddyfile
fi
```

Then change the existing Caddyfile heredoc from `cat >` to `cat >>` (append
mode) so the site block joins the (possibly empty) staging-block prelude.
**Keep the existing heredoc whole** — the Step 8A block contains BOTH the
`${NODE_DOMAIN} { ... }` site definition AND the `http://${NODE_DOMAIN} {
redir https://{host}{uri} permanent }` block at the bottom. Losing the
http block breaks the ACME HTTP-01 challenge (Caddy needs to answer on
:80 for renewals). The only diff vs Step 8A is the redirection operator:

```bash
cat >> /etc/caddy/Caddyfile <<EOF
${NODE_DOMAIN} {
    # ...site block unchanged from Step 8A...
}

http://${NODE_DOMAIN} {
    redir https://{host}{uri} permanent
}
EOF
```

**Verify the edit with `bash -n deploy/scripts/provision_node.sh`** before
running `terraform plan` — a bash syntax error here surfaces inside
`templatefile()` as a confusing "rendered output" rather than a parse error.

---

## Part D — VPN Node module (`deploy/terraform/modules/vpn_node/main.tf`)

Resources in order:

### 1. SSH key
```hcl
resource "digitalocean_ssh_key" "node" {
  name       = "vpn-node-key"
  public_key = var.ssh_public_key

  lifecycle {
    # Public-key rotation should not force Droplet replacement.
    ignore_changes = [public_key]
  }
}
```

### 2. Droplet
```hcl
resource "digitalocean_droplet" "node" {
  name     = "vpn-node-${var.region}"
  image    = "ubuntu-24-04-x64"
  size     = var.node_size
  region   = var.region
  ssh_keys = [digitalocean_ssh_key.node.fingerprint]

  user_data = templatefile("${path.module}/../../scripts/provision_node.sh", {
    NODE_DOMAIN        = var.node_domain
    SECRET_PATH        = var.secret_path
    PANEL_PATH         = var.panel_path
    MARZBAN_USER       = var.marzban_user
    MARZBAN_PASS       = var.marzban_pass
    CADDY_ACME_STAGING = var.caddy_acme_staging ? "true" : "false"
  })

  tags = ["vpn-node"]
}
```

**Critical:** `user_data` runs ONCE on first boot. Changing `user_data`
on an existing Droplet does NOT re-run it. To re-provision after a script
or config change, replace the Droplet:

```bash
terraform apply -replace='module.vpn_node.digitalocean_droplet.node'
```

(`terraform taint` was deprecated in 1.4; the `-replace` flag is the
modern equivalent and survives future Terraform releases.)

### 3. Firewall
```hcl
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
  # Marzban API — admin only for now. Once the control-plane host has a
  # known IP, narrow source_addresses to just that one.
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
```

### 4. DNS A record
```hcl
locals {
  # Strip the trailing .${var.root_domain} to get the subdomain part DO
  # wants. Variable-level validation in variables.tf ensures node_domain
  # actually ends with .root_domain — without that check this trick fails
  # silently and the DNS record points to the wrong name.
  subdomain = replace(var.node_domain, ".${var.root_domain}", "")
}

resource "digitalocean_record" "node" {
  domain = var.root_domain
  type   = "A"
  name   = local.subdomain
  value  = digitalocean_droplet.node.ipv4_address
  ttl    = 300  # 5 min — short so cutovers propagate fast.
}
```

### 5. Uptime monitor + alert
```hcl
# Schema verified against digitalocean provider 2.40. If you pinned a
# different version, check
# https://registry.terraform.io/providers/digitalocean/digitalocean/latest/docs/resources/uptime_check
# — attribute names have changed twice in the last 12 months.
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

  # type=down: threshold = number of regions reporting down, comparison
  # MUST be "greater_than". Setting `threshold=1, less_than` with a
  # single-region check (regions=["eu_west"]) NEVER fires — when the
  # one region is down, regions-down=1 which is not < 1. Intent here
  # is "fire when ANY region reports down" → threshold=0 greater_than.
  threshold  = 0
  comparison = "greater_than"

  # period format is "2m" / "3m" / "5m" / "10m" / "15m" / "30m" / "1h"
  # (provider-side enum), NOT the API's "TWO_MINUTES" form.
  period = "2m"

  notifications {
    email = [var.alert_email]
  }
}
```

### Module variables / outputs

`modules/vpn_node/variables.tf` declares every input the module consumes
(same shape as the root variables, no defaults — defaults belong to the
root). The module also needs its own short `versions.tf` declaring the
provider source:

```hcl
terraform {
  required_providers {
    digitalocean = { source = "digitalocean/digitalocean" }
  }
}
```

Without this, references like `digitalocean_droplet` inside the module
resolve to the non-existent `hashicorp/digitalocean` namespace and
`terraform init` fails. Version pinning stays on the root env's
`versions.tf` — the module only declares the source mapping.

`modules/vpn_node/outputs.tf`:

```hcl
output "droplet_ip"  { value = digitalocean_droplet.node.ipv4_address }
output "droplet_id"  { value = digitalocean_droplet.node.id }
output "node_domain" { value = var.node_domain }
```

---

## Part E — Production environment (`deploy/terraform/environments/prod/main.tf`)

```hcl
provider "digitalocean" {
  token = var.do_token
}

module "vpn_node" {
  source             = "../../modules/vpn_node"
  region             = var.region
  node_size          = var.node_size
  ssh_public_key     = var.ssh_public_key
  admin_ip           = var.admin_ip
  node_domain        = var.node_domain
  root_domain        = var.root_domain
  secret_path        = var.secret_path
  panel_path         = var.panel_path
  marzban_user       = var.marzban_user
  marzban_pass       = var.marzban_pass
  alert_email        = var.alert_email
  caddy_acme_staging = var.caddy_acme_staging
}

output "node_ip"     { value = module.vpn_node.droplet_ip }
output "node_domain" { value = module.vpn_node.node_domain }
output "ssh_command" { value = "ssh root@${module.vpn_node.droplet_ip}" }
```

`terraform.tfvars.example` — every variable with placeholder value and a
one-line comment. Mark sensitive ones explicitly so reviewers don't paste
real values into PRs. `.gitignore` in the `prod/` dir must include
`*.tfvars`, `.terraform/`, `*.tfstate*`, `.terraform.lock.hcl`.

---

## Part F — Makefile additions (root `Makefile`)

```makefile
TF_DIR = deploy/terraform/environments/prod

# All tf-* recipes read AWS_ACCESS_KEY_ID / AWS_SECRET_ACCESS_KEY from the
# ambient shell env — DO NOT pass them as make vars (they would appear in
# `ps` for any local user). Export once: `export AWS_ACCESS_KEY_ID=… etc`.
tf-init:
	cd $(TF_DIR) && terraform init

tf-plan:
	cd $(TF_DIR) && terraform plan -var-file=terraform.tfvars

tf-apply:
	cd $(TF_DIR) && terraform apply -var-file=terraform.tfvars

# `tf-destroy` is intentionally NOT a Makefile target — it's destructive
# and a typo wipes prod. Run `cd $(TF_DIR) && terraform destroy
# -var-file=terraform.tfvars` directly when you actually mean it.

# Forces Droplet replacement on next apply — use after any change to
# provision_node.sh, the Caddyfile template, or the X-Ray inbound config.
# `terraform taint` was deprecated in 1.4; -replace is the modern form.
tf-replace-node:
	cd $(TF_DIR) && terraform apply -replace='module.vpn_node.digitalocean_droplet.node' -var-file=terraform.tfvars

# Stream cloud-init log from the node. NODE_IP from `terraform output`.
node-logs:
	ssh root@$(NODE_IP) "tail -f /var/log/vpn-provision.log"

# Automated TRANSPORT_VERIFY.md steps 1-3. Steps 4-8 require node SSH.
# Step 3 is strict: 200 or 400 = PASS (X-Ray responding on the secret
# path). 404 = Caddy routing didn't match — that's a FAIL per
# docs/TRANSPORT_VERIFY.md §3, NOT a pass-because-it's-not-502.
verify-transport:
	@echo "=== Step 1: HTTPS fake site ===" && \
	  STATUS=$$(curl -sk -o /dev/null -w "%{http_code}" https://$(NODE_DOMAIN)/) && \
	  { [ "$$STATUS" = "200" ] && echo "PASS ($$STATUS)"; } || { echo "FAIL ($$STATUS)"; exit 1; }
	@echo "=== Step 2: robots.txt ===" && \
	  STATUS=$$(curl -sk -o /dev/null -w "%{http_code}" https://$(NODE_DOMAIN)/robots.txt) && \
	  { [ "$$STATUS" = "200" ] && echo "PASS ($$STATUS)"; } || { echo "FAIL ($$STATUS)"; exit 1; }
	@echo "=== Step 3: XHTTP inbound through Caddy ===" && \
	  STATUS=$$(curl -sk -o /dev/null -w "%{http_code}" https://$(NODE_DOMAIN)/$(SECRET_PATH)/) && \
	  { { [ "$$STATUS" = "200" ] || [ "$$STATUS" = "400" ]; } && echo "PASS ($$STATUS)"; } || { echo "FAIL ($$STATUS)"; exit 1; }
	@echo "Steps 4-8 require SSH to node — see docs/TRANSPORT_VERIFY.md"
```

(`curl -k` is on because the staging-CA cert won't validate. Drop the `-k`
once you've cut over to the prod CA.)

---

## Part G — Deployment runbook (`docs/DEPLOY.md`)

Document this exact sequence, in order. Treat it as the canonical "first
deploy" runbook — every operational gotcha lives here, not in tribal
knowledge.

### Prerequisites (one-time setup)

- DO account with API token (scope: read+write).
- DO Spaces bucket `vpn-tf-state` created manually in the DO control panel
  (Terraform cannot bootstrap its own backend).
- DO Spaces access key + secret.
- Root domain added in DO control panel with nameservers pointing at DO.
- Terraform **>= 1.9** installed locally (the `node_domain` validation
  block uses cross-variable references introduced in 1.9).
- An IP allow-listed for SSH and panel access (`admin_ip` variable).

### Phase 1: Staging cert (safe to iterate)

1. `cp terraform.tfvars.example terraform.tfvars` and fill in real values.
   Keep `caddy_acme_staging = true`.

2. **Generate the two secret paths and store them immediately in a password
   manager** — they're recoverable from Terraform state only if you
   decrypt the state file, which is intentionally hard.
   ```bash
   secret_path=$(uuidgen | tr -d '-' | head -c 32)
   panel_path=$(uuidgen  | tr -d '-' | head -c 32)
   echo "secret_path: $secret_path"
   echo "panel_path:  $panel_path"
   ```

3. Export DO Spaces credentials in the current shell **once**:
   ```bash
   export AWS_ACCESS_KEY_ID=<spaces-key>
   export AWS_SECRET_ACCESS_KEY=<spaces-secret>
   ```
   Every `make tf-*` recipe inherits these — none of them re-pass creds
   on the command line (would leak to `ps`).

4. `make tf-init`.

5. `make tf-plan` — review. One Droplet + firewall + DNS A + uptime check.

6. `make tf-apply`. Capture the IP: `terraform output -raw node_ip`.

7. **Wait for DNS to propagate before watching cloud-init logs.** Caddy's
   ACME challenge fails until the A record resolves; the failure surfaces
   as a non-200 from `/` in step 9 and the cloud-init log has no obvious
   error. Poll against Google DNS (independent of the laptop's resolver):
   ```bash
   want=$(terraform output -raw node_ip)
   until [ "$(dig +short $(terraform output -raw node_domain) @8.8.8.8)" = "$want" ]; do
       sleep 5
   done
   ```
   (After Phase 2's `tf-replace-node` the comparison matters — the new
   Droplet has a new IP, and a resolver caching the old IP would let
   step 8 succeed against the dead host.)

8. Tail provision log: `make node-logs NODE_IP=$(terraform output -raw node_ip)`.
   Wait for `=== provision_node.sh complete ===` (3–5 min on a fresh
   `s-1vcpu-1gb`).

9. `make verify-transport NODE_DOMAIN=... SECRET_PATH=...`.
   Step 1–2 will succeed with `-k` (cert is untrusted but valid). Step 3
   must return 200 or 400 (X-Ray responding); 404 is a Caddy routing
   failure, not a pass.

10. SSH to the node and walk steps 4–8 of `docs/TRANSPORT_VERIFY.md`
    manually. **Step 8 (real client through the tunnel) is the only
    acceptance criterion** — every step before is necessary but not
    sufficient.

### Phase 2: Production cert

11. Set `caddy_acme_staging = false` in `terraform.tfvars`.

12. `make tf-replace-node` — destroys the staging-cert Droplet, creates a
    new one with the prod CA. DNS A record updates to the new IP
    automatically. The uptime alert (`period = TWO_MINUTES`) WILL fire
    during the ~3-5 min replace window; ack and ignore, or disable the
    alert in the DO panel for the duration of the cutover.

13. Repeat steps 7–10.

### Common failures

| Symptom | Cause | Fix |
|---|---|---|
| `terraform plan` errors `Invalid template interpolation value` | `${VAR:?...}` re-introduced into `provision_node.sh` | Remove it (Terraform's templatefile() rejects `:?`) |
| `provision_node.sh complete` never appears in log | cloud-init failed earlier; check `/var/log/cloud-init-output.log` | Usually an apt mirror timeout or DNS failure on the node itself |
| Step 1 returns 502 | Caddy not running | `systemctl status caddy` on the node |
| Step 1 returns trust error WITHOUT `-k` | Still on staging CA | Phase 2 step 10 — flip `caddy_acme_staging` |
| Step 3 returns 502 | X-Ray not running on `:10001` | `docker ps`; `docker logs <marzban>`; verify `xray_config.json` parsed |
| Step 3 returns 404 | Caddy `handle /${SECRET_PATH}/*` didn't match — secret path in URL differs from rendered Caddyfile | Check that the `SECRET_PATH` make var matches what's in `/etc/caddy/Caddyfile` on the node |
| Step 6 connection refused (Marzban API) | Container down or Uvicorn bound non-loopback | Check `/opt/marzban/.env` `UVICORN_HOST=127.0.0.1` |
| Subscription URL points to `127.0.0.1:8000` | `XRAY_SUBSCRIPTION_URL_PREFIX` missing | Verify `/opt/marzban/.env` was rendered with `https://${NODE_DOMAIN}` |
| LE rate-limit hit during iteration | Flipped to prod CA before staging worked | Wait 1 week per registered domain, or use a fresh subdomain |
| Phase 2 `verify-transport` hits old (destroyed) Droplet | Local resolver still cached the pre-replace IP | Wait for `dig @8.8.8.8` to return the new IP per runbook step 7, OR re-test with `curl --resolve ${NODE_DOMAIN}:443:$(terraform output -raw node_ip) https://${NODE_DOMAIN}/` |
| `terraform init` fails with `Argument or block definition required` on the backend | Pre-1.6 backend syntax (`endpoint = "..."`, `force_path_style = true`) | Use the modern form: `endpoints = { s3 = "..." }` + `use_path_style = true` (already in `versions.tf`) |

---

## Quality requirements

- `caddy_acme_staging = true` is the DEFAULT — accidentally hitting LE's
  prod rate limit on the first deploy is impossible.
- The `<<EOF` / `<<'EOF'` convention in `provision_node.sh` is preserved
  exactly; the header comment block documents which to use when.
- `terraform.tfvars` is never committed — `.gitignore` in `prod/` enforces
  this; CI should reject any PR that adds a `*.tfvars` file.
- Every secret variable carries `sensitive = true` — prevents values
  appearing in `terraform plan` output.
- The DO Spaces bucket for state is created manually before `tf-init` —
  documented as the first prerequisite.
- `terraform { required_version = ">= 1.9" }` is pinned — the
  `node_domain` validation uses cross-variable references introduced in 1.9.
- DO provider is pinned to `~> 2.40` and the comment in `versions.tf`
  links to the docs page for the uptime resources (they've churned).
- The s3 backend uses the post-1.6 attribute names: `endpoints = { s3 = … }`
  and `use_path_style = true` (NOT the pre-1.6 `endpoint`/`force_path_style`).
  A comment in `versions.tf` flags this so a well-meaning copy-paste from
  an old example doesn't downgrade the config.
- The Makefile uses `terraform apply -replace=...`, not `terraform taint`.
- `tf-destroy` is NOT a Makefile recipe — destroying prod must be intentional.
- `verify-transport` step 3 accepts ONLY 200 or 400 (matches
  `docs/TRANSPORT_VERIFY.md` §3). 404 fails the check; a check that
  passed on 404 would hide a routing misconfiguration.

---

## AGENTS.md update

Append a "Step 8B — Key design notes" block covering:

- `caddy_acme_staging = true` default and the LE rate-limit reasoning.
- `user_data` is one-shot — re-provisioning needs `tf-replace-node`.
- `tf-replace-node` uses `apply -replace=...`, not deprecated `taint`.
- `provision_node.sh` is rendered by `templatefile()`; do NOT add bash
  `${VAR:?}` guards (incompatible with Terraform's expression parser).
- `node_domain` carries a `validation` block — Terraform 1.9+ required.
- DO Spaces backend bucket must be created manually before `tf-init`.
- DNS propagation is the largest wait in the deploy. The runbook polls
  `dig` before tailing cloud-init logs because Caddy's ACME failure is
  silent in the provision log.
- Secret paths (`secret_path`, `panel_path`) are recoverable from
  Terraform state only by decrypting it — store in a password manager at
  generation time.

Move Step 8B from "Not yet built" to "DONE" once `TRANSPORT_VERIFY.md`
step 8 passes against the production-CA node. Until then, leave it
explicitly marked as "in progress".

Update §8's "Not yet built" list — after 8B closes, the remaining items
are: per-node Marzban credentials, operator UI, distributed tracing.
