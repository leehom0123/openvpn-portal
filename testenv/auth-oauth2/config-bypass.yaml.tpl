http:
  listen: ":19092"
  baseurl: "http://{{HOST_IP}}:19092/"
  secret: "Zk3vTq7nYs2mDx6rAe9pLc4wKh8uJb5g"
oauth2:
  issuer: "http://{{HOST_IP}}:18892"
  client:
    id: "vpn-test-app"
    secret: "vpnTestAppSecret0123456789ab"
  validate:
    expression: "openvpn.commonName.endsWith('--' + user.subject)"
  openvpn-username: "user.subject"
openvpn:
  addr: "tcp://127.0.0.1:18081"
  password: "REPLACED_BY_INIT_PKI"
  bypass:
    # e2e 在发证后用 run-e2e.sh 渲染本文件（占位符替换为设备 CN）
    common-names:
      - "{{BYPASS_CN}}"
log:
  level: INFO
