package app

// 可配置设置（A 段）：站点标题、品牌 logo、OIDC 参数、预置管理员 sub。
// 存储为 settings 表单行 JSONB（key=core）；首次启动用环境变量 seed，之后以库为准。
// client_secret 只在服务端保存，读取接口永远掩码。

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// OIDC 登录方式在 B 段会成为 provider 注册表的一员；现阶段作为唯一外部方式内嵌于此。
type OIDCSettings struct {
	Enabled      bool     `json:"enabled"`
	Issuer       string   `json:"issuer"`
	ClientID     string   `json:"client_id"`
	ClientSecret string   `json:"client_secret"`
	Scopes       []string `json:"scopes"`
}

type Settings struct {
	Title        string `json:"title"`
	DomainSuffix string `json:"domain_suffix"`
	// TrafficTZ 流量统计周期边界时区（IANA 名，如 Asia/Shanghai）；
	// 留空 = 跟随服务器系统时区（time.Local）。
	TrafficTZ     string       `json:"traffic_tz"`
	OIDC          OIDCSettings `json:"oidc"`
	AdminSubjects []string     `json:"admin_subjects"`
}

func (s *Settings) isAdminSub(sub string) bool {
	for _, v := range s.AdminSubjects {
		if subtle.ConstantTimeCompare([]byte(v), []byte(sub)) == 1 {
			return true
		}
	}
	return false
}

type brandingInfo struct {
	mime string
	data []byte
	etag string
}

func (a *App) settingsCopy() Settings {
	a.setMu.RLock()
	defer a.setMu.RUnlock()
	s := a.settings
	s.OIDC.Scopes = append([]string(nil), a.settings.OIDC.Scopes...)
	s.AdminSubjects = append([]string(nil), a.settings.AdminSubjects...)
	return s
}

// LoadSettings 读取（必要时用环境变量 seed）settings 与 branding，并应用到 Auth。
func (a *App) LoadSettings(ctx context.Context) error {
	s, err := loadSettingsRow(ctx, a.store)
	if err != nil {
		return err
	}
	if s == nil {
		tz := a.cfg.TrafficTZ
		if tz == "" {
			tz = serverTZName() // 首建即取服务器时区落库；此后清空=跟随系统（不再物化）
		}
		s = &Settings{
			Title:        "VPN 门户",
			DomainSuffix: a.cfg.DomainSuffix,
			TrafficTZ:    tz,
			OIDC: OIDCSettings{
				Enabled: a.cfg.OIDCIssuer != "",
				Issuer:  a.cfg.OIDCIssuer, ClientID: a.cfg.OIDCClientID,
				ClientSecret: a.cfg.OIDCClientSecret, Scopes: a.cfg.OIDCScopes,
			},
			AdminSubjects: a.cfg.AdminSubjects,
		}
		if err := saveSettingsRow(ctx, a.store, s); err != nil {
			return err
		}
	}
	if s.Title == "" {
		s.Title = "VPN 门户"
	}
	if s.DomainSuffix == "" {
		// 0003 之前的旧行没有该键：回退环境变量值
		s.DomainSuffix = a.cfg.DomainSuffix
	}
	// TrafficTZ 空值是合法状态（=跟随服务器时区），不做回填；
	// env/服务器时区只在上方 seed 新行时写入一次
	a.setMu.Lock()
	a.settings = *s
	a.setMu.Unlock()
	a.applyOIDC(ctx, s)
	return a.reloadBranding(ctx)
}

func (a *App) applyOIDC(ctx context.Context, s *Settings) {
	if a.auth == nil {
		return
	}
	if err := a.auth.Apply(ctx, s.OIDC); err != nil {
		a.logf("OIDC 配置未生效（保留旧配置）: %v", err)
	}
}

// EnsureOIDC 登录链路惰性重试：启动时 discovery 失败（如门户先于 Casdoor 就绪）
// 会让内存 provider 为空、Login 持续 503，直到管理员重新保存设置。
// 在登录入口按当前设置重跑一次 Apply 即可自愈；失败进入 30s 冷却。
func (a *App) EnsureOIDC(ctx context.Context) {
	if a.auth == nil || a.auth.Enabled() {
		return
	}
	s := a.settingsCopy()
	if !s.OIDC.Enabled {
		return
	}
	a.oidcRetryMu.Lock()
	if time.Now().Before(a.oidcRetryAt) {
		a.oidcRetryMu.Unlock()
		return
	}
	a.oidcRetryMu.Unlock()
	if err := a.auth.Apply(ctx, s.OIDC); err != nil {
		a.logf("OIDC 惰性重试失败（30s 后再试）: %v", err)
		a.oidcRetryMu.Lock()
		a.oidcRetryAt = time.Now().Add(30 * time.Second)
		a.oidcRetryMu.Unlock()
		return
	}
	a.logf("OIDC 惰性重试成功，SSO 登录已恢复")
}

func loadSettingsRow(ctx context.Context, st *Store) (*Settings, error) {
	var raw []byte
	err := st.Pool.QueryRow(ctx, `select value from settings where key='core'`).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var s Settings
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, fmt.Errorf("settings.core 解析失败: %w", err)
	}
	return &s, nil
}

func saveSettingsRow(ctx context.Context, st *Store, s *Settings) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	_, err = st.Pool.Exec(ctx, `
		insert into settings(key,value) values('core',$1)
		on conflict(key) do update set value=$1, updated_at=now()`, b)
	return err
}

var (
	// 允许 http：内网 IdP 常见；界面提示用 https
	issuerRe  = regexp.MustCompile(`^https?://[A-Za-z0-9._~%/:-]+$`)
	subjectRe = regexp.MustCompile(`^[A-Za-z0-9._-]{2,64}$`) // 与 validSub 同规则
	scopesRe  = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	// 设备域名后缀：至少两段，各段符合 DNS label 规则
	domainRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9]))+$`)
)

func sanitizeScopes(in []string) []string {
	var out []string
	seen := map[string]bool{"openid": true}
	out = append(out, "openid")
	for _, v := range in {
		v = strings.TrimSpace(v)
		if v == "" || seen[v] || !scopesRe.MatchString(v) {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

// validateSettings 返回清洗后的值；校验失败给可直接展示的消息。
// fallbackSuffix 在提交值为空时代入（与 secret 留空保持同一语义）；
// traffic_tz 例外：空 = 显式跟随服务器时区，不做代回。
func validateSettings(in Settings, fallbackSuffix string) (*Settings, error) {
	out := in
	out.Title = strings.TrimSpace(out.Title)
	if out.Title == "" {
		out.Title = "VPN 门户"
	}
	if len(out.Title) > 60 {
		return nil, &InvalidError{Code: "title_too_long", Msg: "Title must be at most 60 characters"}
	}
	out.DomainSuffix = strings.Trim(strings.ToLower(strings.TrimSpace(out.DomainSuffix)), ".")
	if out.DomainSuffix == "" {
		out.DomainSuffix = fallbackSuffix
	}
	if !domainRe.MatchString(out.DomainSuffix) || len(out.DomainSuffix) > 253 {
		return nil, &InvalidError{Code: "domain_invalid", Msg: "Domain suffix must be a lowercase domain like ov.example.com"}
	}
	out.TrafficTZ = strings.TrimSpace(out.TrafficTZ)
	if out.TrafficTZ != "" {
		if _, err := time.LoadLocation(out.TrafficTZ); err != nil {
			return nil, &InvalidError{Code: "traffic_tz_invalid", Msg: "Unknown time zone (IANA name like Asia/Shanghai), leave empty to follow the server"}
		}
	}
	out.OIDC.Issuer = strings.TrimRight(strings.TrimSpace(out.OIDC.Issuer), "/")
	out.OIDC.ClientID = strings.TrimSpace(out.OIDC.ClientID)
	out.OIDC.Scopes = sanitizeScopes(out.OIDC.Scopes)
	if out.OIDC.Enabled {
		if !issuerRe.MatchString(out.OIDC.Issuer) {
			return nil, &InvalidError{Code: "issuer_invalid", Msg: "Issuer must be an http(s) URL"}
		}
		if out.OIDC.ClientID == "" || len(out.OIDC.ClientID) > 128 {
			return nil, &InvalidError{Code: "client_id_invalid", Msg: "Invalid client ID"}
		}
	}
	var subs []string
	seen := map[string]bool{}
	for _, v := range out.AdminSubjects {
		for _, one := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == '\n' || r == ';' || r == ' ' || r == '\t' }) {
			if !subjectRe.MatchString(one) || strings.Contains(one, "--") {
				return nil, &InvalidError{Code: "subject_invalid", Msg: "Invalid admin subject: " + firstN(one, 32)}
			}
			if !seen[one] {
				seen[one] = true
				subs = append(subs, one)
			}
		}
	}
	out.AdminSubjects = subs
	return &out, nil
}

func (a *App) handleAdminSettings(w http.ResponseWriter, r *http.Request) {
	if a.auth == nil {
		writeError(w, http.StatusServiceUnavailable, "internal", "认证模块未初始化")
		return
	}
	if r.Method == http.MethodGet {
		s := a.settingsCopy()
		hasSecret := s.OIDC.ClientSecret != ""
		s.OIDC.ClientSecret = "" // 读取永远掩码
		writeJSON(w, http.StatusOK, map[string]any{
			"title":                s.Title,
			"domain_suffix":        s.DomainSuffix,
			"traffic_tz":           s.TrafficTZ,
			"traffic_tz_effective": a.trafficTZName(),
			"oidc":                 s.OIDC,
			"has_secret":           hasSecret,
			"admin_subjects":       s.AdminSubjects,
			"login_methods":        a.loginMethods(r.Context()),
		})
		return
	}
	// PUT
	var body struct {
		Title         string       `json:"title"`
		DomainSuffix  string       `json:"domain_suffix"`
		TrafficTZ     *string      `json:"traffic_tz"` // 缺省=保持旧值；显式空串=跟随服务器时区
		OIDC          OIDCSettings `json:"oidc"`
		AdminSubjects []string     `json:"admin_subjects"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid", "Request body is not valid JSON")
		return
	}
	old := a.settingsCopy()
	tz := old.TrafficTZ
	if body.TrafficTZ != nil {
		tz = *body.TrafficTZ
	}
	in := Settings{Title: body.Title, DomainSuffix: body.DomainSuffix, TrafficTZ: tz, OIDC: body.OIDC, AdminSubjects: body.AdminSubjects}
	// secret 留空表示保持已保存值（首次设置时填新值即可）
	if in.OIDC.ClientSecret == "" {
		in.OIDC.ClientSecret = old.OIDC.ClientSecret
	}
	clean, err := validateSettings(in, old.DomainSuffix)
	if err != nil {
		apiError(w, err)
		return
	}
	if clean.OIDC.Enabled && clean.OIDC.ClientSecret == "" {
		writeError(w, http.StatusBadRequest, "invalid", "启用 OIDC 需要填写 Client Secret")
		return
	}
	if !clean.OIDC.Enabled {
		clean.OIDC.ClientID, clean.OIDC.Issuer, clean.OIDC.ClientSecret = "", "", ""
	} else if err := a.auth.Test(r.Context(), clean.OIDC); err != nil {
		// 先测通再落库，失败不切换
		writeError(w, http.StatusBadRequest, "oidc_test_failed", firstN(err.Error(), 200))
		return
	}
	if err := saveSettingsRow(r.Context(), a.store, clean); err != nil {
		apiError(w, err)
		return
	}
	a.setMu.Lock()
	a.settings = *clean
	a.setMu.Unlock()
	if clean.OIDC.Enabled {
		_ = a.auth.Apply(r.Context(), clean.OIDC) // 已测通，此处切换内部 provider
	} else {
		a.auth.ApplyDisable()
	}
	u, _, _ := userFrom(r)
	_ = a.store.Audit(r.Context(), nil, AuditEntry{ActorUserID: u.ID, ActorSub: u.Sub,
		Action: "settings.update", TargetType: "settings", TargetID: "core", TargetName: "core",
		Detail: map[string]any{"oidc_enabled": clean.OIDC.Enabled}, IP: clientIP(r)})
	out := *clean
	out.OIDC.ClientSecret = ""
	writeJSON(w, http.StatusOK, map[string]any{"title": out.Title, "domain_suffix": out.DomainSuffix,
		"traffic_tz": out.TrafficTZ, "traffic_tz_effective": a.trafficTZName(),
		"oidc":           out.OIDC,
		"has_secret":     clean.OIDC.ClientSecret != "",
		"admin_subjects": out.AdminSubjects, "login_methods": a.loginMethods(r.Context())})
}

// handleOIDCTest 用请求体参数临时构造 provider 试连；已保存的 secret 留空表示用库里的。
func (a *App) handleOIDCTest(w http.ResponseWriter, r *http.Request) {
	var body OIDCSettings
	if err := json.NewDecoder(io.LimitReader(r.Body, 8*1024)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid", "Request body is not valid JSON")
		return
	}
	body.Scopes = nil
	if body.ClientSecret == "" {
		body.ClientSecret = a.settingsCopy().OIDC.ClientSecret
	}
	clean, err := validateSettings(Settings{OIDC: OIDCSettings{Enabled: true,
		Issuer: body.Issuer, ClientID: body.ClientID, ClientSecret: body.ClientSecret}},
		a.settingsCopy().DomainSuffix)
	if err != nil {
		apiError(w, err)
		return
	}
	if err := a.auth.Test(r.Context(), clean.OIDC); err != nil {
		writeError(w, http.StatusBadRequest, "oidc_test_failed", firstN(err.Error(), 200))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// loginMethods 列出登录页可展示的登录方式：oidc 看设置，local 看是否已有口令账号
// （管理员建号/重置口令后自动出现，无需单独开关）。查询失败按无本地账号处理。
func (a *App) loginMethods(ctx context.Context) []string {
	s := a.settingsCopy()
	var m []string
	if s.OIDC.Enabled {
		m = append(m, "oidc")
	}
	if ok, err := a.store.HasLocalUsers(ctx); err == nil && ok {
		m = append(m, "local")
	}
	return m
}

// ---------- branding ----------

func (a *App) reloadBranding(ctx context.Context) error {
	var mime string
	var data []byte
	err := a.store.Pool.QueryRow(ctx, `select mime, data from branding_asset where id=1`).Scan(&mime, &data)
	if errors.Is(err, pgx.ErrNoRows) {
		a.setMu.Lock()
		a.branding = nil
		a.setMu.Unlock()
		return nil
	}
	if err != nil {
		return err
	}
	sum := sha256.Sum256(data)
	bi := &brandingInfo{mime: mime, data: data, etag: hex.EncodeToString(sum[:8])}
	a.setMu.Lock()
	a.branding = bi
	a.setMu.Unlock()
	return nil
}

// handleLogo 公开：登录页也要用。
func (a *App) handleLogo(w http.ResponseWriter, r *http.Request) {
	a.setMu.RLock()
	bi := a.branding
	a.setMu.RUnlock()
	if bi == nil {
		http.NotFound(w, r)
		return
	}
	tag := `"` + bi.etag + `"`
	if r.Header.Get("If-None-Match") == tag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("ETag", tag)
	w.Header().Set("Cache-Control", "public, max-age=300")
	w.Header().Set("Content-Type", bi.mime)
	w.Write(bi.data)
}

const maxLogoBytes = 512 * 1024

var logoMimes = map[string]string{
	"\x89PNG\r\n\x1a\n": "image/png",
	"\xff\xd8\xff":      "image/jpeg",
	"GIF87a":            "image/gif",
	"GIF89a":            "image/gif",
}

// sniffLogoType 只放行位图与 svg；svg 须以 <svg 或 xml 注释开头。
func sniffLogoType(b []byte) string {
	for magic, mime := range logoMimes {
		if strings.HasPrefix(string(b), magic) {
			return mime
		}
	}
	head := strings.TrimSpace(string(b[:min(200, len(b))]))
	if strings.HasPrefix(head, "<svg") || (strings.HasPrefix(head, "<") && strings.Contains(head, "<svg")) {
		return "image/svg+xml"
	}
	return ""
}

func (a *App) handleAdminLogo(w http.ResponseWriter, r *http.Request) {
	u, _, _ := userFrom(r)
	if r.Method == http.MethodDelete {
		if _, err := a.store.Pool.Exec(r.Context(), `delete from branding_asset where id=1`); err != nil {
			apiError(w, err)
			return
		}
		_ = a.reloadBranding(r.Context())
		a.auditSettings(r, u, "branding.logo.delete")
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}
	b, err := io.ReadAll(io.LimitReader(r.Body, maxLogoBytes+1))
	if err != nil || len(b) == 0 {
		writeError(w, http.StatusBadRequest, "invalid", "logo 内容为空")
		return
	}
	if len(b) > maxLogoBytes {
		writeError(w, http.StatusBadRequest, "invalid", "logo 超过 512KB")
		return
	}
	mime := sniffLogoType(b)
	if mime == "" {
		writeError(w, http.StatusBadRequest, "invalid", "仅支持 PNG / JPEG / GIF / SVG")
		return
	}
	if _, err := a.store.Pool.Exec(r.Context(), `
		insert into branding_asset(id,mime,data) values(1,$1,$2)
		on conflict(id) do update set mime=$1, data=$2, updated_at=now()`, mime, b); err != nil {
		apiError(w, err)
		return
	}
	_ = a.reloadBranding(r.Context())
	a.auditSettings(r, u, "branding.logo.update")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "mime": mime, "bytes": len(b)})
}

func (a *App) auditSettings(r *http.Request, u *User, action string) {
	if u == nil {
		return
	}
	_ = a.store.Audit(r.Context(), nil, AuditEntry{ActorUserID: u.ID, ActorSub: u.Sub,
		Action: action, TargetType: "settings", TargetID: "branding", TargetName: "branding",
		Detail: map[string]any{}, IP: clientIP(r)})
}
