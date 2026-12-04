package app

import (
	"log"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/leehom0123/openvpn-portal/backend/internal/pki"
	"github.com/leehom0123/openvpn-portal/backend/internal/status"
)

// App 组装全部依赖，处理器都以方法挂在这里。
type App struct {
	cfg   *Config
	store *Store
	ca    *pki.CA
	caPEM string
	auth  *Auth
	st    *status.Reader
	log   *log.Logger
	crlMu sync.Mutex
	// crlFP/crlNext：上次写盘的吊销集指纹与 nextUpdate（crlMu 保护）。
	// 内容未变且未到临期时跳过写盘，运维侧 PathModified 只在真实变更时触发 reload。
	crlFP   string
	crlNext time.Time
	// jobMu：同步任务按键执行锁（ccd 按 CN、dns 按 label），
	// 保证同键任务串行、hook 生效期间不被同键新任务越过。
	jobMu sync.Map
	// settings/branding：运行时可配置项（LoadSettings 装载，管理端热更新），setMu 保护
	setMu    sync.RWMutex
	settings Settings
	branding *brandingInfo
	// traf：流量采样器（相邻快照差值 → device_traffic 分钟增量）
	traf *trafficSampler
}

func NewApp(cfg *Config, store *Store, ca *pki.CA, auth *Auth, st *status.Reader, logger *log.Logger) (*App, error) {
	certPem, err := os.ReadFile(cfg.CAFile)
	if err != nil {
		return nil, err
	}
	if auth == nil {
		auth = NewAuth(cfg)
	}
	return &App{cfg: cfg, store: store, ca: ca, caPEM: string(certPem),
		auth: auth, st: st, log: logger, traf: newTrafficSampler()}, nil
}

func (a *App) logf(format string, v ...any) { a.log.Printf(format, v...) }

// RebuildCRL 的包装放在 main 启动时调用；此处提供模板渲染。
type ovpnFields struct {
	RemoteHost string
	RemotePort string
	Proto      string
	Extra      string
}

// 模板刻意不含 auth-user-pass：webauth 流程不用口令凭据，
// 且该行会让 OpenVPN Connect（移动端尤甚）在导入时强制要求填用户名/密码。
var defaultOvpnTemplate = `client
dev tun
proto {{PROTO}}
remote {{REMOTE_HOST}} {{REMOTE_PORT}}
resolv-retry infinite
nobind
persist-key
persist-tun
remote-cert-tls server
verify-x509-name '{{SERVER_CN}}' name
verb 3
{{EXTRA}}<ca>
{{CA}}
</ca>
<cert>
{{CERT}}
</cert>
<key>
{{KEY}}
</key>
`

// renderOVPN 渲染一次性领取的 .ovpn（含私钥）。
// SERVER_CN 可在 OVPN_SERVER_CN 指定；默认不校验服务器 CN，仅用 remote-cert-tls。
func (a *App) renderOVPN(issue *pki.IssueResult) string {
	f := ovpnFields{
		RemoteHost: envStr("OVPN_REMOTE_HOST", "ov.gzbit.cn"),
		RemotePort: envStr("OVPN_REMOTE_PORT", "13333"),
		Proto:      envStr("OVPN_PROTO", "udp"),
		Extra:      envStr("OVPN_EXTRA", ""),
	}
	if f.Extra != "" && !strings.HasSuffix(f.Extra, "\n") {
		f.Extra += "\n"
	}
	serverCN := envStr("OVPN_SERVER_CN", "")
	tpl := defaultOvpnTemplate
	if custom := envStr("OVPN_TEMPLATE_FILE", ""); custom != "" {
		b, err := readFileOr(custom)
		if err == nil {
			tpl = string(b)
		} else {
			a.logf("读取 OVPN 模板失败，使用内置模板: %v", err)
		}
	}
	if serverCN == "" {
		// 未配置服务器 CN 时整行去掉，避免客户端报参数缺失
		tpl = strings.Replace(tpl, "verify-x509-name '{{SERVER_CN}}' name\n", "", 1)
	}
	repl := strings.NewReplacer(
		"{{REMOTE_HOST}}", f.RemoteHost,
		"{{REMOTE_PORT}}", f.RemotePort,
		"{{PROTO}}", f.Proto,
		"{{EXTRA}}", f.Extra,
		"{{SERVER_CN}}", serverCN,
		"{{CA}}", strings.TrimSpace(a.caCPEM()),
		"{{CERT}}", strings.TrimSpace(issue.CertPEM),
		"{{KEY}}", strings.TrimSpace(issue.KeyPEM),
	)
	return repl.Replace(tpl) + "\n"
}

func (a *App) caCPEM() string { return a.caPEM }

func readFileOr(path string) ([]byte, error) { return os.ReadFile(path) }
