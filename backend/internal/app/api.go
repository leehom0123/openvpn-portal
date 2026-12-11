package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/leehom0123/openvpn-portal/backend/internal/status"
)

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, code int, ecode, msg string) {
	writeJSON(w, code, map[string]any{"error": map[string]string{"code": ecode, "message": msg}})
}

// apiError 把业务错误映射到 HTTP。
func apiError(w http.ResponseWriter, err error) {
	var ce *ConflictError
	var ie *InvalidError
	switch {
	case errors.Is(err, ErrQuota):
		writeError(w, http.StatusConflict, "quota_exceeded", "设备名额已满，请联系管理员调整")
	case errors.Is(err, ErrDisabled):
		writeError(w, http.StatusForbidden, "disabled", "账号已停用")
	case errors.Is(err, ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "对象不存在或链接已失效")
	case errors.Is(err, ErrForbidden):
		writeError(w, http.StatusForbidden, "forbidden", "无权操作")
	case errors.As(err, &ce):
		writeError(w, http.StatusConflict, ce.code(), ce.Msg)
	case errors.As(err, &ie):
		writeError(w, http.StatusUnprocessableEntity, ie.code(), ie.Msg)
	default:
		writeError(w, http.StatusInternalServerError, "internal", "服务器内部错误")
	}
}

func (a *App) Routes(static fs.FS) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/meta", a.handleMeta)
	mux.HandleFunc("GET /api/auth/login", a.handleLogin)
	mux.HandleFunc("GET /api/auth/callback", a.handleAuthCallback)
	mux.HandleFunc("POST /api/auth/login-local", a.csrf(a.handleLocalLogin))
	mux.HandleFunc("POST /api/auth/logout", a.requireAuth(a.auth.Logout(a.store)))
	mux.HandleFunc("POST /api/account/password", a.requireAuth(a.csrf(a.handleChangePassword)))
	mux.HandleFunc("POST /api/account/shortname", a.requireAuth(a.csrf(a.handleAccountShortname)))
	mux.HandleFunc("GET /api/branding/logo", a.handleLogo)
	mux.HandleFunc("GET /api/downloads/{token}", a.handleDownload)
	mux.HandleFunc("GET /pki/ca.crt", a.handleCA)
	mux.HandleFunc("GET /pki/crl.pem", a.handleCRL)

	mux.HandleFunc("GET /api/me", a.requireAuth(a.handleMe))
	mux.HandleFunc("GET /api/devices", a.requireAuth(a.handleDevicesList)) // ?online=1 即在线会话
	mux.HandleFunc("POST /api/devices", a.requireAuth(a.csrf(a.handleDeviceCreate)))
	mux.HandleFunc("GET /api/devices/{id}", a.requireAuth(a.handleDeviceGet))
	mux.HandleFunc("GET /api/devices/{id}/download", a.requireAuth(a.handleDeviceRedownload))
	mux.HandleFunc("PATCH /api/devices/{id}", a.requireAuth(a.csrf(a.handleDeviceRename)))
	mux.HandleFunc("POST /api/devices/{id}/renew", a.requireAuth(a.csrf(a.handleDeviceRenew)))
	mux.HandleFunc("POST /api/devices/{id}/revoke", a.requireAuth(a.csrf(a.handleDeviceRevoke)))
	mux.HandleFunc("DELETE /api/devices/{id}", a.requireAuth(a.csrf(a.handleDeviceDelete)))
	mux.HandleFunc("GET /api/traffic", a.requireAuth(a.handleTraffic))
	mux.HandleFunc("GET /api/dashboard/site", a.requireAdmin(a.handleDashboardSite))

	mux.HandleFunc("GET /api/admin/users", a.requireAdmin(a.handleAdminUsers))
	mux.HandleFunc("POST /api/admin/users", a.requireAdmin(a.csrf(a.handleAdminUserCreate)))
	mux.HandleFunc("PATCH /api/admin/users/{id}", a.requireAdmin(a.csrf(a.handleAdminUserPatch)))
	mux.HandleFunc("GET /api/admin/settings", a.requireAdmin(a.handleAdminSettings))
	mux.HandleFunc("PUT /api/admin/settings", a.requireAdmin(a.csrf(a.handleAdminSettings)))
	mux.HandleFunc("POST /api/admin/settings/oidc/test", a.requireAdmin(a.csrf(a.handleOIDCTest)))
	mux.HandleFunc("PUT /api/admin/branding/logo", a.requireAdmin(a.csrf(a.handleAdminLogo)))
	mux.HandleFunc("DELETE /api/admin/branding/logo", a.requireAdmin(a.csrf(a.handleAdminLogo)))
	mux.HandleFunc("GET /api/admin/groups", a.requireAdmin(a.handleAdminGroups))
	mux.HandleFunc("POST /api/admin/groups", a.requireAdmin(a.csrf(a.handleAdminGroupCreate)))
	mux.HandleFunc("PATCH /api/admin/groups/{id}", a.requireAdmin(a.csrf(a.handleAdminGroupPatch)))
	mux.HandleFunc("DELETE /api/admin/groups/{id}", a.requireAdmin(a.csrf(a.handleAdminGroupDelete)))
	mux.HandleFunc("GET /api/admin/syncjobs", a.requireAdmin(a.handleAdminSyncJobs))
	mux.HandleFunc("POST /api/admin/syncjobs/{id}/retry", a.requireAdmin(a.csrf(a.handleAdminSyncRetry)))
	mux.HandleFunc("GET /api/admin/audit", a.requireAdmin(a.handleAdminAudit))

	mux.Handle("/", a.staticHandler(static))
	handler := a.sessions(a.store)(mux)
	return withRecover(handler, a)
}

// handleLogin 登录入口先做惰性重试：修复启动时 provider 未就绪导致的
// 内存 provider 空缺（详见 EnsureOIDC）。
func (a *App) handleLogin(w http.ResponseWriter, r *http.Request) {
	a.EnsureOIDC(r.Context())
	a.auth.Login(w, r)
}

func (a *App) handleAuthCallback(w http.ResponseWriter, r *http.Request) {
	a.EnsureOIDC(r.Context())
	settings := a.settingsCopy()
	a.auth.Callback(w, r, a.store, &settings)
}

func withRecover(h http.Handler, a *App) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				a.logf("panic: %v", rec)
				writeError(w, http.StatusInternalServerError, "internal", "服务器内部错误")
			}
		}()
		h.ServeHTTP(w, r)
	})
}

// ---------- 中间件 ----------

func (a *App) requireAuth(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u, _, ok := userFrom(r)
		if !ok {
			writeError(w, http.StatusUnauthorized, "unauthenticated", "Please sign in")
			return
		}
		if u.Disabled {
			writeError(w, http.StatusForbidden, "disabled", "Account disabled, contact an admin")
			return
		}
		h(w, r)
	}
}

func (a *App) requireAdmin(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u, _, ok := userFrom(r)
		if !ok {
			writeError(w, http.StatusUnauthorized, "unauthenticated", "Please sign in")
			return
		}
		if u.Disabled || u.Role != "admin" {
			writeError(w, http.StatusForbidden, "forbidden", "Admin privileges required")
			return
		}
		h(w, r)
	}
}

func (a *App) csrf(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !requireCSRF(r) {
			writeError(w, http.StatusForbidden, "csrf", "Missing X-CSRF header")
			return
		}
		h(w, r)
	}
}

// ---------- 公共 ----------

func (a *App) handleMeta(w http.ResponseWriter, r *http.Request) {
	snap := a.st.Snapshot()
	s := a.settingsCopy()
	a.setMu.RLock()
	hasLogo := a.branding != nil
	a.setMu.RUnlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"domain_suffix":  s.DomainSuffix,
		"status_updated": snap.Updated.Format(time.RFC3339),
		"status_stale":   snap.Stale,
		"title":          s.Title,
		"has_logo":       hasLogo,
		"login_methods":  a.loginMethods(r.Context()),
	})
}

func (a *App) handleCA(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/x-pem-file")
	io.WriteString(w, a.caPEM)
}

func (a *App) handleCRL(w http.ResponseWriter, r *http.Request) {
	b, err := os.ReadFile(a.cfg.CRLPath)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "CRL not generated yet")
		return
	}
	w.Header().Set("Content-Type", "application/x-pem-file")
	w.Write(b)
}

// handleDownload 一次性领取 .ovpn；链接本身就是凭据。
func (a *App) handleDownload(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var actor *User
	if u, _, ok := userFrom(r); ok {
		actor = u
	}
	cfgStr, devName, devLabel, err := a.ClaimDownload(r.Context(), r.PathValue("token"), actor, clientIP(r))
	if err != nil {
		apiError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/x-openvpn-profile")
	w.Header().Set("Content-Disposition", ovpnDisposition(devName, devLabel))
	io.WriteString(w, cfgStr)
}

// ---------- 会话 ----------

func (a *App) handleMe(w http.ResponseWriter, r *http.Request) {
	u, g, _ := userFrom(r)
	used, err := a.store.QuotaUsed(r.Context(), u.ID)
	if err != nil {
		apiError(w, err)
		return
	}
	var phc string
	_ = a.store.PasswordHash(r.Context(), u.ID, &phc)
	writeJSON(w, http.StatusOK, map[string]any{
		"id": u.ID, "sub": u.Sub, "name": u.Name, "email": u.Email,
		"role": u.Role, "disabled": u.Disabled, "shortname": u.Shortname,
		"group":        g,
		"quota_used":   used,
		"has_password": phc != "",
	})
}

// ---------- 设备 ----------

// canViewDevice 实现可见性：管理员全部；按查看者组的 visibility 取 同用户/同组/全员。
func (a *App) canViewDevice(viewer *User, group *Group, d *DeviceRow) bool {
	if viewer.Role == "admin" || d.UserID == viewer.ID {
		return true
	}
	switch group.Visibility {
	case "everyone":
		return true
	case "group":
		return viewer.GroupID == d.OwnerGroupID
	default: // user
		return false
	}
}

func (a *App) visibleDevicesWhere(viewer *User, group *Group) (string, []any) {
	if viewer.Role == "admin" || group.Visibility == "everyone" {
		return "", nil
	}
	if group.Visibility == "group" {
		return ` and d.user_id in (select id from users where group_id=$1)`, []any{viewer.GroupID}
	}
	return ` and d.user_id = $1`, []any{viewer.ID}
}

func (a *App) fetchDevices(ctx context.Context, viewer *User, group *Group, q string, cnFilter []string) ([]*DeviceRow, error) {
	where, args := a.visibleDevicesWhere(viewer, group)
	pos := len(args)
	if q != "" {
		pos++
		where += ` and (d.name ilike $` + strconv.Itoa(pos) + ` or d.label ilike $` + strconv.Itoa(pos) +
			` or d.vpn_ip::text like $` + strconv.Itoa(pos) + `)`
		args = append(args, "%"+strings.ReplaceAll(q, "%", "\\%")+"%")
	}
	if len(cnFilter) > 0 {
		pos++
		where += ` and d.cn = any($` + strconv.Itoa(pos) + `)`
		args = append(args, cnFilter)
	}
	rows, err := a.store.Pool.Query(ctx, `select `+deviceCols+deviceFrom+
		`where true`+where+` order by d.issued_at desc`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*DeviceRow
	for rows.Next() {
		var d DeviceRow
		if err := rows.Scan(&d.ID, &d.UserID, &d.OwnerName, &d.OwnerGroupID, &d.Shortname, &d.Name, &d.Label, &d.CN, &d.VPNIP,
			&d.CertSerial, &d.Fingerprint, &d.NotBefore, &d.NotAfter, &d.Status,
			&d.RevokeReason, &d.Note, &d.Transport, &d.IssuedAt, &d.RenewedAt, &d.RevokedAt); err != nil {
			return nil, err
		}
		out = append(out, &d)
	}
	return out, rows.Err()
}

func (a *App) deviceJSON(d *DeviceRow, viewer *User, snap *status.Snapshot) map[string]any {
	mine := d.UserID == viewer.ID
	// 管理员代管：可操作并查看设备明细（配额、审计仍记在操作者与属主名下）
	op := mine || viewer.Role == "admin"
	online := map[string]any{"connected": false}
	if c := snap.ClientForCN(d.CN); c != nil {
		online["connected"] = true
		if op {
			online["since"] = c.Since.Format(time.RFC3339)
			// 客户端视角：down=服务端已发出、up=服务端已收到（OpenVPN status 列语义换算）
			online["bytes_down"] = c.BytesTx
			online["bytes_up"] = c.BytesRx
			online["real_addr"] = c.RealAddr
			// 实时速率与 /api/traffic 同口径：2 分钟内的成对样本；离线时采样器已清除条目
			if rate, ok := a.RateFor(d.CN); ok && freshRate(rate) {
				online["rate"] = map[string]float64{"rx": rate.Rx, "tx": rate.Tx}
			}
		}
	}
	statusVal := d.Status
	if statusVal == "active" && d.NotAfter.Before(time.Now()) {
		statusVal = "expired"
	}
	result := map[string]any{
		"id": d.ID, "name": d.Name, "label": d.Label,
		"domain": a.DeviceDomain(d),
		"vpn_ip": d.VPNIP, "status": statusVal,
		"not_after": d.NotAfter, "online": online,
		"transport": d.Transport,
		"mine":      mine, "can_operate": op && !viewer.Disabled,
		"owner": map[string]any{"id": d.UserID, "name": d.OwnerName},
	}
	if op {
		result["cn"] = d.CN
		result["cert_serial"] = d.CertSerial
		result["fingerprint"] = d.Fingerprint
		result["not_before"] = d.NotBefore
		result["issued_at"] = d.IssuedAt
		result["renewed_at"] = d.RenewedAt
		result["revoked_at"] = d.RevokedAt
		result["revoke_reason"] = d.RevokeReason
		result["note"] = d.Note
	}
	return result
}

func (a *App) handleDevicesList(w http.ResponseWriter, r *http.Request) {
	u, g, _ := userFrom(r)
	snap := a.st.Snapshot()
	// ?online=1：只列在线会话（原 /api/sessions 并入此处，序列化共用 deviceJSON）
	var cns []string
	if r.URL.Query().Get("online") == "1" {
		cns = make([]string, 0, len(snap.Clients))
		for cn := range snap.Clients {
			cns = append(cns, cn)
		}
	}
	devs, err := a.fetchDevices(r.Context(), u, g, r.URL.Query().Get("q"), cns)
	if err != nil {
		apiError(w, err)
		return
	}
	items := make([]map[string]any, 0, len(devs))
	for _, d := range devs {
		items = append(items, a.deviceJSON(d, u, snap))
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "total": len(items)})
}

func (a *App) loadVisibleDevice(w http.ResponseWriter, r *http.Request) (*User, *DeviceRow, bool) {
	u, g, _ := userFrom(r)
	d, err := a.GetDevice(r.Context(), r.PathValue("id"))
	if err != nil {
		apiError(w, err)
		return u, nil, false
	}
	if !a.canViewDevice(u, g, d) {
		writeError(w, http.StatusNotFound, "not_found", "对象不存在或链接已失效")
		return u, nil, false
	}
	return u, d, true
}

// canOperateDevice 写操作（改名/换证/吊销/删除/重下载）：属主或管理员。
// 组可见性只读；配额与审计仍按属主计。
func canOperateDevice(u *User, d *DeviceRow) bool {
	return d.UserID == u.ID || u.Role == "admin"
}

func (a *App) requireDeviceOp(w http.ResponseWriter, r *http.Request) (*User, *DeviceRow, bool) {
	u, d, ok := a.loadVisibleDevice(w, r)
	if !ok {
		return u, nil, false
	}
	if !canOperateDevice(u, d) {
		writeError(w, http.StatusForbidden, "forbidden", "Only the device owner or an admin can operate this device")
		return u, nil, false
	}
	return u, d, true
}

func (a *App) handleDeviceGet(w http.ResponseWriter, r *http.Request) {
	u, d, ok := a.loadVisibleDevice(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, a.deviceJSON(d, u, a.st.Snapshot()))
}

func (a *App) handleDeviceCreate(w http.ResponseWriter, r *http.Request) {
	u, _, _ := userFrom(r)
	var body struct {
		Name, Label, Note, Transport string
		TtlDays                      int `json:"ttl_days"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid", "Request body is not valid JSON")
		return
	}
	dev, token, err := a.IssueDevice(r.Context(), u, body.Name, body.Label, body.Note, body.TtlDays, body.Transport)
	if err != nil {
		apiError(w, err)
		return
	}
	a.writeClaim(w, http.StatusCreated, dev, u, token)
}

func (a *App) handleDeviceRenew(w http.ResponseWriter, r *http.Request) {
	u, d, ok := a.requireDeviceOp(w, r)
	if !ok {
		return
	}
	var body struct {
		TtlDays   int    `json:"ttl_days"`
		Transport string `json:"transport"`
	}
	json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body) // 空 body 容忍：走服务器默认有效期、沿用原协议
	owner, err := a.store.UserByID(r.Context(), d.UserID)
	if err != nil {
		apiError(w, err)
		return
	}
	dev, token, err := a.RenewDevice(r.Context(), u, owner, d, body.TtlDays, body.Transport)
	if err != nil {
		apiError(w, err)
		return
	}
	a.writeClaim(w, http.StatusOK, dev, u, token)
}

func (a *App) writeClaim(w http.ResponseWriter, code int, dev *DeviceRow, viewer *User, token string) {
	w.Header().Set("Cache-Control", "no-store")
	exp := time.Now().Add(a.cfg.DownloadTTL).Format(time.RFC3339)
	writeJSON(w, code, map[string]any{
		"device": a.deviceJSON(dev, viewer, a.st.Snapshot()),
		"claim": map[string]any{
			"url":        a.cfg.PublicURL + "/api/downloads/" + token,
			"token":      token,
			"expires_at": exp,
		},
	})
}

func (a *App) handleDeviceRevoke(w http.ResponseWriter, r *http.Request) {
	u, d, ok := a.requireDeviceOp(w, r)
	if !ok {
		return
	}
	var body struct{ Reason string }
	json.NewDecoder(io.LimitReader(r.Body, 1024)).Decode(&body)
	ownerDefault := "user-request"
	if d.UserID != u.ID {
		ownerDefault = "admin-request"
	}
	if err := a.RevokeDevice(r.Context(), u, d, orDefault(body.Reason, ownerDefault)); err != nil {
		apiError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) handleDeviceDelete(w http.ResponseWriter, r *http.Request) {
	u, d, ok := a.requireDeviceOp(w, r)
	if !ok {
		return
	}
	if err := a.DeleteDevice(r.Context(), u, d); err != nil {
		apiError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) handleDeviceRename(w http.ResponseWriter, r *http.Request) {
	u, d, ok := a.requireDeviceOp(w, r)
	if !ok {
		return
	}
	var body struct {
		Name  string  `json:"name"`
		Label *string `json:"label"`
		Note  *string `json:"note"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid", "Request body is not valid JSON")
		return
	}
	if err := a.RenameDevice(r.Context(), u, d, body.Name, body.Label, body.Note); err != nil {
		apiError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}


// ---------- 静态资源 ----------

func (a *App) staticHandler(staticFS fs.FS) http.Handler {
	if staticFS == nil {
		return http.NotFoundHandler()
	}
	base := http.StripPrefix("/", http.FileServer(http.FS(staticFS)))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// go:embed 无 modtime，FileServer 不发缓存验证头，浏览器会启发式缓存住旧入口页；
		// /assets/ 文件名含内容哈希可永久缓存，其余（尤其 index.html）每次回源比对
		if strings.HasPrefix(r.URL.Path, "/assets/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		base.ServeHTTP(w, r)
	})
}

// ---------- 小工具 ----------

func orDefault(v, def string) string {
	if strings.TrimSpace(v) == "" {
		return def
	}
	return v
}

// ovpnDisposition 生成 .ovpn 下载的 Content-Disposition。
// 首选设备名（RFC5987 filename*，支持中文；Windows 保存不再退化成 .txt 文件名），
// 兼容字段用 ASCII 的 label 兜底。设备名中的文件名非法字符替换为下划线。
func ovpnDisposition(deviceName, label string) string {
	base := strings.NewReplacer(`\`, `_`, `/`, `_`, ":", `_`, "*", `_`,
		"?", `_`, `"`, `_`, `<`, `_`, `>`, `_`, `|`, `_`, "\r", " ", "\n", " ", "\t", " ").
		Replace(strings.TrimSpace(deviceName))
	base = strings.Trim(strings.Trim(base, "."), " ")
	if len(base) > 96 {
		base = base[:96]
	}
	if base == "" {
		base = orDefault(label, "device")
	}
	ascii := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, label)
	ascii = strings.Trim(ascii, "-_")
	if ascii == "" {
		ascii = "device"
	}
	var esc strings.Builder
	for _, b := range []byte(base + ".ovpn") {
		if b >= 0x80 || !(b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' ||
			strings.IndexByte("!#$&+.^_`|~-()", b) >= 0) {
			fmt.Fprintf(&esc, "%%%02X", b)
			continue
		}
		esc.WriteByte(b)
	}
	return `attachment; filename="` + ascii + `.ovpn"; filename*=UTF-8''` + esc.String()
}

// handleDeviceRedownload 属主重新下载当前配置（含私钥）。
func (a *App) handleDeviceRedownload(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	u, d, ok := a.requireDeviceOp(w, r)
	if !ok {
		return
	}
	var config string
	err := a.store.Pool.QueryRow(r.Context(),
		`select d.config from devices d join users u on u.id=d.user_id
		where d.id=$1 and d.status='active' and d.cert_not_after > now() and not u.disabled`,
		d.ID).Scan(&config)
	if err != nil || config == "" {
		apiError(w, ErrNotFound)
		return
	}
	_ = a.store.Audit(r.Context(), nil, AuditEntry{ActorUserID: u.ID, ActorSub: u.Sub,
		Action: "device.download", TargetType: "device", TargetID: d.ID, TargetName: d.Label,
		Detail: map[string]any{"mode": "redownload"}, IP: clientIP(r)})
	w.Header().Set("Content-Type", "application/x-openvpn-profile")
	w.Header().Set("Content-Disposition", ovpnDisposition(d.Name, d.Label))
	io.WriteString(w, config)
}
