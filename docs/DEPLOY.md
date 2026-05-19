# Deploying a VPN node

Canonical first-deploy runbook. Every operational gotcha lives here, not
in tribal knowledge — if something surprises you, add it to the "Common
failures" table at the bottom so the next operator doesn't relearn it.

Two-phase deploy: **Phase 1** brings the node up against the Let's
Encrypt **staging** CA (unlimited, untrusted certs) to iterate without
burning the prod rate limit. **Phase 2** flips to the prod CA after a
green staging run. Step 8 of `TRANSPORT_VERIFY.md` (a real client
through the tunnel) is the only acceptance criterion.

---

## Prerequisites (one-time setup)

- DO account with an API token. Scope: read+write on droplets, domains,
  firewalls, ssh_keys, and monitoring. If using fine-grained tokens
  (DO's newer flow), include **spaces** too — Terraform's s3 backend
  authenticates against the same DO account.
- DO Spaces bucket `vpn-tf-state` **created manually** in the DO
  control panel (region: `fra1` to match `versions.tf`). Terraform
  cannot bootstrap its own backend.
- DO Spaces access key + secret (separate from the API token —
  generated under "Spaces Keys" in the DO control panel).
- Root domain added in DO DNS with NS records pointing at
  `ns1.digitalocean.com` / `ns2` / `ns3`.
- Terraform **>= 1.9** installed locally. The `node_domain` validation
  block uses cross-variable references introduced in 1.9; older
  Terraform errors at parse time.
- Your laptop's public IP, in CIDR form (e.g. `203.0.113.1/32`). Used
  for SSH and Marzban panel access.
- `uuidgen`, `dig`, and `curl` on your laptop.

---

## Phase 1 — staging cert (safe to iterate)

### 1. Copy and fill the tfvars

```bash
cd deploy/terraform/environments/prod
cp terraform.tfvars.example terraform.tfvars
$EDITOR terraform.tfvars
```

Keep `caddy_acme_staging = true`. Every other variable needs a real
value — `.gitignore` here refuses to track `*.tfvars`, so the file
stays local.

### 2. Generate the two secret slugs

**Do this BEFORE `terraform apply`** and save both to a password
manager immediately. They're recoverable from Terraform state only by
decrypting the `.tfstate` file in the DO Spaces bucket — intentionally
hard, so losing them locally means losing them.

```bash
secret_path=$(uuidgen | tr -d '-' | head -c 32)
panel_path=$(uuidgen  | tr -d '-' | head -c 32)
echo "secret_path: $secret_path"
echo "panel_path:  $panel_path"
```

Paste both into `terraform.tfvars`.

### 3. Export DO Spaces credentials

```bash
export AWS_ACCESS_KEY_ID=<your DO Spaces key>
export AWS_SECRET_ACCESS_KEY=<your DO Spaces secret>
```

Every `make tf-*` recipe inherits these — the Makefile does NOT pass
them on the command line (would leak to `ps` for any local user).

### 4. `make tf-init`

Pulls the DO provider, configures the Spaces backend. Run once per
clone; re-run if `versions.tf` changes.

### 5. `make tf-plan`

Review carefully. Expect: 1 Droplet, 1 firewall, 1 DNS A record,
1 SSH key, 1 uptime check, 1 uptime alert. No data sources, no
data blocks. If you see destroys on an existing deploy, stop and
investigate — Terraform doesn't usually replace resources unless
the tfvars meaningfully changed.

### 6. `make tf-apply`

About 1–2 minutes. Capture the IP for later:

```bash
terraform output -raw node_ip
```

### 7. Wait for DNS to propagate

Caddy's ACME challenge fails until the A record resolves globally.
The failure surfaces as a non-200 from `/` in step 9 and the
cloud-init log has no obvious error. Poll against Google DNS (an
independent resolver):

```bash
want=$(terraform output -raw node_ip)
until [ "$(dig +short $(terraform output -raw node_domain) @8.8.8.8)" = "$want" ]; do
    sleep 5
done
```

After Phase 2's `tf-replace-node` the **equality check** matters
specifically — the new Droplet has a new IP, and a resolver that
cached the old IP would let step 9 succeed against the dead host.

### 8. Tail the provision log

```bash
make node-logs NODE_IP=$(terraform output -raw node_ip)
```

Wait for `=== provision_node.sh complete ===`. Typical fresh
`s-1vcpu-1gb` takes 3–5 minutes. If you see no log output at all
within 30 seconds, cloud-init hasn't started yet — `^C` and retry.

### 9. Run the automated verify

```bash
make verify-transport NODE_DOMAIN=$(terraform output -raw node_domain) SECRET_PATH=<from-tfvars>
```

Steps 1–2 succeed with `-k` (cert is untrusted but valid). Step 3
must return **200 or 400** — X-Ray responding. 404 is a Caddy
routing failure, not a pass.

### 10. Walk steps 4–8 of `TRANSPORT_VERIFY.md` manually

SSH to the node, then follow [docs/TRANSPORT_VERIFY.md](TRANSPORT_VERIFY.md)
from step 4. **Step 8 (real client through the tunnel) is the only
real proof.** Everything before it is necessary but not sufficient.

---

## Phase 2 — production cert

### 11. Flip `caddy_acme_staging` to `false`

```bash
$EDITOR terraform.tfvars   # caddy_acme_staging = false
```

### 12. `make tf-replace-node`

Destroys the staging-cert Droplet, creates a new one with the prod
CA. The DNS A record updates automatically. About 3–5 minutes
end-to-end.

**The uptime alert WILL fire during the cutover** (`period = 2m`,
window covers the replace). Acknowledge in the DO console, or
temporarily disable the alert in DO before running `tf-replace-node`
and re-enable after step 13.

### 13. Repeat steps 7–10

Same checklist, this time against the prod CA. The certificate now
validates without `-k` — drop the `-k` from `verify-transport`'s
curls (manually, in the Makefile target, if you want a strict
post-cutover sanity check; the canonical target keeps `-k` because
re-runs during iteration may be against staging).

When `TRANSPORT_VERIFY.md` step 8 passes against this prod-CA node,
the deploy is complete. Update `AGENTS.md` §8: move "Step 8B" from
"Not yet built" to "DONE".

---

## Day-2 operations

### Rotating the Marzban admin password

The provision script bakes `marzban_pass` (from tfvars) into
`/opt/marzban/.env`. After first deploy:

1. Log into the panel at `https://${NODE_DOMAIN}/${PANEL_PATH}/`.
2. Rotate the admin password from the panel UI.
3. Update `MARZBAN_PASSWORD` in your `.env` (bot/admin/worker).
4. Restart the bot/admin/worker. The per-node token cache in
   `internal/transport/marzban_client.go` invalidates on the next
   401 and re-authenticates with the new password.

Do NOT update the `marzban_pass` tfvar — that triggers a Droplet
replace (the value is part of `user_data`), which would wipe the
panel's database.

### Adding a second node

Each node is one `module "vpn_node"` instance. To add `node2`,
duplicate the module block in `environments/prod/main.tf` with the
new `node_domain` / `secret_path` / `panel_path` / `marzban_*`
values, then `make tf-plan` / `tf-apply`. The DNS A record name is
derived from `node_domain` so collisions are impossible as long as
the FQDNs differ.

### Pruning a node

`terraform destroy -target=module.vpn_nodeN` in the prod env — never
delete a Droplet directly in the DO console. The state file would
keep the resource alive in Terraform's mental model and the next
plan would try to recreate it.

---

## Common failures

| Symptom | Cause | Fix |
|---|---|---|
| `terraform plan` errors `Invalid template interpolation value` | `${VAR:?...}` re-introduced into `provision_node.sh` | Remove it — Terraform's templatefile() rejects `:?` |
| `terraform init` errors `Argument or block definition required` on the backend | Old s3 backend syntax (`endpoint = "..."`, `force_path_style = true`) | Use the post-1.6 form: `endpoints = { s3 = "..." }` + `use_path_style = true` (already in `versions.tf`) |
| `provision_node.sh complete` never appears in log | cloud-init failed earlier — check `/var/log/cloud-init-output.log` on the node | Usually an apt mirror timeout or DNS failure on the node itself |
| Step 1 of verify-transport returns 502 | Caddy not running | `systemctl status caddy` on the node |
| Step 1 returns trust error WITHOUT `-k` | Still on staging CA | Phase 2 — flip `caddy_acme_staging` to false |
| Step 3 returns 502 | X-Ray not running on `:10001` | `docker ps`; `docker logs <marzban>`; verify `xray_config.json` parsed |
| Step 3 returns 404 | Caddy `handle /${SECRET_PATH}/*` block didn't match | Check the SECRET_PATH you passed to `verify-transport` against what's in `/etc/caddy/Caddyfile` on the node |
| Step 6 (Marzban API) connection refused | Container down, or Uvicorn bound non-loopback | Check `/opt/marzban/.env` has `UVICORN_HOST=127.0.0.1` |
| Subscription URL points to `127.0.0.1:8000` | `XRAY_SUBSCRIPTION_URL_PREFIX` missing | Verify `/opt/marzban/.env` was rendered with `https://${NODE_DOMAIN}` |
| LE rate-limit hit during iteration | Flipped to prod CA before staging worked | Wait 1 week per registered domain, or use a fresh subdomain |
| Phase 2 `verify-transport` hits old (destroyed) Droplet | Local resolver still cached the pre-replace IP | Wait for `dig @8.8.8.8` to return the new IP per step 7, OR force the resolution: `curl --resolve ${NODE_DOMAIN}:443:$(terraform output -raw node_ip) https://${NODE_DOMAIN}/` |
| Uptime alert never fires even when node is down | `comparison = "less_than"` on a `type = "down"` alert with single-region check | Use `threshold = 0, comparison = "greater_than"` — `less_than 1` can't fire when at most 1 region is checking |
