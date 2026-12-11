# DNS hook for device names

A device domain `<label>.<shortname>.<suffix>` points at that device's fixed VPN IP. The label is fixed at issue time and unique within its owner's namespace; the shortname is the owner's short domain, unique across all users. Two levels of uniqueness keep device domains globally unique, so different users may reuse the same label. Certificates do not embed the domain: when a user changes their short domain, the portal emits a paired `remove(old domain)` / `add(new domain)` per active device — certificates and client configs are untouched. The dial-in entry domain keeps pointing at the OpenVPN server and never changes per device.

It helps to have the suffix in both public and internal DNS: a public A record for the dial-in entry, and an internal zone authoritative for device records (A → VPN address). Internal resolution then uses the internal authority while the outside world sees the public A record. A wildcard (`*.suffix` → entry IP) is optional.

## Mechanism

On issue, renew, revoke, delete and short-domain changes, the portal calls `DNS_HOOK_CMD` with one JSON object on stdin:

```json
{"op":"add|remove","label":"pc-01","domain":"pc-01.alice.ov.example.com","vpn_ip":"10.8.0.10","ts":"..."}
```

The hook script stays under ten lines. Two common implementations:

1. **nsupdate** (RFC 2136): the DNS server allows updates for the zone with a TSIG key; the script feeds `update add|delete <domain> 300 A <ip>` + `send`.
2. **DNS API** (AdGuard Home, CoreDNS etcd plugin, router DNS interfaces, …): a single PUT/POST.

## Notes

- Idempotent: add overwrites the old value; a failed remove is not an error (swallow the 404 when the record is already gone).
- TTL of 300 s or less, so a device that is deleted and re-issued with a new IP leaves no stale record.
- The portal does not replay records after a restart — the database is the truth. If hook runs were missed, reconcile once (select all active devices and re-add).