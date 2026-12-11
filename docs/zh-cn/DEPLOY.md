# 部署

门户是一个 Go 单二进制，前端内嵌在二进制里，数据存在 PostgreSQL。启动后在同一端口提供网页和 API，通常只监听 127.0.0.1，放在反向代理后面。

## 准备

- OpenVPN 2.6 及以上，开启 `status-version 2` 并把状态每 10 秒写入文件（`status <文件> 10`）。流量统计和在线状态都读这个文件，落盘周期调大，少记窗口会同步变大。
- PostgreSQL 12 以上，建一个空库。
- 门户进程能读 CA 证书和私钥、CCD 目录、status 文件；`PKI_CRL` 指向的路径门户可写。
- 可选：openvpn-auth-oauth2（拨号 OIDC 验证）、DNS 钩子脚本（设备域名自动登记）。

## 安装

二进制或镜像均可（Releases 页与 `ghcr.io/leehom0123/openvpn-portal`）。最小配置：

```sh
createdb ovpn_portal

export DB_URL=postgres://user:pass@127.0.0.1:5432/ovpn_portal
export PKI_CA_CERT=/etc/openvpn/pki/ca.crt
export PKI_CA_KEY=/etc/openvpn/pki/private/ca.key
export PKI_CRL=/etc/openvpn/portal/crl.pem
export PKI_CCD_DIR=/etc/openvpn/ccd
export STATUS_FILE=/var/log/openvpn/status.log
export OVPN_REMOTE_HOST=vpn.example.com   # 写入 .ovpn 的连接地址
export VPN_POOL_START=10.8.0.10
export VPN_POOL_END=10.8.0.250
export LISTEN=127.0.0.1:8080
export PUBLIC_URL=https://vpn.example.com

./ovpn-portal
```

全部环境变量见 `deploy/portal.env.example`。Docker 部署参考 `deploy/docker-compose.yml`。数据库迁移在启动时自动执行。

## 接入 OpenVPN

服务端配置加四行：

```
status /var/log/openvpn/status.log 10
status-version 2
crl-verify /etc/openvpn/portal/crl.pem
client-config-dir /etc/openvpn/ccd
```

CRL 变更需要 reload 才生效。`deploy/` 附有 systemd path 单元模板（`ovpn-crl-reload.path` / `.service`）：监听 CRL 文件变化并触发 reload。门户在吊销集合没有变化时不重写文件，所以不会误触发。

OpenVPN 跑在容器里时，CRL 所在目录要对 nobody 可读（`a+rX`），否则 reload 阶段 stat 文件会失败。conf 里有 `user nobody` 时注意：SIGHUP 是 hard restart，重启后以 nobody 重读配置引用的全部密钥文件，这些文件若只限 root 可读，reload 会让 OpenVPN 直接退出。

要让拨入客户端把设备域名解析到 VPN 地址，服务端加两行推送：

```
push "dhcp-option DNS <内网 DNS 地址>"
push "dhcp-option DOMAIN <设备域名后缀>"
```

第二行做分流，只有设备后缀的查询走这台 DNS，其余域名仍走客户端本地解析。DNS 服务器与 VPN 段不同机时，防火墙要放行 VPN 段到它的 53 端口。

## 运行配置

OIDC、管理员 sub、站点标题、设备域名后缀、流量统计时区都在管理界面的「设置」页在线修改，保存即生效，不需要重启。环境变量只用于数据库首次初始化时做种子，之后以库为准。

## 升级与回退

升级就是换二进制（或镜像）重启。证书、CRL、CCD、流量数据都在磁盘和数据库里，停掉门户不影响已建立的拨号，回退装回旧二进制即可。

## 升级与回退（v0.2 发布记录）

v0.2 引入迁移 0005（users.shortname 与设备域名三段化），升级即自动执行；上线前备份整库（pg_dump），回退 = 换回旧二进制 + 还原备份（旧版不认识 shortname 列，回退必须在还原备份之后）。生产验证顺序：集成测试（TESTDATABASE_URL 指向临时库）→ testenv 全量 e2e（102 项断言）→ web 站点人工过一遍发证/改名/在线会话。

## 测试环境

`testenv/` 是一套用完即弃的完整栈（OpenVPN、Casdoor、auth-oauth2、两套 PostgreSQL），E2E 脚本会真实拨号验证全链路：

```sh
cd testenv
echo HOST_IP=<VPN 客户端可达的本机地址> > .env
bash scripts/init-pki.sh
docker compose up -d
bash scripts/provision-casdoor.sh
bash scripts/run-e2e.sh
```

`run-e2e.sh` 覆盖登录、发证、换证、吊销、CRL 导入、同步重试、流量统计等 102 项断言。

## DNS 钩子（可选）

设置 `DNS_HOOK_CMD` 后，发证、换证、吊销、删除都会调用该脚本，stdin 收到一条 JSON（操作类型、label、域名、IP）。脚本负责把记录写进 DNS，写法见 [DNS.md](DNS.md)，`deploy/dns-hook.example.sh` 是演示。