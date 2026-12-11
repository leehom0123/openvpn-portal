http:
  listen: ":19090"
  baseurl: "http://{{HOST_IP}}:19090/"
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
    # 证书 CN = <label>--<subject>：必须是本人（Casdoor sub）的设备证书
    expression: "openvpn.commonName.endsWith('--' + user.subject)"
  openvpn-username: "user.subject"
  nonce: true
  pkce: true
openvpn:
  addr: "tcp://127.0.0.1:18081"
  password: "REPLACED_BY_INIT_PKI"
log:
  level: INFO
