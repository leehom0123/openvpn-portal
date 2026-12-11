# Deployment

The portal is a single Go binary with the frontend embedded; data lives in PostgreSQL. It serves the web UI and the API on one port, normally behind a reverse proxy and bound to 127.0.0.1.

## Prerequisites

- OpenVPN 2.6+ with `status-version 2` and the status written to a file every 10 seconds (`status <file> 10`). Traffic stats and online status both read this file; a longer write interval widens the undercount window proportionally.
- PostgreSQL 12+, an empty database.
- The portal process must read the CA cert/key, the CCD directory and the status file, and must be able to write wherever `PKI_CRL` points.
- Optional: openvpn-auth-oauth2 (OIDC dial-in verification), a DNS hook script (automatic device-name records).

## Install

Binaries or images are on the Releases page and at `ghcr.io/leehom0123/openvpn-portal`. Minimal configuration:

```sh
createdb ovpn_portal

export DB_URL=postgres://user:pass@127.0.0.1:5432/ovpn_portal
export PKI_CA_CERT=/etc/openvpn/pki/ca.crt
export PKI_CA_KEY=/etc/openvpn/pki/private/ca.key
export PKI_CRL=/etc/openvpn/portal/crl.pem
export PKI_CCD_DIR=/etc/openvpn/ccd
export STATUS_FILE=/var/log/openvpn/status.log
export OVPN_REMOTE_HOST=vpn.example.com   # address baked into .ovpn files
export VPN_POOL_START=10.8.0.10
export VPN_POOL_END=10.8.0.250
export LISTEN=127.0.0.1:8080
export PUBLIC_URL=https://vpn.example.com

./ovpn-portal
```

The full list of environment variables is in `deploy/portal.env.example`; `deploy/docker-compose.yml` is a reference Docker setup. Database migrations run automatically at startup.

## Wiring into OpenVPN

Add four lines to the server config:

```
status /var/log/openvpn/status.log 10
status-version 2
crl-verify /etc/openvpn/portal/crl.pem
client-config-dir /etc/openvpn/ccd
```

CRL changes only take effect after a reload. The `deploy/` directory ships systemd path-unit templates (`ovpn-crl-reload.path` / `.service`) that watch the CRL file and trigger a reload. The portal skips the rewrite when the revocation set is unchanged, so no spurious reloads happen.

When OpenVPN runs in a container, the directory holding the CRL must be readable by `nobody` (`a+rX`), otherwise the reload stage fails to stat the file. The same applies to the config's key files with `user nobody` set: SIGHUP is a hard restart, and after dropping privileges OpenVPN re-reads everything the config references as `nobody` — files readable only by root make the restart exit.

To have dial-in clients resolve device domains to VPN addresses, push an internal resolver:

```
push "dhcp-option DNS <internal-resolver>"
push "dhcp-option DOMAIN <device-domain-suffix>"
```

The second line scopes it: only the device suffix queries go to that resolver, everything else keeps the client's default DNS. When the resolver is not the VPN host itself, allow port 53 from the VPN range through the firewall.

## Runtime configuration

OIDC, admin subjects, site title, device domain suffix and the traffic time zone are all edited on the admin **Settings** page and take effect immediately — no restart. Environment variables only seed the database on first start; afterwards the database wins.

## Upgrade and rollback

Upgrading means swapping the binary (or image) and restarting. Certificates, CRL, CCD files and traffic data live on disk and in the database, so stopping the portal never affects established tunnels; rolling back is installing the old binary again.

## Upgrade and rollback (v0.2 release notes)

v0.2 ships migration 0005 (users.shortname, three-segment device domains), applied automatically at startup; take a pg_dump before upgrading, and to roll back restore the dump after swapping the binary (the old build does not know the shortname column). Validation order used: integration tests (TEST_DATABASE_URL against a scratch database) → full testenv e2e (102 assertions) → manual pass of issue/rename/sessions on the live site.

## Test environment

`testenv/` is a complete throwaway stack (OpenVPN, Casdoor, auth-oauth2, two PostgreSQL instances). The E2E script dials real VPN sessions to verify the whole chain:

```sh
cd testenv
echo HOST_IP=<address VPN clients can reach> > .env
bash scripts/init-pki.sh
docker compose up -d
bash scripts/provision-casdoor.sh
bash scripts/run-e2e.sh
```

`run-e2e.sh` covers login, issue/renew/revoke, CRL import, sync retries, traffic stats and more — 102 assertions.

## DNS hook (optional)

With `DNS_HOOK_CMD` set, the portal calls the script on issue, renew, revoke and delete, passing one JSON object on stdin (operation, label, domain, IP). The script writes the record into DNS — see [DNS.md](DNS.md); `deploy/dns-hook.example.sh` is a working example.