#!/usr/bin/env bash
#
# provision_node.sh — single-file cloud-init provisioner for a VPN node.
#
# Self-contained: Caddyfile, X-Ray config, Marzban env, fake-site HTML, and
# robots.txt are embedded as heredocs. No second-stage file upload needed.
# Terraform's user_data executes this script directly; templates duplicated
# from deploy/{xray,marzban,caddy,fake-site}/ for cloud-init standalone use
# — keep in sync with those source-of-truth files.
#
# Rendered by Terraform's templatefile() before cloud-init runs it. All six
# placeholders below are substituted at template time, NOT at script runtime:
#   NODE_DOMAIN         — public hostname pointing at this Droplet
#   SECRET_PATH         — high-entropy slug for XHTTP inbound (32+ chars)
#   PANEL_PATH          — high-entropy slug for Marzban panel (32+ chars)
#   MARZBAN_USER        — initial Marzban admin username
#   MARZBAN_PASS        — initial Marzban admin password (rotate post-deploy)
#   CADDY_ACME_STAGING  — "true" or "false" literal (Terraform substitutes
#                         the bool). Controls whether the rendered Caddyfile
#                         prepends an acme_ca staging override. Default in
#                         Terraform is true — staging issues unlimited
#                         untrusted certs so iterative deploys can't burn
#                         Let's Encrypt's prod rate limit.
# A missing variable causes `terraform plan` to fail — no runtime guard
# needed (and a bash `$${VAR:?}` guard would in fact break templatefile()'s
# expression parser, since :? is not valid Terraform syntax). Note: the
# $${...} escaping in this comment block is what templatefile() needs to
# emit a literal $${...} — without it, Terraform reads these references
# as interpolation expressions and either substitutes (for real
# placeholders like NODE_DOMAIN) or errors out (for non-existent ones
# like VAR or `...`).
#
# HEREDOC CONVENTION — load-bearing, do not "normalize" the quoting:
#   <<EOF      — substitution ENABLED. Use when the body contains a
#                $${NODE_DOMAIN} / $${SECRET_PATH} / $${PANEL_PATH} /
#                $${MARZBAN_USER} / $${MARZBAN_PASS} placeholder that
#                Terraform must render into a literal value.
#   <<'EOF'    — substitution DISABLED. Use for byte-for-byte literal
#                content (HTML, robots.txt, docker-compose.yml, limits.conf,
#                sysctl.conf). These bodies must survive into the rendered
#                file unchanged; quoting prevents Terraform from looking
#                for $${...} patterns there.
# Both styles are processed by Terraform identically — the quoting only
# matters to bash. Misquoting an <<EOF body that needs substitution will
# emit a Caddyfile with literal $${NODE_DOMAIN} strings; misquoting an
# <<'EOF' body that has $ characters in it can produce silent corruption.
#
# Idempotent: safe to re-run. Logs to /var/log/vpn-provision.log.

set -euo pipefail

LOG=/var/log/vpn-provision.log
mkdir -p "$(dirname "$LOG")"
exec >> "$LOG" 2>&1
echo "=== provision_node.sh start $(date -u +%FT%TZ) ==="

export DEBIAN_FRONTEND=noninteractive

### 1. System update
apt-get update -qq
apt-get upgrade -yq

### 2. System tuning — X-Ray needs many file descriptors and large sockets.
# Append only if not already present (idempotent).
if ! grep -q '^\* soft nofile 51200$' /etc/security/limits.conf; then
    cat >> /etc/security/limits.conf <<'EOF'
* soft nofile 51200
* hard nofile 51200
EOF
fi
sysctl -w net.core.rmem_max=67108864 >/dev/null
sysctl -w net.core.wmem_max=67108864 >/dev/null
# Persist the sysctl tweaks across reboot.
cat > /etc/sysctl.d/99-vpn-node.conf <<'EOF'
net.core.rmem_max=67108864
net.core.wmem_max=67108864
EOF

### 3. Install Docker (official repo, not snap).
if ! command -v docker >/dev/null 2>&1; then
    apt-get install -yq ca-certificates curl gnupg
    install -m 0755 -d /etc/apt/keyrings
    curl -fsSL https://download.docker.com/linux/ubuntu/gpg | \
        gpg --dearmor -o /etc/apt/keyrings/docker.gpg
    chmod a+r /etc/apt/keyrings/docker.gpg
    echo "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/docker.gpg] \
https://download.docker.com/linux/ubuntu $(. /etc/os-release && echo "$VERSION_CODENAME") stable" \
        > /etc/apt/sources.list.d/docker.list
    apt-get update -qq
    apt-get install -yq docker-ce docker-ce-cli containerd.io docker-compose-plugin
    systemctl enable docker
    systemctl start docker
    echo "Docker installed"
fi

### 4. Install Caddy (official Cloudsmith repo).
if ! command -v caddy >/dev/null 2>&1; then
    apt-get install -yq debian-keyring debian-archive-keyring apt-transport-https curl gettext-base
    curl -1sLf 'https://dl.cloudsmith.io/public/caddy/stable/gpg.key' | \
        gpg --dearmor -o /usr/share/keyrings/caddy-stable-archive-keyring.gpg
    curl -1sLf 'https://dl.cloudsmith.io/public/caddy/stable/debian.deb.txt' \
        > /etc/apt/sources.list.d/caddy-stable.list
    apt-get update -qq
    apt-get install -yq caddy
    echo "Caddy installed"
fi
# gettext-base is required for envsubst even if Caddy was already installed.
apt-get install -yq gettext-base

### 5. Fake static site — the cover story served at /.
mkdir -p /var/www/fake-site
cat > /var/www/fake-site/robots.txt <<'EOF'
User-agent: *
Disallow: /
EOF
cat > /var/www/fake-site/index.html <<'EOF'
<!DOCTYPE html>
<html lang="en">
<head>
    <meta charset="UTF-8">
    <meta name="viewport" content="width=device-width, initial-scale=1.0">
    <title>Meridian Software Group — Data &amp; Cloud Engineering</title>
    <meta name="description" content="Meridian Software Group helps mid-market companies modernize data platforms, migrate legacy workloads to the cloud, and run production analytics at scale.">
    <style>
        *, *::before, *::after { box-sizing: border-box; }
        body { margin: 0; font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, Helvetica, Arial, sans-serif; color: #1f2937; background: #ffffff; line-height: 1.55; }
        a { color: #1d4ed8; text-decoration: none; }
        a:hover { text-decoration: underline; }
        header { border-bottom: 1px solid #e5e7eb; background: #ffffff; }
        .container { max-width: 1080px; margin: 0 auto; padding: 0 24px; }
        nav { display: flex; align-items: center; justify-content: space-between; padding: 18px 0; }
        .brand { font-weight: 700; font-size: 1.15rem; color: #111827; letter-spacing: -0.01em; }
        nav ul { list-style: none; display: flex; gap: 28px; margin: 0; padding: 0; font-size: 0.95rem; }
        .hero { padding: 96px 0 72px; }
        .hero h1 { margin: 0 0 16px; font-size: 2.5rem; line-height: 1.15; letter-spacing: -0.02em; color: #0f172a; max-width: 720px; }
        .hero p { margin: 0 0 28px; font-size: 1.125rem; color: #4b5563; max-width: 640px; }
        .cta { display: inline-block; padding: 12px 22px; background: #1d4ed8; color: #ffffff; border-radius: 6px; font-weight: 600; font-size: 0.95rem; }
        .cta:hover { background: #1e40af; text-decoration: none; }
        .services { padding: 64px 0; background: #f9fafb; border-top: 1px solid #e5e7eb; border-bottom: 1px solid #e5e7eb; }
        .services h2 { margin: 0 0 12px; font-size: 1.5rem; color: #0f172a; }
        .services .lede { margin: 0 0 40px; color: #4b5563; max-width: 640px; }
        .grid { display: grid; grid-template-columns: repeat(3, 1fr); gap: 28px; }
        .card { background: #ffffff; border: 1px solid #e5e7eb; border-radius: 8px; padding: 24px; }
        .card h3 { margin: 0 0 10px; font-size: 1.1rem; color: #111827; }
        .card p { margin: 0; color: #4b5563; font-size: 0.95rem; }
        .about { padding: 72px 0; }
        .about h2 { margin: 0 0 16px; font-size: 1.5rem; color: #0f172a; }
        .about p { color: #4b5563; max-width: 720px; }
        footer { border-top: 1px solid #e5e7eb; background: #ffffff; padding: 32px 0; font-size: 0.9rem; color: #6b7280; }
        footer .row { display: flex; justify-content: space-between; align-items: center; flex-wrap: wrap; gap: 12px; }
        @media (max-width: 720px) { .hero { padding: 56px 0 40px; } .hero h1 { font-size: 1.9rem; } .grid { grid-template-columns: 1fr; } nav ul { gap: 18px; font-size: 0.9rem; } }
    </style>
</head>
<body>
    <header><div class="container"><nav>
        <div class="brand">Meridian Software Group</div>
        <ul><li><a href="#">Home</a></li><li><a href="#services">Services</a></li><li><a href="#about">About</a></li><li><a href="#contact">Contact</a></li></ul>
    </nav></div></header>
    <main>
        <section class="hero"><div class="container">
            <h1>Modern data platforms, delivered without the rewrite.</h1>
            <p>We help mid-market engineering teams migrate legacy analytics workloads to managed cloud platforms — incrementally, with zero downtime, and without surrendering operational ownership.</p>
            <a class="cta" href="#contact">Schedule a discovery call</a>
        </div></section>
        <section class="services" id="services"><div class="container">
            <h2>What we do</h2>
            <p class="lede">Three focused practices. We take projects we can finish.</p>
            <div class="grid">
                <div class="card"><h3>Data engineering</h3><p>Production-grade pipelines on Snowflake, BigQuery, and Postgres. Schema evolution, backfills, and CDC patterns that hold up under real load.</p></div>
                <div class="card"><h3>Cloud architecture</h3><p>Pragmatic migrations to AWS and GCP. We design the target topology, run the cutover, and hand back operational runbooks your team can own.</p></div>
                <div class="card"><h3>Managed analytics</h3><p>Embedded analytics engineering for teams that need dbt, dashboards, and reporting without standing up a permanent data org.</p></div>
            </div>
        </div></section>
        <section class="about" id="about"><div class="container">
            <h2>About Meridian</h2>
            <p>Meridian is a small consultancy of senior engineers who came up in production data and platform teams. We work in fixed-scope engagements with named senior staff — no offshore staffing pyramids, no junior consultants billing senior rates. Most of our work comes by referral from previous clients.</p>
        </div></section>
    </main>
    <footer id="contact"><div class="container"><div class="row">
        <div>&copy; Meridian Software Group. All rights reserved.</div>
        <div>hello@meridian-software.example &middot; <a href="#">Privacy</a></div>
    </div></div></footer>
</body>
</html>
EOF

### 6. Caddyfile — heredoc with shell expansion fills NODE_DOMAIN / SECRET_PATH / PANEL_PATH.
# Caddy placeholders {host}, {uri}, {remote_host} survive (no leading $).
mkdir -p /etc/caddy /var/log/caddy

# Terraform substitutes the literal "true" or "false" here at template
# time; bash compares as a string. Caddy global config must precede any
# site block, so the staging acme_ca override is written FIRST (cat >)
# and the site definitions are appended below (cat >>).
CADDY_ACME_STAGING="${CADDY_ACME_STAGING}"
if [ "$CADDY_ACME_STAGING" = "true" ]; then
    cat > /etc/caddy/Caddyfile <<'STAGING_BLOCK'
{
    acme_ca https://acme-staging-v02.api.letsencrypt.org/directory
}
STAGING_BLOCK
else
    : > /etc/caddy/Caddyfile
fi

cat >> /etc/caddy/Caddyfile <<EOF
${NODE_DOMAIN} {

    handle /${SECRET_PATH}/* {
        reverse_proxy 127.0.0.1:10001 {
            header_up Host {host}
            header_up X-Real-IP {remote_host}
            header_up X-Forwarded-For {remote_host}
            flush_interval -1
        }
    }

    handle /${PANEL_PATH}/* {
        reverse_proxy 127.0.0.1:8000 {
            header_up Host {host}
        }
    }

    handle {
        root * /var/www/fake-site
        file_server
        header {
            Strict-Transport-Security "max-age=31536000; includeSubDomains; preload"
            X-Content-Type-Options "nosniff"
            X-Frame-Options "DENY"
            Referrer-Policy "no-referrer"
            -Server
        }
        encode gzip
    }

    tls {
        protocols tls1.2 tls1.3
    }

    log {
        output file /var/log/caddy/access.log {
            roll_size 50mb
            roll_keep 5
        }
        format json
        except /${SECRET_PATH}
    }
}

http://${NODE_DOMAIN} {
    redir https://{host}{uri} permanent
}
EOF
systemctl enable caddy
systemctl restart caddy

# Wait up to 90s for Caddy to obtain Let's Encrypt cert and start serving.
# A real prod cert request may take 10–60s; a stale cache or rate limit
# surfaces here as a non-200 from /. The fake-site index is the probe target.
echo "Waiting for Caddy to obtain TLS cert..."
for i in $(seq 1 18); do
    if curl -sf -o /dev/null "https://${NODE_DOMAIN}/"; then
        echo "Caddy serving HTTPS (attempt $i)"
        break
    fi
    sleep 5
done

### 7. Marzban — X-Ray config, env, and docker-compose stack.
mkdir -p /opt/marzban /var/lib/marzban/certs

# X-Ray inbound config Marzban manages. Heredoc with shell expansion fills SECRET_PATH.
cat > /var/lib/marzban/xray_config.json <<EOF
{
  "log": { "loglevel": "warning" },
  "inbounds": [
    {
      "tag": "VLESS_XHTTP_INBOUND",
      "listen": "127.0.0.1",
      "port": 10001,
      "protocol": "vless",
      "settings": {
        "clients": [],
        "decryption": "none"
      },
      "streamSettings": {
        "network": "xhttp",
        "xhttpSettings": {
          "path": "/${SECRET_PATH}",
          "mode": "auto"
        },
        "security": "none"
      },
      "sniffing": {
        "enabled": true,
        "destOverride": ["http", "tls", "quic"]
      }
    }
  ],
  "outbounds": [
    { "protocol": "freedom", "tag": "direct" },
    { "protocol": "blackhole", "tag": "block" }
  ],
  "routing": {
    "domainStrategy": "IPIfNonMatch",
    "rules": [
      {
        "type": "field",
        "ip": ["geoip:private"],
        "outboundTag": "block"
      }
    ]
  }
}
EOF

# Marzban runtime env. Heredoc with shell expansion fills all five vars.
cat > /opt/marzban/.env <<EOF
UVICORN_HOST=127.0.0.1
UVICORN_PORT=8000
SUDO_USERNAME=${MARZBAN_USER}
SUDO_PASSWORD=${MARZBAN_PASS}
XRAY_JSON=/var/lib/marzban/xray_config.json
XRAY_SUBSCRIPTION_URL_PREFIX=https://${NODE_DOMAIN}
DASHBOARD_PATH=/${PANEL_PATH}
DOCS=false
EOF
chmod 600 /opt/marzban/.env

cat > /opt/marzban/docker-compose.yml <<'EOF'
services:
  marzban:
    image: gozargah/marzban:latest
    restart: unless-stopped
    env_file: .env
    network_mode: host
    volumes:
      - /var/lib/marzban:/var/lib/marzban
EOF

docker compose -f /opt/marzban/docker-compose.yml pull -q
docker compose -f /opt/marzban/docker-compose.yml up -d

# Wait for Marzban API on loopback.
echo "Waiting for Marzban API..."
for i in $(seq 1 30); do
    if curl -sf -o /dev/null http://127.0.0.1:8000/api/health; then
        echo "Marzban API up (attempt $i)"
        break
    fi
    sleep 2
done

### 8. SSH hardening — disable password auth, restrict root.
sed -i 's/^#\?PasswordAuthentication.*/PasswordAuthentication no/' /etc/ssh/sshd_config
sed -i 's/^#\?PermitRootLogin.*/PermitRootLogin prohibit-password/' /etc/ssh/sshd_config
systemctl reload sshd

echo "=== provision_node.sh complete $(date -u +%FT%TZ) ==="
