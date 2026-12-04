#!/bin/bash
# 在 casdoor 首启后执行：用 initAdminPassword 登录 built-in/admin，建测试组织/应用/账号。
set -eu
HOST_IP="$(sed -n 's/^HOST_IP=//p' .env 2>/dev/null | head -1)"
HOST_IP="${HOST_IP:-127.0.0.1}"
BASE=http://${HOST_IP}:18892
JAR=$(mktemp)
trap 'rm -f "$JAR"' EXIT
# casdoor v4.33：应用 redirect 字段为 redirectUris: [string]；owner 固定为登录管理员
APP_JSON='{"owner":"admin","name":"vpn-test-app","displayName":"VPN 测试应用","logo":"","organization":"vpn-test","cert":"cert-built-in","enablePassword":true,"enableAutoSignin":true,"expireInHours":168,"refreshExpireInHours":168,"clientId":"vpn-test-app","clientSecret":"vpnTestAppSecret0123456789ab","redirectUris":["http://__HOSTIP__:18870/api/auth/callback","http://__HOSTIP__:19090/oauth2/callback","http://__HOSTIP__:19091/oauth2/callback"],"tokenFormat":"JWT","state":"Published"}'
APP_JSON="${APP_JSON//__HOSTIP__/$HOST_IP}"

post() { # path json —— 非 ok 即报错退出，方便定位字段问题
  local resp
  resp=$(curl -s -b "$JAR" -c "$JAR" -H 'Content-Type: application/json' \
    -X POST "$BASE$1" --data "$2")
  echo "$resp" | grep -qE '"status":"ok"|"name"' || { echo "POST $1 失败: $resp"; exit 1; }
}

post2() { # 可重复执行：已存在视为成功
  local resp
  resp=$(curl -s -b "$JAR" -c "$JAR" -H 'Content-Type: application/json' \
    -X POST "$BASE$1" --data "$2")
  echo "$resp" | grep -qE '"status":"ok"|"name"' || echo "$resp" | grep -qi 'exist' || { echo "POST $1 失败: $resp"; exit 1; }
}

for i in $(seq 1 60); do
  curl -sf "$BASE/api/health" >/dev/null 2>&1 && break
  sleep 2
done

login() {
  curl -s -c "$JAR" -X POST "$BASE/api/login" -H 'Content-Type: application/json' \
    --data "{\"organization\":\"built-in\",\"application\":\"app-built-in\",\"username\":\"admin\",\"password\":\"$1\",\"name\":\"admin\",\"type\":\"login\"}"
}

# 全新实例：admin 初始无密码（initAdminPassword 在 v4.33 未被读取），用 set-admin-password 设定
if ! login CasdoorTest123! | grep -q '"status":"ok"'; then
  curl -s -X POST "$BASE/api/set-admin-password" -H 'Content-Type: application/json' \
    --data '{"password":"CasdoorTest123!"}' >/dev/null
  login CasdoorTest123! | grep -q '"status":"ok"' || { echo "admin 登录失败"; exit 1; }
fi

post2 /api/add-organization '{"owner":"admin","name":"vpn-test","displayName":"VPN 测试","enabled":true}'
post2 /api/add-application "$APP_JSON"
post2 "/api/update-application?id=admin/vpn-test-app" "$APP_JSON"
for u in portal-admin alice bob; do
  post2 /api/add-user "{\"owner\":\"vpn-test\",\"name\":\"$u\",\"type\":\"normal-user\",\"password\":\"Test123!\",\"displayName\":\"$u\",\"email\":\"$u@test.local\"}"
done
curl -sf -b "$JAR" "$BASE/api/get-user?owner=vpn-test&name=alice" >/dev/null || { echo "用户复核失败"; exit 1; }
echo "casdoor 提供完成：portal-admin/alice/bob @ vpn-test（口令 Test123!）"
