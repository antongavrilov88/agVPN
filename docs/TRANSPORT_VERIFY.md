# Transport-plane verification runbook

Run this checklist against every freshly-provisioned VPN node before adding
it to the production fleet (and again after any change to `provision_node.sh`,
the Caddyfile template, or the X-Ray inbound config). The steps are ordered
so each one only runs if the previous succeeded — if step N fails, do not
attempt step N+1; the failure mode for step N already tells you which
component is broken.

Step 8 (actual VPN client connection) is the only real proof. Steps 1–7
are necessary but not sufficient: every layer can look healthy in isolation
while end-to-end traffic is broken — a wrong inbound tag, a buffering
reverse proxy, or a missing `XRAY_SUBSCRIPTION_URL_PREFIX` only surfaces
when a client tries to actually pass traffic.

## Inputs

Replace these placeholders in the commands below with the values you used
when provisioning:

- `{domain}` — public hostname (`NODE_DOMAIN`)
- `{secret-path}` — XHTTP inbound slug (`SECRET_PATH`)
- `{panel-path}` — Marzban panel slug (`PANEL_PATH`)
- `{user}` / `{pass}` — `MARZBAN_USER` / `MARZBAN_PASS`

## 1. Fake site serves over HTTPS

```bash
curl -I https://{domain}/
```

**Expected**: `HTTP/2 200`, `Content-Type: text/html`.

**Failure modes**:
- TLS handshake error → Caddy never obtained a Let's Encrypt cert. Check
  `/var/log/caddy/access.log` and `journalctl -u caddy`. Common causes:
  DNS A record not propagated, port 80 firewalled (LE HTTP-01 challenge),
  or rate-limit hit (5 certs / domain / week).
- 503 → Caddy is up but `/var/www/fake-site/` is empty.
- Connection refused → Caddy not running or not listening on 443.

## 2. robots.txt served

```bash
curl -I https://{domain}/robots.txt
```

**Expected**: `200`, `Content-Type: text/plain`.

**Failure**: same diagnostic surface as step 1.

## 3. XHTTP inbound reachable through Caddy

```bash
curl -I https://{domain}/{secret-path}/
```

**Expected**: `400` or `200`. X-Ray responds to non-XHTTP probes on this
path with `400 Bad Request` — that's a healthy signal. A `200` is also fine
(some X-Ray builds return it).

**Failure modes**:
- `404` → Caddy routing is wrong; the `handle /${SECRET_PATH}/*` block
  didn't match. Check that `SECRET_PATH` in the running Caddyfile matches
  what you used in the URL.
- `502 Bad Gateway` → X-Ray isn't running on `127.0.0.1:10001`. SSH in
  and check `docker logs $(docker ps -q --filter ancestor=gozargah/marzban:latest)`.
- Hang → almost always `flush_interval -1` missing from the
  `reverse_proxy` block. XHTTP is streaming; Caddy buffers without it.

## 4. Marzban health endpoint (on the node)

SSH to the node, then:

```bash
curl -sf http://127.0.0.1:8000/api/health
```

**Expected**: `{"detail":"OK"}` (or a similar healthy-shape JSON).

**Failure**:
- Connection refused → container not running. `docker ps` should show
  `gozargah/marzban`.
- 502 / proxy errors → Marzban started but Uvicorn isn't bound; check
  `UVICORN_HOST=127.0.0.1` in `/opt/marzban/.env`.

## 5. Marzban core info (on the node)

```bash
curl -sf http://127.0.0.1:8000/api/core
```

**Expected**: JSON with `version` (X-Ray core version) and `started: true`.

**Failure**:
- `started: false` → X-Ray failed to load `xray_config.json`. The Marzban
  container logs will show the parse error. Typically a JSON syntax slip
  from envsubst failing on an unset variable, or a deprecated field in the
  X-Ray version Marzban shipped.

## 6. Create a test user via Marzban API

```bash
TOKEN=$(curl -s -X POST http://127.0.0.1:8000/api/admin/token \
  -d "username={user}&password={pass}" | jq -r .access_token)

curl -s -X POST http://127.0.0.1:8000/api/user \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "username": "testuser",
    "proxies": {"vless": {}},
    "inbounds": {"vless": ["VLESS_XHTTP_INBOUND"]},
    "status": "active"
  }' | jq .
```

**Expected**: JSON response with a non-empty `subscription_url` field. The
URL should start with `https://{domain}/` — that's the
`XRAY_SUBSCRIPTION_URL_PREFIX` taking effect. If it starts with
`http://127.0.0.1:8000/` instead, the env var was not picked up by Marzban
and clients won't be able to fetch the subscription.

**Failure**:
- `Inbound not found` → tag mismatch between the API call and
  `xray_config.json`. The inbound tag is `VLESS_XHTTP_INBOUND` here; if the
  Go side uses a different value (see `internal/transport/marzban_types.go`
  constant `marzbanInboundVLESS`), bot-created users will fail with the
  same error.
- `subscription_url` missing or wrong prefix → `XRAY_SUBSCRIPTION_URL_PREFIX`
  is unset or wrong in `/opt/marzban/.env`.

## 7. Subscription URL returns one client profile

Open the `subscription_url` from step 6 in a browser, or:

```bash
curl -sf "{subscription_url_from_step_6}"
```

**Expected**: one VLESS+XHTTP profile line (likely base64-encoded; many
clients accept either form). The profile encodes the X-Ray inbound endpoint
the client should dial.

## 8. End-to-end VPN connection (the only real proof)

Import the `subscription_url` into a VLESS-capable client:

- **v2rayNG** (Android): Configuration → Import config from clipboard, paste URL
- **Hiddify** (cross-platform): Import → from URL
- **NekoBox** (desktop): Add Profile → from subscription

Connect. Then on the client device, open <https://whatismyip.com>.

**Expected**: the reported public IP matches the node's public IP (not the
client device's home/office IP). DNS leaks: check
<https://dnsleaktest.com> too — should resolve through the node, not the
client's ISP.

**Failure modes**:
- Profile imports but connection fails immediately → tag mismatch (step 6
  caveat), or X-Ray crashed after user injection. Check
  `docker logs gozargah-marzban-1 | tail -50`.
- Connects but no traffic → `flush_interval -1` missing (Caddy buffering),
  or the client's chosen routing rule is sending traffic outside the
  tunnel.
- IP matches but pages won't load → DNS leak; the client is resolving via
  the local ISP and traffic to those resolved IPs is going direct. Configure
  the client to route DNS through the tunnel.

---

## Quick re-verification after config changes

If the only change is a Caddyfile tweak:
1. `caddy validate --config /etc/caddy/Caddyfile`
2. `systemctl reload caddy` (no restart needed)
3. Re-run steps 1–3.

If the change is in `xray_config.json`:
1. Restart Marzban: `docker compose -f /opt/marzban/docker-compose.yml restart`
2. Re-run steps 4–8.

If the change is in `marzban_types.go` (Go transport layer):
1. Rebuild and redeploy the bot/admin/worker binaries (does not affect the
   node directly).
2. Re-run step 6 with the new tag value if the constant changed.
