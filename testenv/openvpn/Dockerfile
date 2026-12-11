FROM alpine:3.21
RUN apk add --no-cache openvpn openssl
COPY server.conf /etc/openvpn/server.conf
COPY entrypoint.sh /entrypoint.sh
RUN chmod +x /entrypoint.sh
ENTRYPOINT ["/entrypoint.sh"]
