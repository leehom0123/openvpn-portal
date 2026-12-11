# openvpn-portal

[English](README.md) | 简体中文

自托管的 OpenVPN 服务端 Web 门户：用户自助签发和管理自己的客户端证书，支持
OIDC 单点登录（也可用本地口令），吊销无需外部 CA 流程，并提供按设备的流量看板。
整体就是一个 Go 单二进制，数据存放在 PostgreSQL。

总看板（管理员，全站汇总）：

![总看板](docs/screenshots/dashboard-site-zh.png)

流量统计（按设备）：

![流量统计](docs/screenshots/traffic-zh.png)

设置页（统计时区下拉，默认跟随服务器；设备域名后缀）：

![设置](docs/screenshots/settings-tz-zh.png)

![手机端流量](docs/screenshots/traffic-375-zh.png)

## 功能

- **证书自助。** 用户在浏览器里签发 `.ovpn`（一次性下载链接，内嵌证书+私钥）、
  到期前换证、设备丢失即吊销。每设备独立 CN，证书默认一年。
- **秒级生效的吊销。** CRL 由门户接管：吊销（以及**停用即暂停**——停用账号会把
  其全部在用证书列入 CRL，重新启用自动移出、无需重发证）写入 `crl.pem`，
  systemd path 单元（仓库附模板）监听文件变化并 reload OpenVPN。不跑
  `easyrsa`、不重启服务；既有 EasyRSA 吊销可用 `ovpn-portal import-crl` 并入。
- **每设备固定 VPN IP + 名字解析。** client-config-dir 条目由门户数据库生成，
  同一设备始终拿到同一 IP；可选 DNS 钩子（`DNS_HOOK_CMD`）在签发/吊销时登记
  `<label>.<后缀>` 记录。
- **单点登录。** 任意 OIDC provider（Keycloak、Authentik、Casdoor 等），另可选
  本地口令账号（Argon2id）。按 sub 预置管理员。
- **用户 / 组 / 配额 / 可见性。** 组级设备配额与三种可见范围（本人/同组/全员）；
  管理员可代管任意设备（改名、换证、吊销、重新下载）。
- **流量看板。** 实时上下行速率与今日/本周/本月累计：由 OpenVPN status 快照
  （相邻 `status-version 2` 差值）折算成分钟增量入库；周期边界时区可在设置页
  修改，默认跟随服务器时区。
- **审计与同步队列。** 所有操作留审计；CCD/DNS 副作用入队执行、指数退避，
  失败可在管理页看到并重试。

界面为响应式（Ant Design Vue），中/英双语，手机端自动切卡片布局。

## 快速开始

Releases 页提供 Linux 二进制（amd64/arm64）压缩包与 GHCR 多架构镜像
`ghcr.io/leehom0123/openvpn-portal`。

```bash
# 1. 解包 release 或用镜像；建库
createdb ovpn_portal

# 2. 指向 OpenVPN 服务端的 PKI 与状态文件
export DB_URL=postgres://user:pass@127.0.0.1:5432/ovpn_portal
export PKI_CA_CERT=/etc/openvpn/pki/ca.crt
export PKI_CA_KEY=/etc/openvpn/pki/private/ca.key
export PKI_CRL=/etc/openvpn/portal/crl.pem
export PKI_CCD_DIR=/etc/openvpn/ccd
export STATUS_FILE=/var/log/openvpn/status.log
export OVPN_REMOTE_HOST=vpn.example.com   # 写入 .ovpn 的连接地址
export VPN_POOL_START=10.8.0.10 VPN_POOL_END=10.8.0.250
export LISTEN=127.0.0.1:8080 PUBLIC_URL=https://vpn.example.com

./ovpn-portal
```

OpenVPN 服务端接入（完整清单见 [docs/zh-cn/DEPLOY.md](docs/zh-cn/DEPLOY.md)）：

```
# server.conf
status /var/log/openvpn/status.log 10
status-version 2
crl-verify /etc/openvpn/portal/crl.pem
client-config-dir /etc/openvpn/ccd
```

OIDC、管理员 sub、站点标题、设备域名后缀、统计时区都在管理“设置”页在线修改，
无需重启。`deploy/` 目录附 `portal.env.example`、参考 `docker-compose.yml` 与
`ovpn-crl-reload.{path,service}` 模板。

## 测试环境

一套用完即弃的完整栈（OpenVPN、Casdoor OIDC、auth-oauth2、PostgreSQL、
三种 DNS/CA 模式），E2E 脚本会真实拨号验证：

```bash
cd testenv
echo HOST_IP=127.0.0.1 > .env        # VPN 客户端可达的地址
bash scripts/init-pki.sh
docker compose up -d
bash scripts/provision-casdoor.sh
bash scripts/run-e2e.sh              # 92+ 断言，含真实拨号
```

## 文档

| 文件 | 内容 |
|---|---|
| [docs/zh-cn/DESIGN.md](docs/zh-cn/DESIGN.md) | 架构、安全模型、取舍 |
| [docs/zh-cn/API.md](docs/zh-cn/API.md) | 全部 HTTP 接口、错误码、流量统计口径与限制 |
| [docs/zh-cn/DEPLOY.md](docs/zh-cn/DEPLOY.md) | 生产部署、CRL reload 接线、升级与回滚 |
| [docs/zh-cn/DNS.md](docs/zh-cn/DNS.md) | 设备域名 DNS 钩子设计 |

## 已知限制

- 流量是采样而非计量：连接/重连/断线前后不足一个 status 快照周期（默认 10 秒）
  的区间可能少记，详见 docs/zh-cn/API.md「流量统计与看板」。
- 仅支持 OpenVPN 2.6+（`status-version 2` + 文件式 `crl-verify`）；
  一个门户实例管理一台 OpenVPN 服务器。

## 许可

MIT © 2026 Hong Li (李宏)
