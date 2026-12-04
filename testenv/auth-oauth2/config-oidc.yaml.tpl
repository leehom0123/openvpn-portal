http:
  listen: ":19091"
  baseurl: "http://{{HOST_IP}}:19091/"
  secret: "Zk3vTq7nYs2mDx6rAe9pLc4wKh8uJb5g"
oauth2:
  issuer: "http://{{HOST_IP}}:18892"
  client:
    id: "vpn-test-app"
    secret: "vpnTestAppSecret0123456789ab"
  scopes:
    - openid
    - profile
    - email
  validate:
    # 与主实例一致：证书 CN 必须以 --<Casdoor sub> 结尾
    expression: "openvpn.commonName.endsWith('--' + user.subject)"
  openvpn-username: "user.subject"
  nonce: true
  pkce: true
openvpn:
  # 连 mock-mgmt.py（协议级模拟 webauth 客户端），不碰真 openvpn
  addr: "tcp://127.0.0.1:18082"
  password: "REPLACED_BY_INIT_PKI"
log:
  level: INFO
