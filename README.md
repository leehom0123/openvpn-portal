# openvpn-portal

English | [简体中文](README.zh-CN.md)

Self-hosted web portal for an OpenVPN server: users issue and manage their own
client certificates, single sign-on via OIDC (or local passwords), revocation
without an external CA workflow, and per-device traffic dashboards — all in one
Go binary backed by PostgreSQL.

Dashboard (site-wide, admin):

![Dashboard](docs/screenshots/dashboard-site-en.png)

Traffic per device:

![Traffic](docs/screenshots/traffic-en.png)

Settings (traffic time zone dropdown, domain suffix):

![Settings](docs/screenshots/settings-375-en.png)

![Traffic on phone](docs/screenshots/traffic-375-en.png)

## What it does

- **Certificate self-service.** Users issue `.ovpn` profiles from the browser
  (one-time download link embedding cert + key), renew before expiry, revoke on
  device loss. Per-device CNs, 1-year certs by default.
- **Revocation that takes effect in seconds.** The portal owns the CRL:
  revocations (and *pausing a user* — disable an account and its certificates
  land in the CRL, re-enable removes them without reissuing) are written to
  `crl.pem`; a systemd path unit (template included) reloads OpenVPN on change.
  No `easyrsa` runs, no server restarts. Existing EasyRSA revocations can be
  imported (`ovpn-portal import-crl`).
- **Static per-device VPN IP + name resolution.** Client-config-dir entries are
  generated from the portal database, so each device always gets the same IP;
  an optional DNS hook (`DNS_HOOK_CMD`) registers `<label>.<suffix>` records on
  issue/revoke.
- **Single sign-on.** Any OIDC provider (Keycloak, Authentik, Casdoor, …), plus
  optional local password accounts (Argon2id). Bootstrap admins by subject.
- **Users, groups, quotas, visibility.** Per-group device quota and who can see
  whose devices (owner / group / everyone). Admins can operate any device
  (rename, renew, revoke, re-download) on behalf of users.
- **Traffic dashboard.** Live down/up rate and today / this week / this month
  totals per device, computed from OpenVPN status snapshots (adjacent
  `status-version 2` diffs stored as per-minute deltas). Period boundaries use
  a configurable time zone (defaults to the server's).
- **Audit log and a resilient sync queue.** Every action is audited; CCD/DNS
  side effects are queued with exponential backoff and shown in the admin UI.

Responsive UI (Ant Design Vue), Chinese and English.

## Quick start

Release archives (Linux binaries, amd64/arm64) and multi-arch images
(`ghcr.io/leehom0123/openvpn-portal`) are published on the releases page.

```bash
# 1. Unpack a release or pull the image; create the database
createdb ovpn_portal

# 2. Point it at your OpenVPN server's PKI and status file
export DB_URL=postgres://user:pass@127.0.0.1:5432/ovpn_portal
export PKI_CA_CERT=/etc/openvpn/pki/ca.crt
export PKI_CA_KEY=/etc/openvpn/pki/private/ca.key
export PKI_CRL=/etc/openvpn/portal/crl.pem
export PKI_CCD_DIR=/etc/openvpn/ccd
export STATUS_FILE=/var/log/openvpn/status.log
export OVPN_REMOTE_HOST=vpn.example.com   # address baked into .ovpn files
export VPN_POOL_START=10.8.0.10 VPN_POOL_END=10.8.0.250
export LISTEN=127.0.0.1:8080 PUBLIC_URL=https://vpn.example.com

./ovpn-portal
```

Then wire the OpenVPN server to the portal (see
[docs/en/DEPLOY.md](docs/en/DEPLOY.md) for the full checklist):

```
# server.conf
status /var/log/openvpn/status.log 10
status-version 2
crl-verify /etc/openvpn/portal/crl.pem
client-config-dir /etc/openvpn/ccd
```

OIDC, admin subjects, site title, domain suffix and the traffic time zone are
configured in the admin **Settings** page at runtime — no restart needed.
`deploy/` contains `portal.env.example`, a reference `docker-compose.yml` and
the `ovpn-crl-reload.{path,service}` templates.

## Test environment

A complete throwaway stack (OpenVPN, Casdoor OIDC, auth-oauth2, PostgreSQL,
three DNS/CA modes) with an end-to-end script that dials real VPN sessions:

```bash
cd testenv
echo HOST_IP=127.0.0.1 > .env        # reachable address for VPN clients
bash scripts/init-pki.sh
docker compose up -d
bash scripts/provision-casdoor.sh
bash scripts/run-e2e.sh              # 92+ assertions, incl. live OpenVPN dials
```

## Documentation

| File | Topic |
|---|---|
| [docs/en/DESIGN.md](docs/en/DESIGN.md) | architecture, security model, design trade-offs |
| [docs/en/API.md](docs/en/API.md) | every HTTP endpoint, error codes, traffic accounting caveats |
| [docs/en/DEPLOY.md](docs/en/DEPLOY.md) | production deployment, CRL reload wiring, upgrade & rollback |
| [docs/en/DNS.md](docs/en/DNS.md) | device-name DNS hook design |

## Known limitations

- Traffic figures are sampled, not metered: segments shorter than one status
  snapshot interval (10 s by default) around connect/reconnect/disconnect can
  be undercounted. See *Traffic and dashboards* in docs/en/API.md.
- OpenVPN 2.6+ with `status-version 2` and file-based CRL checks only;
  it manages exactly one OpenVPN server per portal instance.

## License

MIT © 2026 Hong Li (李宏)
