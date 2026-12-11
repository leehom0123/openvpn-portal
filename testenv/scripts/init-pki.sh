#!/bin/sh
# 一次性初始化：测试 CA、OpenVPN 服务端证书、管理口令。
# 生产切换时本步骤对应“复用现有 /etc/openvpn/web13/pki 的 CA 与私钥”。
set -eu
cd "$(dirname "$0")/.."
mkdir -p pki status
# 渲染占位：*.tpl -> 运行文件（HOST_IP 来自 .env，默认 127.0.0.1；管理口令首次生成）
HOST_IP="$(sed -n 's/^HOST_IP=//p' .env 2>/dev/null | head -1)"
HOST_IP="${HOST_IP:-127.0.0.1}"
if [ ! -f pki/mgmt-password.txt ]; then
  openssl rand -hex 32 > pki/mgmt-password.txt
fi
MGMT_PW="$(cat pki/mgmt-password.txt)"
render() { sed -e "s|{{HOST_IP}}|$HOST_IP|g" -e "s|^  password: .*|  password: \"$MGMT_PW\"|" "$1.tpl" > "$1"; }
render auth-oauth2/config.yaml
render auth-oauth2/config-oidc.yaml
sed -e "s|{{HOST_IP}}|$HOST_IP|g" casdoor/app.conf.tpl > casdoor/app.conf
umask 077
if [ ! -f pki/ca.key ]; then
  openssl genrsa -out pki/ca.key 3072
  openssl req -x509 -new -key pki/ca.key -days 3650 \
    -subj /CN=ovpn-portal-test-ca \
    -addext "basicConstraints=critical,CA:TRUE" \
    -addext "keyUsage=critical,keyCertSign,cRLSign" \
    -out pki/ca.crt
fi
if [ ! -f pki/server.key ]; then
  openssl genrsa -out pki/server.key 2048
  openssl req -new -key pki/server.key -subj /CN=openvpn-test-server -out pki/server.csr
  printf 'keyUsage=critical,digitalSignature,keyEncipherment\nextendedKeyUsage=serverAuth\nbasicConstraints=CA:FALSE\n' > pki/server.ext
  openssl x509 -req -in pki/server.csr -CA pki/ca.crt -CAkey pki/ca.key \
    -CAcreateserial -days 825 -extfile pki/server.ext -out pki/server.crt
  rm -f pki/server.csr pki/server.ext
fi
if [ ! -f pki/mgmt-password.txt ]; then
  openssl rand -hex 32 > pki/mgmt-password.txt
fi
chmod 644 pki/ca.crt pki/server.crt pki/crl.pem 2>/dev/null || true
chmod 600 pki/*.key pki/mgmt-password.txt 2>/dev/null || true
echo "PKI 就绪：$(ls pki)"
