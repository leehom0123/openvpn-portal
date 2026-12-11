#!/bin/sh
# CA 与服务器证书由 scripts/init-pki.sh 预生成到 ./pki。
set -eu
mkdir -p /pki/ccd
# 等门户写出有效 CRL（crl-verify 启动即校验）
i=0
until [ -s /pki/crl.pem ] && grep -q "BEGIN X509 CRL" /pki/crl.pem; do
  i=$((i+1)); [ "$i" -gt 120 ] && { echo "等待 /pki/crl.pem 超时"; exit 1; }
  sleep 1
done
exec openvpn --config /etc/openvpn/server.conf
