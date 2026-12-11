# API 契约

Base 为同源 `/api`。认证是登录后的会话 Cookie（HttpOnly、SameSite=Lax）。所有写操作要求请求头 `X-CSRF: 1`（前端统一附带，防跨站伪造）。

错误统一返回 `{"error": {"code": "...", "message": "..."}}`，HTTP 状态码与语义对应。通用 code：`unauthenticated`(401)、`forbidden`(403)、`not_found`(404)、`conflict`(409)、`invalid`(422)、`quota_exceeded`(409)、`disabled`(403)。时间一律 RFC3339。

## 可见性与权限

后端强制，前端只做展示。

- 设备写操作（改名、下载、换证、吊销、删除）允许**属主或管理员**（`can_operate=true`）。
- 列表与详情的可见范围由查看者所在组的 `visibility` 决定：`user`（默认）只看到自己的设备；`group` 看到同组所有人的设备；`everyone` 看到所有人的设备。管理员永远可见全部。
- 看到别人的设备只能看到名称、label/域名、VPN IP、在线状态、状态、到期时间，不能发起任何操作。

## 会话与身份

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | /api/auth/login | 302 到 OIDC 授权页；成功后种会话 Cookie 并 302 回 `/` |
| POST | /api/auth/login-local | `{username,password}`；用户名可为 sub 或唯一的显示名。成功 200+会话 Cookie；用户不存在或口令错统一 401 `invalid_credentials`（防枚举），停用 403。仅当存在口令账号时登录页才显示此通道（meta.login_methods 含 `local`） |
| POST | /api/account/password | `{old_password,new_password}` 登录用户自助改密（仅本地口令账号，否则 400 `no_local_password`）；新口令至少 8 位；改密不踢会话 |
| POST | /api/account/shortname | `{shortname}` 登录用户自助改设备短域名（命名空间段）；非法 422 `shortname_invalid`，与他人重复 409 `shortname_taken`；成功后该用户在用设备的解析域名成对换登记（remove 旧 add 新），证书与配置不变；响应回显归一后的值 |
| POST | /api/auth/logout | 清除会话 |
| GET | /api/me | 当前用户信息 |

GET /api/me 响应：

```json
{
  "id": "uuid", "sub": "oidc-sub 或本地用户名", "name": "张三", "email": "...",
  "role": "user|admin", "disabled": false, "shortname": "zhangsan",
  "group": {"id": "uuid", "name": "default", "quota": 3, "visibility": "user"},
  "quota_used": 2, "has_password": false, "admin_subjects_hint": false
}
```

## 设备

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | /api/devices?q= | 可见设备列表（按可见性规则过滤；q 匹配名称/label/IP/属主名） |
| GET | /api/devices/{id} | 详情。可见即可读；`can_operate` 标记能否操作 |
| POST | /api/devices | 自助发证 `{name, label?, note?, ttl_days?, transport?}`。label 省略时由 name 生成，只需在属主命名空间内唯一。ttl_days 为证书有效期，可选 30/90/180/365/1095/1825/3650，省略走服务器默认 CERT_TTL，超出 CA 到期日自动钳制，非法 422 `ttl_invalid`。transport 为 .ovpn 传输协议：`auto`（缺省，渲染 proto udp，服务器 tcp4-server 时 UDP 失败自动回退 TCP）或 `tcp`（锁 proto tcp-client，应对 UDP 被运营商限速/丢包的线路），非法 422 `transport_invalid`。响应含一次性下载地址 |
| PATCH | /api/devices/{id} | 编辑 `{name?, label?, note?}`。name 只改显示名；label 换域名第一段——证书 CN 保持签发时构成不动、不重发证，域名成对重新登记（remove 旧/add 新），IP 与配置不变；note 改备注；占用 409 `label_taken` |
| POST | /api/devices/{id}/renew | 换证：同 label、同 VPN IP、同设备记录，新证书；body `{ttl_days?, transport?}` 语义同发证（transport 省略沿用设备原值，改协议走这里；旧证书即时进 CRL，客户端须重新下载配置）；响应含一次性下载地址 |
| POST | /api/devices/{id}/revoke | 吊销；进 CRL，释放配额名额 |
| DELETE | /api/devices/{id} | 删除已吊销/已过期的设备记录，释放 label 与 IP |

设备对象：

```json
{
  "id": "uuid", "name": "办公笔记本", "label": "pc-01", "cn": "pc-01--<sub>",
  "domain": "pc-01.zhangsan.ov.example.com", "vpn_ip": "10.8.0.71",
  "status": "active|revoked|expired",
  "cert_serial": "1a2b...", "not_before": "...", "not_after": "...",
  "issued_at": "...", "renewed_at": null, "revoked_at": null,
  "online": {"connected": true, "since": "...", "bytes_down": 123, "bytes_up": 45, "real_addr": "203.0.113.20:52311"},
  "owner": {"id": "uuid", "name": "张三", "sub_visible": false},
  "mine": true, "can_operate": true
}
```

`online.connected=false` 时其余在线字段为 null。他人的 `owner.sub` 不下发（仅 id/name）。`bytes_down`/`bytes_up` 是客户端视角：down=下载，up=上传。

POST /api/devices 与 renew 的响应：

```json
{
  "device": { "…设备对象…" },
  "claim": {"url": "/api/downloads/<token>", "token": "...", "expires_at": "..."}
}
```

GET /api/downloads/{token}：一次性返回 .ovpn 全文（内嵌 `<ca>`/`<cert>`/`<key>`，含私钥），MIME `application/x-openvpn-profile`；过期或已用返回 404/410。下载文件名取设备名（`Content-Disposition` 含 RFC5987 `filename*`，中文安全），避免浏览器按 text/plain 存成 .txt。领取行为进审计。

GET /api/devices/{id}/download：重新下载当前配置（服务端保存了该设备当前 .ovpn，含私钥；行为进审计）。

## 流量统计与看板

GET /api/traffic?q= → `{"items":[...],"tz":"Asia/Shanghai"}`。行按设备可见性过滤；每行基础字段 `{id,name,label,domain,mine,owner}`，属主或管理员另得 `today/week/month:{rx,tx}`（字节累计）、`online:bool`、`rate:{rx,tx}`（B/s，可缺省）。周期边界按设置 `traffic_tz`（生效时区在 `tz` 回显）：今日 0 点、本周一 0 点、本月 1 日 0 点。

GET /api/dashboard/site（仅管理员，普通用户 403）→ `{"devices_total","active","online","today/week/month":{"rx","tx"},"rate":{"rx","tx"},"status_stale","tz"}`：全站设备数/在线数、三周期流量合计（全部在册设备）、各设备最近速率之和。

统计口径与已知限制：数据源为 OpenVPN `status-version 2` 文件，门户定期取相邻快照差值，按设备×分钟增量写入 `device_traffic` 表（保留 400 天，每日清理）。因此：

- 进程重启或设备首次出现，基线前不超过一个快照周期的流量少记；
- 重连或 OpenVPN 重启使计数归零时按新基线起算，断点前一段少记；
- 断线前最后不超过一个快照周期少记，短于一个周期的会话可能整体少记；
- 重复快照（TIME 未推进）不重复计数；
- `rate` 为最近一对有效快照的差值折算，超过 2 分钟无新样本即不显示。

未采用 management 断线钩子——管理接口同一时刻只服务一个管理客户端，钩子会与门户以外的管理客户端争用。

## 在线会话

在线会话即 `GET /api/devices?online=1&q=`（同一列表端点，仅返回当前在线设备；`online.rate` 为实时速率，与 /api/traffic 同口径）。

## 管理员（role=admin）

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | /api/admin/users?q=&group_id= | 用户列表，含 `shortname`、设备各状态计数与 `has_password`（true=本地口令账号） |
| POST | /api/admin/users | `{sub,name,email?,password,group_id?,role?}` 直建本地账号（不依赖 OIDC）；sub 规则同 label 用户段，口令至少 8 位；组缺省为默认组；重名 409。shortname 自动派生，可随后 PATCH |
| PATCH | /api/admin/users/{id} | `{role?, group_id?, disabled?, revoke_certificates_on_disable?, password?, shortname?}`。**停用即暂停证书**：该用户全部在用证书临时列入 CRL（拒绝拨号），重新启用自动移出恢复，无需重发证；`revoke_certificates_on_disable=true` 则同时永久吊销（revoked 优先于暂停条目）；带 `password` 即重置口令（踢该用户全部会话，SSO 账号借此加设口令变双通道）；停用/启用同时踢会话并重建 CRL；`shortname` 代改短域名（校验与自助接口相同，占用 409） |
| GET | /api/admin/groups | 组列表（含人数、活跃设备总数） |
| POST | /api/admin/groups | `{name, comment?, quota?, visibility?}` 建组 |
| PATCH | /api/admin/groups/{id} | 同上字段，改配额/可见范围；默认组改名返回 409 |
| DELETE | /api/admin/groups/{id} | 组内无人时可删；默认组返回 409 |
| GET | /api/admin/syncjobs | 未完成的 CCD/DNS 同步任务队列 |
| POST | /api/admin/syncjobs/{id}/retry | 重置为待重试并立即执行 |
| GET | /api/admin/audit?action=&actor=&from=&to=&limit=&offset= | 审计日志，倒序 |
| GET | /api/admin/settings | 运行配置；OIDC secret 只回掩码（`has_secret` 标记是否已设）；`traffic_tz_effective` 为实际生效时区 |
| PUT | /api/admin/settings | 全量保存 `{title, domain_suffix, traffic_tz, oidc:{enabled,issuer,client_id,client_secret}, admin_subjects}`。`domain_suffix` 小写归一、非法 422 `domain_invalid`、留空=保持旧值；域名实时按 `label.shortname.后缀` 拼接，后缀修改改变全部设备的展示域名，DNS 侧旧记录需由对账清理；`traffic_tz` 为 IANA 时区名，非法 422 `traffic_tz_invalid`，**字段缺省=保持旧值，显式空串=改为跟随服务器系统时区**；`client_secret` 留空=保持旧值；`enabled=true` 先对 issuer 做 discovery 测试，失败返回 400 `oidc_test_failed` 且原配置不变 |
| POST | /api/admin/settings/oidc/test | `{issuer, client_id, client_secret?}` 连通性测试（不落库），成功 `{"ok":true}` |
| PUT | /api/admin/branding/logo | 请求体为图片原始字节；限 png/jpeg/gif/svg（魔数嗅探）≤512KB；覆盖旧图 |
| DELETE | /api/admin/branding/logo | 删除 logo（无图时 404） |

同步任务对象：`{"id","kind":"ccd|dns","op":"add|remove","cn","label","vpn_ip","state":"pending|error","attempts","last_error","next_try"}`（dns 任务的 `label` 列存完整域名）。发证/换证/吊销/删除/改短域名在业务事务内入队，失败按指数退避（30s×2^n，封顶 30 分钟，20 次后置 error）；同类别同键（ccd 按 CN、dns 按完整域名）的未完成任务会被新任务覆盖，跨用户同 label 因域名不同互不干扰。

用户/组保护：最后一名启用管理员降权或停用返回 409；默认组删除/改名返回 409。

用户对象：`{"id","sub","name","email","role","disabled","group_id","shortname","last_login_at","devices":{"active":n,"expired":n,"revoked":n}}`

组对象：`{"id","name","comment","quota","visibility","member_count","active_devices","created_at","updated_at"}`

审计对象：`{"id","ts","actor_sub","actor_name","action","target_type","target_id","target_name","detail":{},"ip"}`。action 取值：`user.login` `user.logout` `device.issue` `device.renew` `device.revoke` `device.rename` `device.delete` `device.download` `user.disable` `user.enable` `user.role` `user.group` `user.revoke_all` `user.create` `user.password` `user.shortname` `group.create` `group.update` `group.delete` `settings.update` `branding.logo.update` `branding.logo.delete` `crl.import`。

## CRL 导入（CLI）

```
ovpn-portal import-crl --crl <既有CRL.pem> [--index <openssl ca index.txt>] [--cn-out <有效CN名单输出>]
```

把存量 EasyRSA/openssl ca 体系的吊销记录并入门户序列库（按序列幂等，重复导入只跳过不覆盖），随后重建门户自身的 CRL 输出。不改任何服务端 `crl-verify` 指向，切换属运维动作。index.txt 用于补齐每台证到期时间（到期后条目退出 CRL）与输出仍有效 CN 名单；无到期信息的条目按永不过期保留。输出摘要：`{"entries","inserted","skipped","with_expiry","retained_forever"}`。

## 公共（无需登录）

- GET /api/meta → `{"domain_suffix","status_updated","status_stale","title","has_logo","login_methods":["oidc","local"]}`（`domain_suffix` 以设置页入库值为准，旧配置行回退 env `DOMAIN_SUFFIX`；`local` 仅在存在已设口令的账号时出现）
- GET /api/branding/logo → 站点 logo（已上传时；带 ETag，未上传 404）
- GET /pki/ca.crt → CA 证书（PEM）
- GET /pki/crl.pem → 当前 CRL（PEM）

列表类响应统一为 `{"items":[...], "total":n}`；审计分页用 `limit`（默认 50，最大 500）与 `offset`。

## 其它约定

- 发证/换证的并发配额控制由后端事务保证（同一用户串行），冲突返回 `quota_exceeded`。
- label 规则：`^[a-z0-9]([a-z0-9-]{0,24}[a-z0-9])?$`（1-26 位），不允许 `--`，在属主命名空间内唯一（占用含已吊销未删除记录），约束为 `(user_id,label)`。证书 CN=`<label>--<sub>`。
- shortname（用户短域名）规则与 label 相同且全局唯一；新用户首登/直建时按显示名 slug 派生，退化取 sub 前缀，占用加序号。域名实时拼接不落库，改短域名不重发任何证书。审计 action 增加 `user.shortname`。
- 停用用户：无法登录门户、不能发证/换证；全部在用证书自动暂停拨号（CRL owner-disabled 条目），重新启用即恢复。