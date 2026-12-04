# 多阶段构建：前端 → Go（内嵌 dist）→ 最小运行层
FROM node:22-alpine AS web
WORKDIR /src
COPY frontend/package.json frontend/package-lock.json ./
RUN npm ci
COPY frontend/ ./
RUN npm run build

FROM golang:1.26-alpine AS build
WORKDIR /src
COPY backend/go.mod backend/go.sum ./
RUN go mod download
COPY backend/ ./
COPY --from=web /src/dist ./web/dist
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "-s -w" -o /out/ovpn-portal ./cmd/portal

FROM scratch
COPY --from=build /out/ovpn-portal /ovpn-portal
# 供 OIDC discovery / DNS 钩子外呼使用
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /usr/local/go/lib/time/zoneinfo.zip /usr/share/zoneinfo/zoneinfo.zip
ENV TZ=UTC
EXPOSE 8080
ENTRYPOINT ["/ovpn-portal"]
