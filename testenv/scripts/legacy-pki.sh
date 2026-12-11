#!/bin/sh
# 生成“存量 EasyRSA 体系”物料：用同一测试 CA 经 openssl ca 签两张客户端证书
# （带 clientAuth EKU，与 EasyRSA 一致），吊销其中一张并生成 index.txt / crl.pem，
# 用于验证门户的既有 CRL 迁移导入。可重复执行（每次重建 pki/legacy）。
set -eu
cd "$(dirname "$0")/.."
D="$(pwd)/pki/legacy"
rm -rf "$D"; mkdir -p "$D/newcerts"
: > "$D/index.txt"
echo 3001 > "$D/serial"
echo 0100 > "$D/crlnumber"   # openssl 要求偶数位十六进制
printf '[client_ext]\nextendedKeyUsage=critical,clientAuth\nbasicConstraints=CA:FALSE\n' > "$D/client.ext"
cat > "$D/ca.cnf" <<CNF
[ca]
default_ca = CA_default
[CA_default]
dir            = $D
database       = $D/index.txt
new_certs_dir  = $D/newcerts
serial         = $D/serial
crlnumber      = $D/crlnumber
default_md     = sha256
default_days   = 825
default_crl_days = 30
preserve       = no
policy         = policy_loose
email_in_dn    = no
unique_subject = no
[policy_loose]
commonName = supplied
CNF

sign() { # $1=CN $2=输出名
  openssl req -new -newkey rsa:2048 -nodes -keyout "$D/$2.key" -subj "/CN=$1" -out "$D/$2.csr" 2>/dev/null
  # openssl 3 不认 ca.cnf 里的 extfile 键来定位 -extensions 节，须命令行显式给
  openssl ca -batch -config "$D/ca.cnf" -extfile "$D/client.ext" \
    -cert pki/ca.crt -keyfile pki/ca.key \
    -extensions client_ext -in "$D/$2.csr" -out "$D/$2.crt"
}
sign legacy-a cert-a
sign legacy-b cert-b
openssl ca -batch -config "$D/ca.cnf" -cert pki/ca.crt -keyfile pki/ca.key \
  -revoke "$D/cert-a.crt"
openssl ca -config "$D/ca.cnf" -cert pki/ca.crt -keyfile pki/ca.key \
  -gencrl -out "$D/crl.pem"
echo "legacy 物料就绪：$D/{crl.pem,index.txt,cert-a.crt,cert-b.crt}"
