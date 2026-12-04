# 设备域名 DNS 登记

设备短域名 `<label>.<后缀>` 指向该设备的固定 VPN IP，label 是发证时确定、全局唯一、不随换证变化的设备短名。拨号入口域名保持指向 OpenVPN 服务器，不随设备变化。

建议后缀域名在公网/内网 DNS 同时存在：公网 A 记录指拨号入口，内网 zone 由内部 DNS 权威接管，设备记录指向各自的 VPN 地址。泛解析（`*.后缀` → 入口 IP）按需。

## 机制

门户在发证、换证、吊销、删除时调用 `DNS_HOOK_CMD`，stdin 收到一条 JSON：

```json
{"op":"add|remove","label":"pc-01","domain":"pc-01.ov.example.com","vpn_ip":"10.8.0.10","ts":"..."}
```

钩子脚本十行以内，两种常见实现任选：

1. **nsupdate**（RFC 2136）：DNS 服务器对 zone 开 allow-update + TSIG key，脚本喂 `update add|delete <domain> 300 A <ip>` + `send`。
2. **DNS API**（AdGuard Home、CoreDNS etcd 插件、路由器 DNS 接口等）：一条 PUT/POST。

## 要点

- 幂等：add 覆盖旧值；remove 失败不报错（记录已不在时吞掉 404）。
- TTL 建议不超过 300 秒，设备删除重发换 IP 时不留残值。
- 门户重启不回放记录：真相在数据库，钩子漏跑用一次性对账（查出全部 active 设备重新 add）补齐。