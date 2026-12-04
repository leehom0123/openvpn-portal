package app

import (
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config 全部通过环境变量注入（容器友好），带默认值。
type Config struct {
	Listen       string
	PublicURL    string
	CookieSecure bool

	DBURL string

	OIDCIssuer       string
	OIDCClientID     string
	OIDCClientSecret string
	OIDCScopes       []string

	AdminSubjects []string
	DefaultGroup  string

	CAFile  string
	CAKey   string
	CRLPath string
	CCDDir  string
	Netmask string // CCD ifconfig-push 掩码
	CertTTL time.Duration

	DomainSuffix string
	PoolStart    net.IP
	PoolEnd      net.IP

	StatusFile  string
	SessionTTL  time.Duration
	DownloadTTL time.Duration

	TrafficTZ string

	DNSHookCmd string
}

func envStr(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return def
}

func envBool(key string, def bool) bool {
	if v, ok := os.LookupEnv(key); ok {
		b, err := strconv.ParseBool(v)
		if err == nil {
			return b
		}
	}
	return def
}

func envDur(key string, def time.Duration) (time.Duration, error) {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			return 0, fmt.Errorf("环境变量 %s: %w", key, err)
		}
		return d, nil
	}
	return def, nil
}

func LoadConfig() (*Config, error) {
	c := &Config{
		Listen:       envStr("LISTEN", "127.0.0.1:8080"),
		PublicURL:    strings.TrimRight(envStr("PUBLIC_URL", "http://127.0.0.1:8080"), "/"),
		CookieSecure: envBool("COOKIE_SECURE", false),
		DBURL:        envStr("DB_URL", ""),

		OIDCIssuer:       envStr("OIDC_ISSUER", ""),
		OIDCClientID:     envStr("OIDC_CLIENT_ID", ""),
		OIDCClientSecret: envStr("OIDC_CLIENT_SECRET", ""),
		OIDCScopes:       strings.Split(envStr("OIDC_SCOPES", "openid,profile,email"), ","),

		AdminSubjects: splitCSV(envStr("ADMIN_SUBJECTS", "")),
		DefaultGroup:  envStr("DEFAULT_GROUP", "default"),

		CAFile:  envStr("PKI_CA_CERT", ""),
		CAKey:   envStr("PKI_CA_KEY", ""),
		CRLPath: envStr("PKI_CRL", ""),
		CCDDir:  envStr("PKI_CCD_DIR", ""),
		Netmask: envStr("VPN_NETMASK", "255.255.255.0"),
		CertTTL: 365 * 24 * time.Hour,

		DomainSuffix: envStr("DOMAIN_SUFFIX", "vpn.example.com"),

		StatusFile: envStr("STATUS_FILE", ""),
		// 仅作统计时区的初始值；未设置时进设置页默认取服务器时区
		TrafficTZ: envStr("TRAFFIC_TZ", ""),

		DNSHookCmd: envStr("DNS_HOOK_CMD", ""),
	}
	var err error
	if c.CertTTL, err = envDur("CERT_TTL", c.CertTTL); err != nil {
		return nil, err
	}
	if c.SessionTTL, err = envDur("SESSION_TTL", 72*time.Hour); err != nil {
		return nil, err
	}
	if c.DownloadTTL, err = envDur("DOWNLOAD_TTL", 15*time.Minute); err != nil {
		return nil, err
	}
	start := envStr("VPN_POOL_START", "")
	end := envStr("VPN_POOL_END", "")
	if start == "" || end == "" {
		return nil, fmt.Errorf("需要配置 VPN_POOL_START 与 VPN_POOL_END")
	}
	c.PoolStart = net.ParseIP(start).To4()
	c.PoolEnd = net.ParseIP(end).To4()
	if c.PoolStart == nil || c.PoolEnd == nil {
		return nil, fmt.Errorf("VPN_POOL_START/END 必须是 IPv4")
	}
	if ipToU32(c.PoolEnd) < ipToU32(c.PoolStart) {
		return nil, fmt.Errorf("VPN_POOL_END 小于 START")
	}
	if c.DBURL == "" || c.CAFile == "" || c.CAKey == "" {
		return nil, fmt.Errorf("缺少必要配置：DB_URL/PKI_CA_CERT/PKI_CA_KEY")
	}
	// OIDC 不再要求 env 必填：A 段起以 settings 表为准，env 仅做首次 seed
	return c, nil
}

func splitCSV(s string) []string {
	if s == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func ipToU32(ip net.IP) uint32 {
	v4 := ip.To4()
	return uint32(v4[0])<<24 | uint32(v4[1])<<16 | uint32(v4[2])<<8 | uint32(v4[3])
}

func u32ToIP(v uint32) net.IP {
	return net.IPv4(byte(v>>24), byte(v>>16), byte(v>>8), byte(v)).To4()
}
