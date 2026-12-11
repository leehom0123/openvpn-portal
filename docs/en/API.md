# API contract

Base path is same-origin `/api`. Authentication is a session cookie set at login (HttpOnly, SameSite=Lax). Every write requires the header `X-CSRF: 1` (the frontend always sends it; CSRF protection).

Errors are uniform: `{"error": {"code": "...", "message": "..."}}` with a matching HTTP status. Common codes: `unauthenticated` (401), `forbidden` (403), `not_found` (404), `conflict` (409), `invalid` (422), `quota_exceeded` (409), `disabled` (403). All timestamps are RFC3339.

## Visibility and permissions

Enforced by the backend; the frontend only renders it.

- Device write operations (rename, download, renew, revoke, delete) are allowed for the **owner or an admin** (`can_operate=true`).
- What a viewer can see is decided by their group's `visibility`: `user` (default) sees own devices only; `group` sees everyone in the same group; `everyone` sees all devices. Admins always see everything.
- Other people's devices expose only name, label/domain, VPN IP, online status, certificate status and expiry — no operations.

## Sessions and identity

| Method | Path | Description |
|---|---|---|
| GET | /api/auth/login | 302 to the OIDC authorization page; on success sets the session cookie and 302s back to `/` |
| POST | /api/auth/login-local | `{username,password}`; username may be a sub or a unique display name. 200 + session cookie on success; unknown user or wrong password both return 401 `invalid_credentials` (anti-enumeration); disabled 403. The login page only shows this channel when password accounts exist (meta.login_methods contains `local`) |
| POST | /api/account/password | `{old_password,new_password}` self-service password change (local-password accounts only, else 400 `no_local_password`); new password ≥8 chars; does not kick the session |
| POST | /api/account/shortname | `{shortname}` self-service change of the user's short domain (the namespace segment). Invalid → 422 `shortname_invalid`, taken → 409 `shortname_taken`. On success every active device is re-registered in DNS as a remove(old)/add(new) pair; certificates and configs are untouched. Response echoes the normalized value |
| POST | /api/auth/logout | Clears the session |
| GET | /api/me | Current user |

GET /api/me response:

```json
{
  "id": "uuid", "sub": "oidc-sub or local username", "name": "Alice", "email": "...",
  "role": "user|admin", "disabled": false, "shortname": "alice",
  "group": {"id": "uuid", "name": "default", "quota": 3, "visibility": "user"},
  "quota_used": 2, "has_password": false, "admin_subjects_hint": false
}
```

## Devices

| Method | Path | Description |
|---|---|---|
| GET | /api/devices?q= | Visible device list (filtered as above; q matches name/label/IP/owner name) |
| GET | /api/devices/{id} | Detail. Readable when visible; `can_operate` marks whether operations are allowed |
| POST | /api/devices | Self-service issue `{name, label?, note?, ttl_days?, transport?}`. Label derived from name when omitted; unique within the owner's namespace only. ttl_days picks certificate validity from 30/90/180/365/1095/1825/3650 (omitted = server CERT_TTL default, clamped to CA expiry; invalid -> 422 `ttl_invalid`). transport picks the .ovpn transport: `auto` (default, renders proto udp; clients fall back to TCP when a tcp4-server is unreachable over UDP) or `tcp` (pins proto tcp-client for paths where UDP is throttled/dropped; invalid -> 422 `transport_invalid`). Response includes a one-time download URL |
| PATCH | /api/devices/{id} | Edit `{name?, label?, note?}`. name changes the display name only; label replaces the first domain segment — the certificate keeps its issue-time CN (no reissue), the domain is re-registered as a remove/add pair, IP and config untouched; taken label → 409 `label_taken` |
| POST | /api/devices/{id}/renew | Renew: same label, same VPN IP, same device record, new certificate; body `{ttl_days?, transport?}` as in issue (transport omitted keeps the device current value; renew is how a device switches transport; old cert hits the CRL immediately, client must re-download the config); response includes a one-time download URL |
| POST | /api/devices/{id}/revoke | Revoke; enters the CRL and frees the quota slot |
| DELETE | /api/devices/{id} | Delete a revoked/expired device record, freeing label and IP |

Device object:

```json
{
  "id": "uuid", "name": "Work laptop", "label": "pc-01", "cn": "pc-01--<sub>",
  "domain": "pc-01.alice.ov.example.com", "vpn_ip": "10.8.0.71",
  "status": "active|revoked|expired",
  "cert_serial": "1a2b...", "not_before": "...", "not_after": "...",
  "issued_at": "...", "renewed_at": null, "revoked_at": null,
  "online": {"connected": true, "since": "...", "bytes_down": 123, "bytes_up": 45, "real_addr": "203.0.113.20:52311"},
  "owner": {"id": "uuid", "name": "Alice", "sub_visible": false},
  "mine": true, "can_operate": true
}
```

When `online.connected=false` the other online fields are null. Another user's `owner.sub` is never sent (id/name only). `bytes_down`/`bytes_up` are client-perspective: down = download, up = upload.

POST /api/devices and renew responses:

```json
{
  "device": { "...device object..." },
  "claim": {"url": "/api/downloads/<token>", "token": "...", "expires_at": "..."}
}
```

GET /api/downloads/{token}: returns the full .ovpn once (embedded `<ca>`/`<cert>`/`<key>`, private key included), MIME `application/x-openvpn-profile`; 404/410 when expired or already used. The download filename is the device name (`Content-Disposition` carries RFC5987 `filename*`, safe for non-ASCII), so browsers do not save it as .txt. Pickups are audited.

GET /api/devices/{id}/download: re-download the current profile (the server keeps the device's current .ovpn, private key included; audited).

## Traffic and dashboards

GET /api/traffic?q= → `{"items":[...],"tz":"Asia/Shanghai"}`. Rows follow device visibility; each row has base fields `{id,name,label,domain,mine,owner}`, plus — for the owner or an admin — `today/week/month:{rx,tx}` (byte totals), `online:bool`, `rate:{rx,tx}` (B/s, may be absent). Period boundaries follow the configured `traffic_tz` (effective zone echoed in `tz`): today at 00:00, this Monday at 00:00, the 1st of the month at 00:00.

GET /api/dashboard/site (admin only; regular users get 403) → `{"devices_total","active","online","today/week/month":{"rx","tx"},"rate":{"rx","tx"},"status_stale","tz"}`: site-wide device and online counts, three-period traffic totals (all registered devices), and the sum of per-device recent rates.

Accounting semantics and known limits: the data source is the OpenVPN `status-version 2` file. The portal takes diffs between adjacent snapshots and writes per-device per-minute deltas into `device_traffic` (kept 400 days, pruned daily). Therefore:

- after a portal restart or when a device first appears, up to one snapshot interval before the baseline is undercounted;
- when a reconnect or OpenVPN restart resets counters, counting resumes from the new baseline and the segment before the break is undercounted;
- up to one snapshot interval before a disconnect is undercounted; sessions shorter than one interval may be missed entirely;
- repeated snapshots (TIME not advanced) are not double-counted;
- `rate` is derived from the latest pair of valid snapshots and disappears after 2 minutes without new samples.

No management-interface disconnect hook is used — the management port serves exactly one client at a time and would contend with any other management client.

## Online sessions

Online sessions reuse the device list: `GET /api/devices?online=1&q=` (online devices only; `online.rate` carries the live rate, same rules as /api/traffic).

## Admin (role=admin)

| Method | Path | Description |
|---|---|---|
| GET | /api/admin/users?q=&group_id= | User list with `shortname`, per-status device counts and `has_password` (true = local-password account) |
| POST | /api/admin/users | `{sub,name,email?,password,group_id?,role?}` creates a local account directly (no OIDC needed); sub follows the label user-segment rules, password ≥8 chars; group defaults to the default group; duplicate name 409. The shortname is derived automatically and can be changed via PATCH afterwards |
| PATCH | /api/admin/users/{id} | `{role?, group_id?, disabled?, revoke_certificates_on_disable?, password?, shortname?}`. **Disabling pauses certificates**: all of the user's active certificates temporarily enter the CRL (dial-in refused); re-enabling removes them again, no reissue needed. `revoke_certificates_on_disable=true` additionally revokes permanently (revoked outranks the pause entry). A `password` field resets the password (kicks all of that user's sessions; SSO accounts gain a second channel this way). Disable/enable also kicks sessions and rebuilds the CRL. `shortname` changes the user's short domain (same validation as the self-service endpoint, taken → 409) |
| GET | /api/admin/groups | Group list (member count, active device total) |
| POST | /api/admin/groups | `{name, comment?, quota?, visibility?}` creates a group |
| PATCH | /api/admin/groups/{id} | Same fields; renaming the default group returns 409 |
| DELETE | /api/admin/groups/{id} | Allowed when the group is empty; default group 409 |
| GET | /api/admin/syncjobs | Outstanding CCD/DNS sync job queue |
| POST | /api/admin/syncjobs/{id}/retry | Reset to pending and run immediately |
| GET | /api/admin/audit?action=&actor=&from=&to=&limit=&offset= | Audit log, newest first |
| GET | /api/admin/settings | Runtime config; the OIDC secret is returned masked only (`has_secret` says whether one is set); `traffic_tz_effective` is the zone actually in effect |
| PUT | /api/admin/settings | Full save `{title, domain_suffix, traffic_tz, oidc:{enabled,issuer,client_id,client_secret}, admin_subjects}`. `domain_suffix` is lowercased, invalid → 422 `domain_invalid`, empty = keep old value; domains are composed live as `label.shortname.suffix`, so changing the suffix changes the displayed domain of every device (old DNS entries need reconciliation). `traffic_tz` is an IANA zone name, invalid → 422 `traffic_tz_invalid`; **omitted field = keep, explicit empty string = follow the server system zone**. `client_secret` empty = keep. `enabled=true` first runs a discovery test against the issuer; failure returns 400 `oidc_test_failed` and leaves the config unchanged |
| POST | /api/admin/settings/oidc/test | `{issuer, client_id, client_secret?}` connectivity test (not persisted; secret defaults to the stored one), success `{"ok":true}` |
| PUT | /api/admin/branding/logo | Raw image bytes as the request body; png/jpeg/gif/svg only (magic-number sniffed), ≤512KB; replaces the old logo |
| DELETE | /api/admin/branding/logo | Removes the logo (404 when none) |

Sync job object: `{"id","kind":"ccd|dns","op":"add|remove","cn","label","vpn_ip","state":"pending|error","attempts","last_error","next_try"}` (for dns jobs the `label` field holds the full domain). Issue/renew/revoke/delete/short-domain change enqueue inside the business transaction; failures retry with exponential backoff (30s×2^n, capped at 30 minutes, error state after 20 attempts). Unfinished jobs with the same kind and key (ccd by CN, dns by full domain) are overwritten by newer ones; identical labels across users never collide because their domains differ.

User/group protections: demoting or disabling the last enabled admin returns 409; deleting or renaming the default group returns 409.

User object: `{"id","sub","name","email","role","disabled","group_id","shortname","last_login_at","devices":{"active":n,"expired":n,"revoked":n}}`

Group object: `{"id","name","comment","quota","visibility","member_count","active_devices","created_at","updated_at"}`

Audit object: `{"id","ts","actor_sub","actor_name","action","target_type","target_id","target_name","detail":{},"ip"}`. Action values: `user.login` `user.logout` `device.issue` `device.renew` `device.revoke` `device.rename` `device.delete` `device.download` `user.disable` `user.enable` `user.role` `user.group` `user.revoke_all` `user.create` `user.password` `user.shortname` `group.create` `group.update` `group.delete` `settings.update` `branding.logo.update` `branding.logo.delete` `crl.import`.

## CRL import (CLI)

```
ovpn-portal import-crl --crl <existing CRL.pem> [--index <openssl ca index.txt>] [--cn-out <valid CN list output>]
```

Merges revocations from an existing EasyRSA/openssl ca setup into the portal's serial store (idempotent per serial; re-imports only skip, never overwrite), then rebuilds the portal's own CRL output. It never changes any server `crl-verify` pointer — switching that over is an ops action. The index.txt supplies per-cert expiry (expired entries leave the CRL) and the list of still-valid CNs; entries without expiry information are kept forever. Output summary: `{"entries","inserted","skipped","with_expiry","retained_forever"}`.

## Public (no login)

- GET /api/meta → `{"domain_suffix","status_updated","status_stale","title","has_logo","login_methods":["oidc","local"]}` (`domain_suffix` comes from the stored settings, falling back to env `DOMAIN_SUFFIX` for pre-settings rows; `local` appears only when password accounts exist)
- GET /api/branding/logo → site logo (when uploaded; ETagged, 404 otherwise)
- GET /pki/ca.crt → CA certificate (PEM)
- GET /pki/crl.pem → current CRL (PEM)

List responses are uniformly `{"items":[...], "total":n}`; audit paging uses `limit` (default 50, max 500) and `offset`.

## Other conventions

- Issue/renew quota concurrency is guaranteed by backend transactions (serialized per user); conflicts return `quota_exceeded`.
- Label rule: `^[a-z0-9]([a-z0-9-]{0,24}[a-z0-9])?$` (1-26 chars), `--` not allowed, unique within the owner's namespace (occupancy includes revoked-but-not-deleted records; constraint `(user_id,label)`). Certificate CN = `<label>--<sub>`.
- Shortname rule: identical character set, unique across all users. New users get one derived from their display name (slug), falling back to a sub prefix, numbered on collision. Domains are composed live, never stored, so changing a shortname re-registers DNS records without touching any certificate. Audit action `user.shortname` is written.
- Disabled users cannot log in or issue/renew; all their active certificates are paused via CRL (owner-disabled entries) and restored on re-enable.