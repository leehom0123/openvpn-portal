# 设计说明

## 身份链

门户登录和拨号验证是两段相互独立的 OIDC，可以指向同一个 provider：

1. 门户登录：浏览器 → OIDC 授权码流 → 门户会话 Cookie。
2. 拨号登录（可选）：OpenVPN 客户端 → openvpn-auth-oauth2 → 浏览器授权 → 认证结果回注隧道。

关联锚点是 OIDC 的 `sub`：门户 users.sub；设备证书 CN=`<label>--<sub>`。label 不含 `--` 且在属主命名空间内唯一，shortname（用户短域名）全局唯一，CN 后缀匹配即把证书绑定到人；证书由门户 CA 签发，客户端无法伪造 CN。

## 权限模型

- 设备写操作（下载、改名、换证、吊销、删除）允许属主或管理员。管理员代管走同一套接口，审计记实际操作者。
- 可见范围按查看者所在组的 visibility：`user` 仅自己（默认）、`group` 同组、`everyone` 全员；管理员恒可见全部。可见不等于可操作：他人设备只暴露名称、label/域名、VPN IP、在线状态、状态与到期时间。
- 停用用户：拒绝登录与发证/换证（事务内复核，防旧页面并发），在用证书列入 CRL 暂停拨号，重新启用即恢复。

## 配额与状态机

配额按组计，统计「有效设备」（`status='active'` 且证书未过期），与连接数无关。发证事务：锁用户行 → 查组配额 → 计数 → 分配地址 → 落证书/令牌/审计，同一用户发证串行；跨用户地址冲突靠唯一约束加整笔重试。

状态流转：active 可换证（不换设备身份，label/域名/IP 保持）；吊销或过期释放名额；过期设备换证重新占用名额；已吊销设备可删除记录，但证书序列留在序列库，CRL 条目保留到证书自然到期。

## PKI

客户端证书在门户进程内签发（crypto/x509，RSA-3072，默认一年）。CA 私钥只在门户主机文件系统上，不暴露给浏览器。

CRL 由门户全量重建：任何吊销/暂停变更即时重写，另有定时兜底；内容没变时跳过写盘（避免触发无谓的 reload）。与存量 EasyRSA 兼容：`import-crl` 把既有吊销记录并入序列库，CA 证书/私钥直接指向既有 PKI 目录即可，门户不写 index.txt——吊销真相在门户数据库和它输出的 CRL 里。

## 固定 IP、域名、在线状态

每台设备从池内分配固定地址，写 CCD 文件 `ifconfig-push`（按 CN 命名，OpenVPN 原生读取，无需门户参与转发）。域名 = `<label>.<shortname>.<设置的后缀>`，实时拼接不落库：用户改短域名或改设备 label 时，名下受影响设备成对发出 remove/add 给 DNS 钩子，证书与配置不动（见 DNS.md）。label 与 shortname 可改而 CN 不可改——CN 是签发时定形的内部标识（`签发时label--sub`），只服务 CCD 文件名与身份匹配，与当前展示域名解耦。

在线状态读 `status-version 2` 状态文件，解析 CLIENT_LIST/ROUTING_TABLE 按 CN 对号，连接时长、流量、真实地址都直接可用。流量统计的口径与少记限制见 API.md「流量统计与看板」。

## 一次性领取（含私钥）

私钥在门户生成，完整 .ovpn 先入下载令牌表（随机 256bit 令牌只存哈希，默认 15 分钟有效），领取一次即失效；用户拿到配置即可导入 OpenVPN Connect，没有额外安装步骤。当前有效配置同时存在设备记录上，供属主重新下载——服务端保存私钥，数据库访问权限即密钥边界。

## 拨号验证的客户端限制

webauth 流程由 OpenVPN **客户端**上报 `IV_SSO=webauth` 触发。社区版 CLI 客户端不上报这个字段，auth-oauth2 对不上报者一律拒绝且无开关。因此拨号 OIDC 验证要求 webauth 客户端：OpenVPN Connect、Tunnelblick、Viscosity、openvpn3-linux（OpenVPN Connect 没有 Linux 版，Linux 用 openvpn3-linux）。不用 OIDC 拨号验证时，证书直连即可，不需要 auth-oauth2。