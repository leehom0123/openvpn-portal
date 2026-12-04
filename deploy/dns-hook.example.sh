#!/usr/bin/env bash
# DNS 钩子示例：门户在发证/换证/吊销/删除时同步调用（env DNS_HOOK_CMD 指向本脚本）。
# stdin 收一行 JSON：{"op":"add|remove","label":"..","domain":"<label>.<suffix>",
#                    "vpn_ip":"..","ts":".."}
# 示例实现为写 dnsmasq addn-hosts 后 HUP；生产可改为调用 DNS API 或触发收敛服务。
set -euo pipefail
rec="$(cat)"
op="$(printf '%s' "$rec" | sed -n 's/.*"op":"\([a-z]*\)".*/\1/p')"
domain="$(printf '%s' "$rec" | sed -n 's/.*"domain":"\([^"]*\)".*/\1/p')"
ip="$(printf '%s' "$rec" | sed -n 's/.*"vpn_ip":"\([^"]*\)".*/\1/p')"
HOSTS=/etc/hosts.dnsmasq-vpn
case "$op" in
  add)
    grep -v "^[^ ]* ${domain}\$" "$HOSTS" 2>/dev/null | grep -v '^[^ ]*$' > "${HOSTS}.tmp" || true
    echo "$ip $domain" >> "${HOSTS}.tmp"
    mv "${HOSTS}.tmp" "$HOSTS"
    ;;
  remove)
    grep -v " ${domain}\$" "$HOSTS" > "${HOSTS}.tmp" 2>/dev/null || : > "${HOSTS}.tmp"
    mv "${HOSTS}.tmp" "$HOSTS"
    ;;
esac
systemctl kill -s HUP dnsmasq.service 2>/dev/null || true
