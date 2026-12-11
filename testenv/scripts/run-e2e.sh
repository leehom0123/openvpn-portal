#!/bin/bash
# E2E：门户 API + OIDC 登录 + 拨号认证绑定 + CRL 生效 全链路脚本化验证。
# 在 testenv 目录内以 root/bit 执行：bash scripts/run-e2e.sh
set -uo pipefail
cd "$(dirname "$0")/.."
PORTAL=http://10.66.1.33:18870
CASDOOR=http://10.66.1.33:18892
NET=ovpn-portal-testenv_default
IMG=ovpn-portal-testenv-openvpn:latest
OVPN=ovpn-portal-testenv-openvpn-1
PASS=0; FAIL=0
log(){ printf '\n\033[1m== %s\033[0m\n' "$*"; }
ok(){ echo "PASS: $*"; PASS=$((PASS+1)); }
bad(){ echo "FAIL: $*"; FAIL=$((FAIL+1)); }
jarc(){ echo "/tmp/e2e-$1.jar"; }
jq() { python3 -c "$1"; }
authurl(){ # 从客户端或 auth-oauth2 日志提取认证链接
  docker logs "$1" 2>&1 | grep -oE 'http://10\.66\.1\.33:19090/oauth2/start[^ "]*' | head -1
}
docker rm -f e2e-client e2e-client2 e2e-client3 e2e-legacy e2e-client4 >/dev/null 2>&1
rm -f /tmp/e2e-*.jar status/dns-records.jsonl /tmp/alice*.ovpn /tmp/legacy-* /tmp/bob1.ovpn /tmp/bobpc.ovpn /tmp/rollback.ovpn /tmp/ca-e2e.crt /tmp/mock-url.txt
rm -f pki/legacy/dns-fail

log "=== 0. 重置门户库（保证可重复运行）"
docker compose build openvpn >/dev/null 2>&1   # server.conf 变更要进镜像（缓存命中时很快）
docker compose up -d openvpn >/dev/null 2>&1   # 配置变了才实际会重建容器
docker exec ovpn-portal-testenv-pg-1 psql -U portal -d portal -q \
  -c 'drop schema public cascade; create schema public'
docker restart ovpn-portal-testenv-portal-1 >/dev/null; sleep 2

log "=== 1. Casdoor 登录三个测试账号"
# 口令从 provision 的 add_user 载荷提取，避免字面量被工具显示层打码污染
CASDOOR_PW=$(grep -oP '(?<="password\\":\\")[^"\\]+' scripts/provision-casdoor.sh | tail -1)
[ -n "$CASDOOR_PW" ] || { bad "无法从 provision 脚本提取测试口令"; exit 1; }
for u in portal-admin alice bob; do
  R=$(curl -s -c "$(jarc $u)" -X POST "$CASDOOR/api/login" -H 'Content-Type: application/json' \
    --data "{\"organization\":\"vpn-test\",\"application\":\"vpn-test-app\",\"username\":\"$u\",\"password\":\"$CASDOOR_PW\",\"name\":\"$u\",\"type\":\"login\"}")
  echo "$R" | grep -q '"status":"ok"' && ok "$u 已登录 Casdoor" || { bad "$u Casdoor 登录失败: $R"; exit 1; }
done

log "=== 2. 门户 OIDC 登录"
for u in alice bob portal-admin; do
  curl -sf -L -b "$(jarc $u)" -c "$(jarc $u)" "$PORTAL/api/auth/login" -o /tmp/e2e-home.html
  grep -q 'id="app"' /tmp/e2e-home.html && ok "$u 门户登录成功（回到首页）" || bad "$u 门户登录失败"
  grep -q ovpn_sess "$(jarc $u)" || bad "$u 缺少会话 Cookie"
done
ME=$(curl -sf -b "$(jarc alice)" "$PORTAL/api/me")
echo "$ME" | grep -q '"sub"' && ok "/api/me 返回身份与 sub" || bad "/api/me: $ME"
echo "$ME" | grep -q '"quota_used"' && ok "/api/me 含配额" || bad "/api/me 缺配额"
# Casdoor sub 是 UUID：ADMIN_SUBJECTS 写配置不现实，首装用 SQL 引导（生产可先登录一次拿 sub 再写配置）
SUB=$(echo "$ME" | jq 'import json,sys;print(json.load(sys.stdin)["sub"])')
docker exec ovpn-portal-testenv-pg-1 psql -U portal -d portal -q \
  -c "update groups set quota=50; update users set role='admin' where sub in (select sub from users where name='portal-admin')"
ADMINME=$(curl -sf -b "$(jarc portal-admin)" "$PORTAL/api/me")
echo "$ADMINME" | grep -q '"role":"admin"' && ok "portal-admin 升为管理员" || bad "管理员角色缺失: $ADMINME"

log "=== 3. 自助发证 + 一次性下载"
ISS=$(curl -sf -b "$(jarc alice)" -H 'X-CSRF: 1' -H 'Content-Type: application/json' \
  -X POST "$PORTAL/api/devices" --data '{"name":"ThinkPad X1"}')
CN=$(echo "$ISS" | jq 'import json,sys;d=json.load(sys.stdin);print(d["device"]["cn"])')
IP=$(echo "$ISS" | jq 'import json,sys;d=json.load(sys.stdin);print(d["device"]["vpn_ip"])')
TOKEN=$(echo "$ISS" | jq 'import json,sys;d=json.load(sys.stdin);print(d["claim"]["token"])')
DEV=$(echo "$ISS" | jq 'import json,sys;d=json.load(sys.stdin);print(d["device"]["id"])')
OLD_SERIAL=$(echo "$ISS" | jq 'import json,sys;d=json.load(sys.stdin);print(d["device"]["cert_serial"])')
grep -qE '^thinkpad-x1--[0-9a-f-]{36}$' <<<"$CN" && ok "发证成功 CN=$CN IP=$IP" || { bad "发证响应: $ISS"; exit 1; }
[ -f "pki/ccd/$CN" ] && grep -q "ifconfig-push $IP" "pki/ccd/$CN" && ok "CCD 固定 IP 文件已写入" || bad "CCD 文件缺失或地址不符"
curl -sf -o /tmp/alice1.ovpn "$PORTAL/api/downloads/$TOKEN" && ok "领取下载成功" || bad "领取失败"
sed -i 's/^remote .*/remote openvpn 11945/' /tmp/alice1.ovpn
grep -q 'PRIVATE KEY' /tmp/alice1.ovpn && ok "下载配置含私钥" || bad "配置缺私钥"
grep -q 'BEGIN CERTIFICATE' /tmp/alice1.ovpn && ok "配置含证书链" || bad "配置缺证书"
CODE=$(curl -s -o /dev/null -w '%{http_code}' "$PORTAL/api/downloads/$TOKEN")
[ "$CODE" = 404 ] && ok "领取链接一次性（二次 404）" || bad "二次领取返回 $CODE"
grep -q '"op": *"add"' status/dns-records.jsonl && ok "DNS 钩子记录 add" || bad "DNS 钩子未触发"

log "=== 3a. 短域名：三段域名、自助改名与 DNS 换登记"
ASN=$(echo "$ME" | jq 'import json,sys;print(json.load(sys.stdin)["shortname"])')
[ -n "$ASN" ] && ok "/api/me 含 shortname（派生值 $ASN）" || bad "/api/me 缺 shortname"
echo "$ISS" | grep -qE '"domain": ?"thinkpad-x1\.'"$ASN"'\.ov\.gzbit\.cn"' \
  && ok "设备域名 = 标签.短域名.后缀" || bad "域名格式不符: $ISS"
CODE=$(curl -s -o /dev/null -w '%{http_code}' -b "$(jarc alice)" -H 'X-CSRF: 1' -H 'Content-Type: application/json' \
  -X POST "$PORTAL/api/account/shortname" --data '{"shortname":"Bad--Name"}')
[ "$CODE" = 422 ] && ok "非法短域名 422" || bad "非法短域名返回 $CODE"
ASN2=alice-laptop
curl -sf -b "$(jarc alice)" -H 'X-CSRF: 1' -H 'Content-Type: application/json' \
  -X POST "$PORTAL/api/account/shortname" --data "{\"shortname\":\"$ASN2\"}" >/dev/null \
  && ok "自助改短域名成功" || bad "改短域名失败"
curl -sf -b "$(jarc alice)" "$PORTAL/api/devices" | grep -qE '"domain": ?"thinkpad-x1\.'"$ASN2"'\.ov\.gzbit\.cn"' \
  && ok "在用设备域名即时跟随新短域名" || bad "域名未跟随短域名"
grep -qE '"domain": ?"thinkpad-x1\.'"$ASN"'\.ov\.gzbit\.cn".*"op": ?"remove"' status/dns-records.jsonl \
  && ok "DNS：旧域名注销指令已发" || bad "旧域名 remove 未发"
grep -qE '"domain": ?"thinkpad-x1\.'"$ASN2"'\.ov\.gzbit\.cn".*"op": ?"add"' status/dns-records.jsonl \
  && ok "DNS：新域名登记指令已发" || bad "新域名 add 未发"
# 编辑域名标签：换 label 只动域名与登记，CN/序列不变（不重发证）
curl -sf -b "$(jarc alice)" -H 'X-CSRF: 1' -H 'Content-Type: application/json' \
  -X PATCH "$PORTAL/api/devices/$DEV" --data '{"label":"think"}' >/dev/null \
  && ok "改域名标签成功" || bad "改 label 失败"
curl -sf -b "$(jarc alice)" "$PORTAL/api/devices/$DEV" | grep -qE '"domain": ?"think\.'"$ASN2"'\.ov\.gzbit\.cn"' \
  && ok "label 改后域名更新" || bad "label 改后域名未更新"
curl -sf -b "$(jarc alice)" "$PORTAL/api/devices/$DEV" | grep -q "\"cn\": *\"thinkpad-x1--" \
  && ok "label 改后证书 CN 保持签发形态（未重发证）" || bad "CN 意外变化"

log "=== 4. 可见性与操作权限（组可见性默认=同用户）"
BOBDEV=$(curl -sf -b "$(jarc bob)" "$PORTAL/api/devices" | jq 'import json,sys;print(len(json.load(sys.stdin)["items"]))')
[ "$BOBDEV" = 0 ] && ok "bob（同用户可见）看不到 alice 设备" || bad "bob 看到 $BOBDEV 台"
ISSB=$(curl -sf -b "$(jarc bob)" -H 'X-CSRF: 1' -H 'Content-Type: application/json' \
  -X POST "$PORTAL/api/devices" --data '{"name":"Bob PC","label":"bob-pc"}')
DEVB=$(echo "$ISSB" | jq 'import json,sys;d=json.load(sys.stdin);print(d["device"]["id"])')
ADMLIST=$(curl -sf -b "$(jarc portal-admin)" "$PORTAL/api/devices")
echo "$ADMLIST" | grep -q ThinkPad && echo "$ADMLIST" | grep -q bob-pc && ok "管理员可见全部设备" || bad "管理员列表缺失: $ADMLIST"
OPERABLE=$(echo "$ADMLIST" | jq 'import json,sys;d=json.load(sys.stdin)["items"];print(sum(1 for i in d if i["can_operate"]))')
[ "$OPERABLE" -ge 2 ] && ok "管理员对他人设备有操作权限（can_operate=true）" || bad "can_operate 未放开: $OPERABLE"
# 代管靶设备用完即删，ThinkPad/bob-pc 留给后续拨号链路
ISSD=$(curl -sf -b "$(jarc bob)" -H 'X-CSRF: 1' -H 'Content-Type: application/json' \
  -X POST "$PORTAL/api/devices" --data '{"name":"代管靶机","label":"admin-op"}')
DEVD=$(echo "$ISSD" | jq 'import json,sys;d=json.load(sys.stdin);print(d["device"]["id"])')
CODE=$(curl -s -o /dev/null -w '%{http_code}' -X POST -H 'X-CSRF: 1' -b "$(jarc portal-admin)" "$PORTAL/api/devices/$DEVD/revoke")
[ "$CODE" = 200 ] && ok "管理员可代属主吊销（200，审计 admin-request）" || bad "代吊销返回 $CODE"
CODE=$(curl -s -o /dev/null -w '%{http_code}' -X DELETE -H 'X-CSRF: 1' -b "$(jarc portal-admin)" "$PORTAL/api/devices/$DEVD")
[ "$CODE" = 200 ] && ok "管理员可删除代吊销设备" || bad "代删除返回 $CODE"
# 停用=证书暂停：alice 停用后在用证书进 CRL，启用后移出（免重发证）；PATCH 会踢会话，断言后重登
UIDA=$(curl -sf -b "$(jarc portal-admin)" "$PORTAL/api/admin/users" \
  | jq "import json,sys;d=json.load(sys.stdin)['items'];print([u['id'] for u in d if u['sub']=='$SUB'][0])")
SERL=$(printf '%s' "$OLD_SERIAL" | tr 'a-f' 'A-F' | sed 's/^0*\([0-9A-F]*[1-9A-F]\)$/\1/')
curl -sf -b "$(jarc portal-admin)" -H 'X-CSRF: 1' -H 'Content-Type: application/json' \
  -X PATCH "$PORTAL/api/admin/users/$UIDA" --data '{"disabled":true}' >/dev/null
openssl crl -in pki/crl.pem -noout -text 2>/dev/null | grep -qi "$SERL" \
  && ok "停用后在用证书进 CRL（暂停拨号）" || bad "停用未进 CRL ($SERL)"
curl -s -o /dev/null -w '%{http_code}' -b "$(jarc alice)" "$PORTAL/api/me" | grep -q 401 \
  && ok "停用同时踢门户会话" || bad "停用后会话未失效"
curl -sf -b "$(jarc portal-admin)" -H 'X-CSRF: 1' -H 'Content-Type: application/json' \
  -X PATCH "$PORTAL/api/admin/users/$UIDA" --data '{"disabled":false}' >/dev/null
openssl crl -in pki/crl.pem -noout -text 2>/dev/null | grep -qi "$SERL" \
  && bad "重新启用后仍在 CRL" || ok "重新启用后移出 CRL（恢复拨号）"
curl -sf -L -b "$(jarc alice)" -c "$(jarc alice)" "$PORTAL/api/auth/login" -o /tmp/e2e-home.html \
  && ok "alice 重新登录（供后续段使用）" || bad "alice 重登失败"
CODE=$(curl -s -o /dev/null -w '%{http_code}' -X POST -H 'X-CSRF: 1' -b "$(jarc bob)" "$PORTAL/api/devices/$DEV/renew")
[ "$CODE" = 403 ] || [ "$CODE" = 404 ] && ok "组外用户不能操作他人设备（$CODE）" || bad "bob 操作返回 $CODE"
CODE=$(curl -s -o /dev/null -w '%{http_code}' -X POST -b "$(jarc alice)" "$PORTAL/api/devices" )
[ "$CODE" = 403 ] && ok "缺 X-CSRF 写操作被拒（403）" || bad "CSRF 返回 $CODE"

log "=== 5. 拨号认证（协议级）：OIDC 链路 + CEL（模拟 webauth 客户端）"
printf 'alice
x
' > /tmp/creds
docker stop ovpn-portal-testenv-auth-oauth2-1 >/dev/null 2>&1   # 主实例避让，防双决策
rm -f /tmp/mock-url.txt   # 防上一轮旧链接（state 3 分钟即过期）被误用
python3 scripts/mock-mgmt.py --port 18082 --password-file pki/mgmt-password.txt   --cn "$CN" --username alice --expect accept --url-file /tmp/mock-url.txt > /tmp/mock-oidc.log 2>&1 &
MOCK=$!
docker compose up -d auth-oauth2-oidc >/dev/null 2>&1
AUTH_URL=""
for i in $(seq 1 25); do
  AUTH_URL=$(cat /tmp/mock-url.txt 2>/dev/null); [ -n "$AUTH_URL" ] && break; sleep 1
done
[ -n "$AUTH_URL" ] && ok "CONNECT 事件 -> AUTH_URL 下发" || { bad "未捕获 AUTH_URL: $(cat /tmp/mock-oidc.log)"; exit 1; }
CB_CODE=$(curl -s -b "$(jarc alice)" -c "$(jarc alice)" -L -o /tmp/e2e-cb.html -w '%{http_code}' "$AUTH_URL")
[ "$CB_CODE" = 200 ] && ok "Alice 在 Casdoor 完成授权码交换（回调成功）"   || bad "回调返回 $CB_CODE: $(docker logs --tail 6 ovpn-portal-testenv-auth-oauth2-oidc-1 2>&1 | tr '\n' '|')"
RC=4; wait $MOCK; RC=$?
[ $RC -eq 0 ] && ok "CEL 验证 CN 后缀==Alice 的 sub -> client-auth 放行" || bad "mock 异常退出 RC=$RC: $(cat /tmp/mock-oidc.log)"
docker compose stop auth-oauth2-oidc >/dev/null 2>&1

log "=== 6. 拨号认证（协议级）：Bob 持 Alice 证书被 CEL 拒绝"
rm -f /tmp/mock-url.txt
python3 scripts/mock-mgmt.py --port 18082 --password-file pki/mgmt-password.txt   --cn "$CN" --username bob --expect deny --url-file /tmp/mock-url.txt > /tmp/mock-bob.log 2>&1 &
MOCK=$!
docker compose up -d auth-oauth2-oidc >/dev/null 2>&1
AUTH_URL=""
for i in $(seq 1 25); do
  AUTH_URL=$(cat /tmp/mock-url.txt 2>/dev/null); [ -n "$AUTH_URL" ] && break; sleep 1
done
[ -n "$AUTH_URL" ] && ok "Bob 场景同样收到 AUTH_URL" || bad "未捕获 AUTH_URL: $(cat /tmp/mock-bob.log)"
curl -s -b "$(jarc bob)" -c "$(jarc bob)" -L "$AUTH_URL" -o /dev/null || true
RC=4; wait $MOCK; RC=$?
grep -q 'DENY' /tmp/mock-bob.log && [ $RC -eq 0 ]   && ok "Bob 的 sub 与 CN 绑定不符 -> client-deny（换人持证拨不进）" || bad "Bob 场景 RC=$RC: $(cat /tmp/mock-bob.log)"
docker compose stop auth-oauth2-oidc >/dev/null 2>&1

log "=== 6b. 真实拨号链路（bypass 放行 Alice 证书）"
rm -rf auth-oauth2/config-bypass.yaml   # 上一次 compose 可能在缺失文件处建了目录
sed -e "s|{{BYPASS_CN}}|$CN|" -e "s|^  password: .*|  password: \"$(cat pki/mgmt-password.txt)\"|" \
  auth-oauth2/config-bypass.yaml.tpl > auth-oauth2/config-bypass.yaml
docker compose up -d --force-recreate auth-oauth2-bypass >/dev/null 2>&1
docker rm -f e2e-client >/dev/null 2>&1
docker run -d --name e2e-client --cap-add NET_ADMIN --device /dev/net/tun   --network "$NET" -v /tmp:/e --entrypoint openvpn "$IMG"   --config /e/alice1.ovpn --auth-user-pass /e/creds >/dev/null
ONLINE=""; S=""
for i in $(seq 1 25); do
  S=$(curl -sf -b "$(jarc alice)" "$PORTAL/api/devices?online=1"); echo "$S" | grep -q '"connected":true' && { ONLINE=1; break; }
  sleep 1
done
[ -n "$ONLINE" ] && ok "真实客户端拨入，门户会话在线" || { bad "会话未在线: $(docker logs e2e-client 2>&1 | tail -4)"; }
echo "$S" | grep -q '"real_addr"' && ok "会话含 real_addr/字节数字段" || bad "会话缺字段: $S"
docker exec e2e-client sh -c "ip -4 addr show dev tun0" 2>/dev/null | grep -q "$IP"   && ok "隧道内地址 == 分配 IP（CCD ifconfig-push 生效）" || bad "隧道地址不是 $IP"

log "=== 7. 换证：同身份新证书，旧序列进 CRL"
RENEW=$(curl -sf -b "$(jarc alice)" -H 'X-CSRF: 1' -X POST "$PORTAL/api/devices/$DEV/renew")
RCN=$(echo "$RENEW" | jq 'import json,sys;print(json.load(sys.stdin)["device"]["cn"])')
RIP=$(echo "$RENEW" | jq 'import json,sys;print(json.load(sys.stdin)["device"]["vpn_ip"])')
RTOKEN=$(echo "$RENEW" | jq 'import json,sys;print(json.load(sys.stdin)["claim"]["token"])')
[ "$RCN" = "$CN" ] && [ "$RIP" = "$IP" ] && ok "换证保留 CN/label/IP 身份" || bad "换证后身份变化 $RCN/$RIP"
curl -sf -o /tmp/alice2.ovpn "$PORTAL/api/downloads/$RTOKEN" && ok "换证后可再次领取" || bad "换证领取失败"
sed -i 's/^remote .*/remote openvpn 11945/' /tmp/alice2.ovpn
SER=$(printf '%s' "$OLD_SERIAL" | tr 'a-f' 'A-F' | sed 's/^0*\([0-9A-F]*[1-9A-F]\)$/\1/')
COL="$SER"   # openssl 3 的 crl -text 输出为无冒号大写十六进制
if openssl crl -in pki/crl.pem -noout -text 2>/dev/null | grep -qi "$COL"; then ok "旧序列已进 CRL"; else bad "旧序列未进 CRL ($SER)"; fi

log "=== 8. 新证书可拨、旧证书 CRL 拒绝"
docker rm -f e2e-client >/dev/null 2>&1
docker run -d --name e2e-client3 --cap-add NET_ADMIN --device /dev/net/tun   --network "$NET" -v /tmp:/e --entrypoint openvpn "$IMG"   --config /e/alice2.ovpn --auth-user-pass /e/creds >/dev/null
NEWon=""
for i in $(seq 1 25); do
  curl -sf -b "$(jarc alice)" "$PORTAL/api/devices?online=1" | grep -q '"connected":true' && { NEWon=1; break; }
  sleep 1
done
[ -n "$NEWon" ] && ok "新证书拨入成功、会话在线" || { bad "新证书未在线: $(docker logs e2e-client3 2>&1 | tail -4)"; }
# 吊销 -> SIGHUP 重载 -> 旧配置（superseded 序列）应在 TLS 层被拒
curl -sf -b "$(jarc alice)" -H 'X-CSRF: 1' -X POST "$PORTAL/api/devices/$DEV/revoke" >/dev/null
sleep 1
docker exec "$OVPN" kill -HUP 1
grep -q 'BEGIN X509 CRL' pki/crl.pem || bad "CRL 缺失"
docker rm -f e2e-client-old >/dev/null 2>&1
docker run -d --name e2e-client-old --cap-add NET_ADMIN --device /dev/net/tun   --network "$NET" -v /tmp:/e --entrypoint openvpn "$IMG"   --config /e/alice1.ovpn --auth-user-pass /e/creds --connect-retry 2 >/dev/null
REVK=""
for i in $(seq 1 30); do
  docker logs "$OVPN" 2>&1 | tail -120 | grep -qiE 'revoked|CRL|VERIFY ERROR' && { REVK=1; break; }
  sleep 1
done
[ -n "$REVK" ] && ok "服务端按 CRL 拒绝失效证书（renew 后的旧序列）" || { bad "未见 CRL 拒绝记录"; docker logs "$OVPN" 2>&1 | tail -6; }
docker rm -f e2e-client-old e2e-client3 >/dev/null 2>&1

log "=== 9. 审计、组配额与删除"
for t in user.login device.issue device.download device.renew device.revoke; do
  curl -sf -b "$(jarc portal-admin)" "$PORTAL/api/admin/audit?action=$t" | grep -q "$t" \
    && ok "审计含 $t" || bad "审计缺 $t"
done
GID=$(curl -sf -b "$(jarc portal-admin)" "$PORTAL/api/admin/groups" \
  | jq 'import json,sys;print([g["id"] for g in json.load(sys.stdin)["items"] if g["name"]=="default"][0])')
curl -sf -b "$(jarc portal-admin)" -H 'X-CSRF: 1' -H 'Content-Type: application/json' \
  -X PATCH "$PORTAL/api/admin/groups/$GID" --data '{"quota":1}' >/dev/null
curl -sf -b "$(jarc bob)" -H 'X-CSRF: 1' -H 'Content-Type: application/json' \
  -X POST "$PORTAL/api/devices" --data '{"name":"bob 超额机"}' >/dev/null \
  && bad "配额=1 时第二台应被拒" || ok "组配额调到 1 后 bob 第二台被拒（配额生效）"
curl -sf -b "$(jarc portal-admin)" -H 'X-CSRF: 1' -H 'Content-Type: application/json' \
  -X PATCH "$PORTAL/api/admin/groups/$GID" --data '{"quota":3}' >/dev/null
curl -sf -b "$(jarc bob)" -H 'X-CSRF: 1' -X POST "$PORTAL/api/devices/$DEVB/revoke" >/dev/null
curl -sf -b "$(jarc bob)" -H 'X-CSRF: 1' -X DELETE "$PORTAL/api/devices/$DEVB" >/dev/null \
  && ok "属主可删除已吊销设备" || bad "删除设备失败"
ISSB2=$(curl -sf -b "$(jarc bob)" -H 'X-CSRF: 1' -H 'Content-Type: application/json' \
  -X POST "$PORTAL/api/devices" --data '{"name":"Bob PC","label":"bob-pc"}')
echo "$ISSB2" | grep -q '"id"' && ok "删除后 label/IP 名额释放可复用" || bad "重发同 label 失败"
CN2=$(echo "$ISSB2" | jq 'import json,sys;print(json.load(sys.stdin)["device"]["cn"])')
DTOK2=$(echo "$ISSB2" | jq 'import json,sys;print(json.load(sys.stdin)["claim"]["token"])')

log "=== 10. 存量 EasyRSA CRL 迁移：导入幂等、旧吊销证拒绝（重启/重建后仍有效）"
sh scripts/legacy-pki.sh >/tmp/legacy.log 2>&1   # 同一测试 CA 经 openssl ca 签两张、吊销 legacy-a
[ -s pki/legacy/crl.pem ] && [ -s pki/legacy/index.txt ]   && ok "legacy 物料就绪（index.txt + crl.pem）" || { bad "legacy-pki.sh 失败"; tail -4 /tmp/legacy.log; }
cp pki/legacy/cert-a.crt /tmp/legacy-a.crt; cp pki/legacy/cert-a.key /tmp/legacy-a.key
cp pki/ca.crt /tmp/ca-e2e.crt
cat > /tmp/legacy-a.ovpn <<'OV'
client
dev tun
proto udp
remote openvpn 11945
resolv-retry infinite
nobind
persist-key
verb 3
ca /e/ca-e2e.crt
cert /e/legacy-a.crt
key /e/legacy-a.key
OV
PEER0=$(docker logs "$OVPN" 2>&1 | grep -ci 'peer connection initiated')
REVD0=$(docker logs "$OVPN" 2>&1 | grep -ci 'revoked')
docker run -d --name e2e-legacy --cap-add NET_ADMIN --device /dev/net/tun   --network "$NET" -v /tmp:/e --entrypoint openvpn "$IMG"   --config /e/legacy-a.ovpn --auth-user-pass /e/creds --connect-retry 2 >/dev/null
PEER1=$PEER0
for i in $(seq 1 15); do
  PEER1=$(docker logs "$OVPN" 2>&1 | grep -ci 'peer connection initiated')
  [ "$PEER1" -gt "$PEER0" ] && break; sleep 1
done
REVD1=$(docker logs "$OVPN" 2>&1 | grep -ci 'revoked')
[ "$PEER1" -gt "$PEER0" ] && [ "$REVD1" -eq "$REVD0" ]   && ok "导入前：legacy-a 已过 TLS（连接进入认证阶段，日志无 revoked）"   || bad "导入前拨号异常 peer $PEER0->$PEER1 revoked $REVD0->$REVD1"
docker rm -f e2e-legacy >/dev/null 2>&1

IMP1=$(docker exec ovpn-portal-testenv-portal-1 /usr/local/bin/ovpn-portal import-crl   --crl /pki/legacy/crl.pem --index /pki/legacy/index.txt   --cn-out /pki/legacy/cn-list.txt 2>/dev/null); IMP1=${IMP1%%$'\n'*}
echo "DBG 导入命令返回后即时：mtime=$(stat -c %y pki/crl.pem) serials=$(openssl crl -in pki/crl.pem -noout -text 2>&1 | grep -oE 'Serial Number: [0-9A-F]+' | tr '
' ' ')"
echo "$IMP1" | jq 'import json,sys;d=json.load(sys.stdin);assert d["entries"]==1 and d["inserted"]==1 and d["with_expiry"]==1 and d["retained_forever"]==0' 2>/dev/null   && ok "导入成功：$IMP1" || bad "导入响应异常: $IMP1"
HIT=""
for i in $(seq 1 12); do
  openssl crl -in pki/crl.pem -noout -text 2>/dev/null | grep -q 'Serial Number: 3001' && { HIT=1; break; }
  sleep 1
done
[ -n "$HIT" ] && ok "门户 crl.pem 已含导入序列 3001"   || { bad "门户 CRL 缺导入序列（mtime=$(stat -c %y pki/crl.pem)）：$(openssl crl -in pki/crl.pem -noout -text 2>&1 | grep 'Serial Number' | tr '
' ' ') ；DB: $(docker exec ovpn-portal-testenv-pg-1 psql -U portal -d portal -tAc 'select coalesce(string_agg(source||chr(58)||serial||chr(47)||coalesce(not_after::text, chr(110)||chr(117)||chr(108)||chr(108)), chr(44)), chr(45)) from cert_serials')"; }
grep -qxF legacy-b pki/legacy/cn-list.txt && ! grep -qxF legacy-a pki/legacy/cn-list.txt   && ok "兼容名单只含有效存量 CN（legacy-b 在、legacy-a 剔除）" || bad "兼容名单: $(cat pki/legacy/cn-list.txt)"
IMP2=$(docker exec ovpn-portal-testenv-portal-1 /usr/local/bin/ovpn-portal import-crl   --crl /pki/legacy/crl.pem --index /pki/legacy/index.txt 2>/dev/null); IMP2=${IMP2%%$'\n'*}
echo "$IMP2" | jq 'import json,sys;d=json.load(sys.stdin);assert d["inserted"]==0 and d["skipped"]==1' 2>/dev/null   && ok "重复导入幂等：$IMP2" || bad "二次导入响应: $IMP2"
docker exec "$OVPN" kill -HUP 1; sleep 1
docker run -d --name e2e-legacy --cap-add NET_ADMIN --device /dev/net/tun   --network "$NET" -v /tmp:/e --entrypoint openvpn "$IMG"   --config /e/legacy-a.ovpn --auth-user-pass /e/creds --connect-retry 2 >/dev/null
REVD2=$REVD1
for i in $(seq 1 30); do
  REVD2=$(docker logs "$OVPN" 2>&1 | grep -ci 'revoked'); [ "$REVD2" -gt "$REVD1" ] && break; sleep 1
done
[ "$REVD2" -gt "$REVD1" ] && ok "OpenVPN 按导入条目拒绝 legacy-a（TLS 层 certificate revoked）"   || bad "导入后未见 revoked（$(docker logs "$OVPN" 2>&1 | tail -3)）"
docker rm -f e2e-legacy >/dev/null 2>&1
# 门户重启+重建：删掉 CRL 文件让门户从库重建，旧吊销仍须生效（迁移结果不依赖进程内存）
docker stop ovpn-portal-testenv-portal-1 >/dev/null; rm -f pki/crl.pem
docker start ovpn-portal-testenv-portal-1 >/dev/null
HIT=""
for i in $(seq 1 15); do
  openssl crl -in pki/crl.pem -noout -text 2>/dev/null | grep -q 'Serial Number: 3001' && { HIT=1; break; }
  sleep 1
done
[ -n "$HIT" ] && ok "门户重启后从库重建 CRL，导入条目保留" || bad "重建后的 CRL 丢了导入条目"
docker exec "$OVPN" kill -HUP 1; sleep 1
REVD3=$REVD2
docker run -d --name e2e-legacy --cap-add NET_ADMIN --device /dev/net/tun   --network "$NET" -v /tmp:/e --entrypoint openvpn "$IMG"   --config /e/legacy-a.ovpn --auth-user-pass /e/creds --connect-retry 2 >/dev/null
for i in $(seq 1 30); do
  REVD3=$(docker logs "$OVPN" 2>&1 | grep -ci 'revoked'); [ "$REVD3" -gt "$REVD2" ] && break; sleep 1
done
[ "$REVD3" -gt "$REVD2" ] && ok "重建后旧吊销证仍被 OpenVPN 拒绝" || bad "重建后未拒绝 legacy-a"
docker rm -f e2e-legacy >/dev/null 2>&1
curl -sf -b "$(jarc portal-admin)" "$PORTAL/api/admin/audit?action=crl.import" | grep -q 'crl.import'   && ok "审计含 crl.import" || bad "审计缺 crl.import"

log "=== 11. 同步失败可重试、删除复用、保护规则、在线快照过期"
touch pki/legacy/dns-fail
mv pki/ccd pki/ccd.bak && : > pki/ccd      # CCD 写故障注入：目录被同名普通文件占住
ISSC=$(curl -sf -b "$(jarc bob)" -H 'X-CSRF: 1' -H 'Content-Type: application/json'   -X POST "$PORTAL/api/devices" --data '{"name":"重试机","label":"retry-1"}')
DEV3=$(echo "$ISSC" | jq 'import json,sys;print(json.load(sys.stdin)["device"]["id"])')
CN3=$(echo "$ISSC" | jq 'import json,sys;print(json.load(sys.stdin)["device"]["cn"])')
[ -n "$CN3" ] && ok "故障注入下发证本身仍成功（同步失败不阻塞发证）" || bad "故障下发证失败: $ISSC"
JOBS=$(curl -sf -b "$(jarc portal-admin)" "$PORTAL/api/admin/syncjobs")
echo "$JOBS" | jq "import json,sys;d=json.load(sys.stdin)['items'];ks=sorted(j['kind'] for j in d if j['cn']=='$CN3');assert ks==['ccd','dns'] and all(j['last_error'] for j in d if j['cn']=='$CN3')" 2>/dev/null   && ok "ccd/dns 两个任务进重试队列且带错误信息" || bad "任务队列异常: $JOBS"
CCDID=$(echo "$JOBS" | jq "import json,sys;print([j['id'] for j in json.load(sys.stdin)['items'] if j['cn']=='$CN3' and j['kind']=='ccd'][0])")
DNSID=$(echo "$JOBS" | jq "import json,sys;print([j['id'] for j in json.load(sys.stdin)['items'] if j['cn']=='$CN3' and j['kind']=='dns'][0])")
rm pki/ccd && mv pki/ccd.bak pki/ccd && rm -f pki/legacy/dns-fail
for id in "$CCDID" "$DNSID"; do
  curl -sf -H 'X-CSRF: 1' -b "$(jarc portal-admin)" -X POST "$PORTAL/api/admin/syncjobs/$id/retry" >/dev/null || bad "重试任务 $id 返回非 2xx"
done
[ -f "pki/ccd/$CN3" ] && grep -q "ifconfig-push" "pki/ccd/$CN3"   && ok "故障恢复后手动重试：CCD 补写成功" || bad "重试后 CCD 仍缺"
grep -qE "\"label\": ?\"retry-1\", ?\"op\": ?\"add\"" status/dns-records.jsonl   && ok "故障恢复后手动重试：DNS add 补发" || bad "DNS add 未补发"
# revoke+delete：DNS 再故障时 remove 也要能排队补发
touch pki/legacy/dns-fail
curl -sf -b "$(jarc bob)" -H 'X-CSRF: 1' -X POST "$PORTAL/api/devices/$DEV3/revoke" >/dev/null
curl -sf -b "$(jarc bob)" -H 'X-CSRF: 1' -X DELETE "$PORTAL/api/devices/$DEV3" >/dev/null
[ ! -f "pki/ccd/$CN3" ] && ok "删除时 CCD remove 即时送达" || bad "删除后 CCD 文件残留"
JOBS2=$(curl -sf -b "$(jarc portal-admin)" "$PORTAL/api/admin/syncjobs")
RMDNS=$(echo "$JOBS2" | jq "import json,sys;d=json.load(sys.stdin)['items'];print(sum(1 for j in d if j['cn']=='$CN3' and j['kind']=='dns' and j['op']=='remove'))")
[ "$RMDNS" = 1 ] && ! grep -qE "\"label\": ?\"retry-1\", ?\"op\": ?\"remove\"" status/dns-records.jsonl   && ok "DNS remove 失败后进队列等待重试" || bad "DNS remove 队列状态异常"
rm -f pki/legacy/dns-fail
RMDNSID=$(echo "$JOBS2" | jq "import json,sys;print([j['id'] for j in json.load(sys.stdin)['items'] if j['cn']=='$CN3' and j['kind']=='dns'][0])")
curl -sf -H 'X-CSRF: 1' -b "$(jarc portal-admin)" -X POST "$PORTAL/api/admin/syncjobs/$RMDNSID/retry" >/dev/null
grep -qE "\"label\": ?\"retry-1\", ?\"op\": ?\"remove\"" status/dns-records.jsonl   && ok "恢复后 DNS remove 补发，登记簿闭环" || bad "DNS remove 未补发"
ISSD=$(curl -sf -b "$(jarc bob)" -H 'X-CSRF: 1' -H 'Content-Type: application/json'   -X POST "$PORTAL/api/devices" --data '{"name":"重试机","label":"retry-1"}')
echo "$ISSD" | jq 'import json,sys;print(json.load(sys.stdin)["device"]["id"])' >/dev/null 2>&1   && ok "失败恢复后同名（retry-1）复用重发成功" || bad "同名复用失败: $ISSD"
curl -sf -b "$(jarc portal-admin)" "$PORTAL/api/admin/syncjobs" | grep -q "\"cn\": *\"$CN3\""   && bad "旧 CN 仍留有未完成任务" || ok "旧 CN 队列清空"

log "=== 11a. 跨用户同名隔离：同 label 不同命名空间互不误删"
REMC0=$(grep -cE '"domain": ?"think\.'"$ASN2"'\.ov\.gzbit\.cn".*"op": ?"remove"' status/dns-records.jsonl)   # 基线：step 8 revoke 时合法送达 1 条
BSN=$(curl -sf -b "$(jarc bob)" "$PORTAL/api/me" | jq 'import json,sys;print(json.load(sys.stdin)["shortname"])')
touch pki/legacy/dns-fail
curl -sf -b "$(jarc alice)" -H 'X-CSRF: 1' -X DELETE "$PORTAL/api/devices/$DEV" >/dev/null
JOBSX=$(curl -sf -b "$(jarc portal-admin)" "$PORTAL/api/admin/syncjobs")
REMQ=$(echo "$JOBSX" | jq 'import json,sys;d=json.load(sys.stdin)["items"];print(sum(1 for j in d if j["kind"]=="dns" and j["op"]=="remove" and j["label"]=="think.'$ASN2'.ov.gzbit.cn"))')
[ "$REMQ" = 1 ] && [ ! -f "pki/ccd/$CN" ]   && ok "alice 删除后 DNS remove 挂起、CCD remove 即时送达" || bad "remove 队列状态异常（REMQ=$REMQ）"
# 故障仍注入时另一用户用同 label 发证：域名不同、队列互不覆盖
ISSX=$(curl -sf -b "$(jarc bob)" -H 'X-CSRF: 1' -H 'Content-Type: application/json'   -X POST "$PORTAL/api/devices" --data '{"name":"同名共享机","label":"thinkpad-x1"}')
echo "$ISSX" | grep -qE '"domain": ?"thinkpad-x1\.'"$BSN"'\.ov\.gzbit\.cn"'   && ok "bob 同 label 发证放行且域名走自己的短域名" || bad "跨用户同名发证异常: $ISSX"
JOBSY=$(curl -sf -b "$(jarc portal-admin)" "$PORTAL/api/admin/syncjobs")
echo "$JOBSY" | jq 'import json,sys;d=json.load(sys.stdin)["items"];assert [j for j in d if j["kind"]=="dns" and j["op"]=="remove" and j["label"]=="think.'$ASN2'.ov.gzbit.cn"]' 2>/dev/null   && ok "alice 挂起的 remove 不受 bob 新 add 影响" || bad "alice remove 被误覆盖: $JOBSY"
ADDX=$(echo "$JOBSY" | jq 'import json,sys;print([j["id"] for j in json.load(sys.stdin)["items"] if j["kind"]=="dns" and j["op"]=="add" and j["label"]=="thinkpad-x1.'$BSN'.ov.gzbit.cn"][0])')
REMX=$(echo "$JOBSX" | jq 'import json,sys;print([j["id"] for j in json.load(sys.stdin)["items"] if j["kind"]=="dns" and j["op"]=="remove" and j["label"]=="think.'$ASN2'.ov.gzbit.cn"][0])')
rm -f pki/legacy/dns-fail
curl -sf -H 'X-CSRF: 1' -b "$(jarc portal-admin)" -X POST "$PORTAL/api/admin/syncjobs/$ADDX/retry" >/dev/null
curl -sf -H 'X-CSRF: 1' -b "$(jarc portal-admin)" -X POST "$PORTAL/api/admin/syncjobs/$REMX/retry" >/dev/null
grep -qE '"domain": ?"thinkpad-x1\.'"$BSN"'\.ov\.gzbit\.cn".*"op": ?"add"' status/dns-records.jsonl   && ok "bob 域名的 add 送达" || bad "bob add 未送达"
REMC1=$(grep -cE '"domain": ?"think\.'"$ASN2"'\.ov\.gzbit\.cn".*"op": ?"remove"' status/dns-records.jsonl)
[ "$REMC1" = $((REMC0+1)) ] && ! grep -qE '"domain": ?"thinkpad-x1\.'"$BSN"'\.ov\.gzbit\.cn".*"op": ?"remove"' status/dns-records.jsonl   && ok "迟到的 remove 只注销 alice 自己的旧域名，不碰 bob 的登记" || bad "跨用户 remove 隔离异常（$REMC0->$REMC1）"

log "=== 11b. 保护规则：默认组、最后启用管理员"
CODE=$(curl -s -o /dev/null -w '%{http_code}' -b "$(jarc portal-admin)" -H 'X-CSRF: 1' -X DELETE "$PORTAL/api/admin/groups/$GID")
[ "$CODE" = 409 ] && ok "默认组不可删除（409）" || bad "删除默认组返回 $CODE"
CODE=$(curl -s -o /dev/null -w '%{http_code}' -b "$(jarc portal-admin)" -H 'X-CSRF: 1' -H 'Content-Type: application/json'   -X PATCH "$PORTAL/api/admin/groups/$GID" --data '{"name":"renamed"}')
[ "$CODE" = 409 ] && ok "默认组不可改名（409）" || bad "默认组改名返回 $CODE"
UIDS=$(curl -sf -b "$(jarc portal-admin)" "$PORTAL/api/admin/users")
ADMIN_ID=$(echo "$UIDS" | jq 'import json,sys;print([u["id"] for u in json.load(sys.stdin)["items"] if u["name"]=="portal-admin"][0])')
ALICE_ID=$(echo "$UIDS" | jq 'import json,sys;print([u["id"] for u in json.load(sys.stdin)["items"] if u["name"]=="alice"][0])')
CODE=$(curl -s -o /dev/null -w '%{http_code}' -b "$(jarc portal-admin)" -H 'X-CSRF: 1' -H 'Content-Type: application/json'   -X PATCH "$PORTAL/api/admin/users/$ADMIN_ID" --data '{"role":"user"}')
[ "$CODE" = 409 ] && ok "最后一个启用管理员不能降权（409）" || bad "唯一管理员降权返回 $CODE"
CODE=$(curl -s -o /dev/null -w '%{http_code}' -b "$(jarc portal-admin)" -H 'X-CSRF: 1' -H 'Content-Type: application/json'   -X PATCH "$PORTAL/api/admin/users/$ADMIN_ID" --data '{"disabled":true}')
[ "$CODE" = 409 ] && ok "最后一个启用管理员不能停用（409）" || bad "唯一管理员停用返回 $CODE"
curl -sf -b "$(jarc portal-admin)" -H 'X-CSRF: 1' -H 'Content-Type: application/json'   -X PATCH "$PORTAL/api/admin/users/$ALICE_ID" --data '{"role":"admin"}' >/dev/null
CODE=$(curl -s -o /dev/null -w '%{http_code}' -b "$(jarc portal-admin)" -H 'X-CSRF: 1' -H 'Content-Type: application/json'   -X PATCH "$PORTAL/api/admin/users/$ADMIN_ID" --data '{"role":"user"}')
[ "$CODE" = 200 ] && ok "已有两名管理员时原管理员可降权（200）" || bad "双管理员降权返回 $CODE"
# portal-admin 已降权，此时 alice 是唯一管理员：由 alice 操作恢复
curl -sf -b "$(jarc alice)" -H 'X-CSRF: 1' -H 'Content-Type: application/json'   -X PATCH "$PORTAL/api/admin/users/$ADMIN_ID" --data '{"role":"admin"}' >/dev/null
CODE=$(curl -s -o /dev/null -w '%{http_code}' -b "$(jarc portal-admin)" -H 'X-CSRF: 1' -H 'Content-Type: application/json'   -X PATCH "$PORTAL/api/admin/users/$ALICE_ID" --data '{"role":"user"}')
[ "$CODE" = 200 ] && ok "恢复 portal-admin 管理员身份" || bad "恢复管理员返回 $CODE"

log "=== 11c. 在线快照过期与恢复"
docker stop "$OVPN" >/dev/null; sleep 35
curl -sf -b "$(jarc alice)" "$PORTAL/api/meta" | grep -q '"status_stale":true'   && ok "OpenVPN 停止 35 秒后 meta 报快照过期" || bad "未报 status_stale"
# 无客户端时状态文件退化为 TIME 头，须有在线记录才会重建表头 —— 拨入 bob-pc 验证恢复
sed -e "s|{{BYPASS_CN}}|$CN2|" -e "s|^  password: .*|  password: \"$(cat pki/mgmt-password.txt)\"|"   auth-oauth2/config-bypass.yaml.tpl > auth-oauth2/config-bypass.yaml
docker compose up -d --force-recreate auth-oauth2-bypass >/dev/null 2>&1
curl -sf -o /tmp/bob1.ovpn "$PORTAL/api/downloads/$DTOK2" && sed -i 's/^remote .*/remote openvpn 11945/' /tmp/bob1.ovpn
docker run -d --name e2e-client4 --cap-add NET_ADMIN --device /dev/net/tun   --network "$NET" -v /tmp:/e --entrypoint openvpn "$IMG"   --config /e/bob1.ovpn --auth-user-pass /e/creds >/dev/null
STALEOK=""
for i in $(seq 1 40); do
  curl -sf -b "$(jarc alice)" "$PORTAL/api/meta" | grep -q '"status_stale":false' && { STALEOK=1; break; }
  sleep 1
done
[ -n "$STALEOK" ] && ok "服务恢复且重新有在线记录后，快照恢复新鲜" || bad "快照未恢复: $(docker logs e2e-client4 2>&1 | tail -3)"
docker rm -f e2e-client4 >/dev/null 2>&1

log "=== 12. 回滚演练：切换后新增吊销并回 EasyRSA；reload 对存量连接的影响 ==="
DEVC=$(curl -sf -b "$(jarc bob)" "$PORTAL/api/devices" | jq 'import json,sys;d=json.load(sys.stdin)["items"];print([x["id"] for x in d if x["label"]=="bob-pc"][0])')
curl -sf -b "$(jarc bob)" "$PORTAL/api/devices/$DEVC/download" -o /tmp/bobpc.ovpn && sed -i 's/^remote .*/remote openvpn 11945/' /tmp/bobpc.ovpn
docker run -d --name e2e-client --cap-add NET_ADMIN --device /dev/net/tun   --network "$NET" -v /tmp:/e --entrypoint openvpn "$IMG"   --config /e/bobpc.ovpn --auth-user-pass /e/creds >/dev/null
for i in $(seq 1 25); do curl -sf -b "$(jarc bob)" "$PORTAL/api/devices?online=1" | grep -q '"connected":true' && break; sleep 1; done
docker exec "$OVPN" kill -HUP 1
BACK=""
for i in $(seq 1 30); do
  curl -sf -b "$(jarc bob)" "$PORTAL/api/devices?online=1" | grep -q '"connected":true' && { BACK=1; break; }
  sleep 1
done
[ -n "$BACK" ] && ok "SIGHUP 为 hard reload：存量客户端经 RESTART 在数秒内自动重连接续（auth-gen-token）"   || bad "reload 后连接未恢复: $(tail -c 300 status/openvpn-status.log | tr '\n' '|') | $(docker logs "$OVPN" 2>&1 | tail -2 | tr '\n' '|')"
ROLL=$(curl -sf -b "$(jarc alice)" -H 'X-CSRF: 1' -H 'Content-Type: application/json'   -X POST "$PORTAL/api/devices" --data '{"name":"回滚靶机","label":"rollback-me"}')
RTOK=$(echo "$ROLL" | jq 'import json,sys;print(json.load(sys.stdin)["claim"]["token"])')
DEVROLL=$(echo "$ROLL" | jq 'import json,sys;print(json.load(sys.stdin)["device"]["id"])')
# 领取链接必须在吊销前取（revoke 事务会删除未使用的 download_tokens）
curl -sf -o /tmp/rollback.ovpn "$PORTAL/api/downloads/$RTOK" && sed -i 's/^remote .*/remote openvpn 11945/' /tmp/rollback.ovpn
curl -sf -b "$(jarc alice)" -H 'X-CSRF: 1' -X POST "$PORTAL/api/devices/$DEVROLL/revoke" >/dev/null
docker exec ovpn-portal-testenv-portal-1 /usr/local/bin/ovpn-portal export-revoked > /tmp/export-idx.txt
grep -q 'CN=rollback-me--' /tmp/export-idx.txt   && ok "export-revoked 输出含新增吊销（index R 行带 CN）" || bad "导出缺新吊销: $(head -2 /tmp/export-idx.txt)"
cat /tmp/export-idx.txt >> pki/legacy/index.txt
openssl ca -config pki/legacy/ca.cnf -cert pki/ca.crt -keyfile pki/ca.key -gencrl -out pki/legacy/crl.pem 2>/dev/null
cp pki/legacy/crl.pem pki/crl.pem   # 模拟 crl-verify 指回 EasyRSA 产物
docker exec "$OVPN" kill -HUP 1; sleep 2
REVD9=$(docker logs "$OVPN" 2>&1 | grep -ci revoked)
docker rm -f e2e-legacy >/dev/null 2>&1
docker run -d --name e2e-legacy --cap-add NET_ADMIN --device /dev/net/tun   --network "$NET" -v /tmp:/e --entrypoint openvpn "$IMG"   --config /e/rollback.ovpn --auth-user-pass /e/creds --connect-retry 2 >/dev/null
K9=""
REVD9b=$REVD9
for i in $(seq 1 30); do
  REVD9b=$(docker logs "$OVPN" 2>&1 | grep -ci revoked); [ "$REVD9b" -gt "$REVD9" ] && { K9=1; break; }
  sleep 1
done
[ -n "$K9" ] && ok "回滚后的 EasyRSA 合并 CRL 拒绝门户期间的吊销证" || bad "回滚 CRL 未拒绝新吊销（$(docker logs "$OVPN" 2>&1 | tail -3 | tr '\n' '|')）"
docker rm -f e2e-legacy >/dev/null 2>&1
docker run -d --name e2e-legacy --cap-add NET_ADMIN --device /dev/net/tun   --network "$NET" -v /tmp:/e --entrypoint openvpn "$IMG"   --config /e/legacy-a.ovpn --auth-user-pass /e/creds --connect-retry 2 >/dev/null
K10=""
for i in $(seq 1 30); do
  [ "$(docker logs "$OVPN" 2>&1 | grep -ci revoked)" -gt "$REVD9" ] && { K10=1; break; }
  sleep 1
done
[ -n "$K10" ] && ok "历史吊销 legacy-a 在合并后同样保持被拒（回滚不丢历史）" || bad "legacy-a 未被拒"
curl -sf -b "$(jarc bob)" "$PORTAL/api/devices?online=1" | grep -q '"connected":true'   && ok "全程存量连接保持在线" || bad "演练期间存量连接掉线"

# ---------- 流量统计（周期聚合 + 时区 + 权限） ----------
TF=$(curl -sf -b "$(jarc bob)" "$PORTAL/api/traffic")
echo "$TF" | grep -q '"tz":"Asia/Shanghai"'   && ok "流量接口回显生效时区" || bad "traffic tz 不符: $TF"
if echo "$TF" | grep -q '"today":{' && echo "$TF" | grep -q '"week":{' && echo "$TF" | grep -q '"month":{'; then
  ok "属主可见今日/本周/本月聚合"
else
  bad "bob 流量缺周期数字: $TF"
fi
curl -sf -b "$(jarc alice)" "$PORTAL/api/traffic" | grep -q '"today":{'   && ok "alice 可见本人流量" || bad "alice 流量无数字"
# 总看板权限：普通用户 403、管理员 200
C=$(curl -s -o /dev/null -w '%{http_code}' -b "$(jarc alice)" "$PORTAL/api/dashboard/site")
[ "$C" = "403" ] && ok "普通用户直访总看板 403" || bad "alice 直访总看板应 403: $C"
curl -sf -b "$(jarc portal-admin)" "$PORTAL/api/dashboard/site" | grep -q '"devices_total"'   && ok "管理员总看板 200" || bad "portal-admin 总看板失败"
# 管理员行覆盖全部设备
NROWS=$(curl -sf -b "$(jarc portal-admin)" "$PORTAL/api/traffic" | grep -o '"today":{' | wc -l)
[ "$NROWS" -ge 2 ] && ok "管理员见全部设备流量（$NROWS 行）" || bad "管理员流量行不足: $NROWS"
# 非法时区 422；改时区回显
CODE=$(curl -s -o /tmp/tz.json -w '%{http_code}' -b "$(jarc portal-admin)" -H 'X-CSRF: 1' -H 'Content-Type: application/json'   -X PUT "$PORTAL/api/admin/settings"   -d '{"title":"OpenVPN 门户","domain_suffix":"vpn.test.local","traffic_tz":"Mars/Olympus","oidc":{"enabled":false}}')
[ "$CODE" = "422" ] && grep -q traffic_tz_invalid /tmp/tz.json && ok "非法统计时区 422 traffic_tz_invalid" || bad "非法时区应 422: $CODE $(cat /tmp/tz.json)"
rm -f /tmp/tz.json

docker rm -f e2e-legacy e2e-client >/dev/null 2>&1
# 环境复原：让门户重写自己的 CRL
docker restart ovpn-portal-testenv-portal-1 >/dev/null; sleep 3; docker exec "$OVPN" kill -HUP 1

echo
echo "结果：$PASS 通过 / $FAIL 失败"
docker rm -f e2e-client e2e-client2 e2e-client3 >/dev/null 2>&1
docker compose stop auth-oauth2-oidc auth-oauth2-bypass >/dev/null 2>&1
docker compose up -d auth-oauth2 >/dev/null 2>&1   # 恢复默认拓扑
[ $FAIL -eq 0 ]
