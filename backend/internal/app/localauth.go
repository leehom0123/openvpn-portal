package app

// 本地口令认证（B 段多登录方式的第一位非 OIDC 成员）。
// 架构约定：登录方式在 Auth（oidc）与本文件（local）各自挂 handler，
// 会话统一走 Auth.NewSession + sessions.go 中间件；以后接 LDAP 等再补一个 handler
// 并把 loginMethods()/路由表扩一项即可，会话与权限层零改动。

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"golang.org/x/crypto/argon2"
)

// argon2id 参数：低频登录场景按 OWASP 推荐档位（64MiB / t=3 / p=1）。
const (
	argonMemory   uint32 = 64 * 1024
	argonIters    uint32 = 3
	argonParallel uint8  = 1
	argonKeyLen   uint32 = 32
	argonSaltLen         = 16
)

func hashPassword(password string) (string, error) {
	salt := make([]byte, argonSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key := argon2.IDKey([]byte(password), salt, argonIters, argonMemory, argonParallel, argonKeyLen)
	return fmt.Sprintf("$argon2id$v=19$m=%d,t=%d,p=%d$%s$%s",
		argonMemory, argonIters, argonParallel,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(key)), nil
}

// verifyPassword 解析 PHC 串并校验；只接受与 hashPassword 同族的参数格式，
// 参数不同的历史串直接判失败（不透明升级：重设口令即换新参数）。
func verifyPassword(password, phc string) bool {
	parts := strings.Split(phc, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" || parts[2] != "v=19" {
		return false
	}
	var m, t, p uint32
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &m, &t, &p); err != nil || p == 0 || p > 64 {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil {
		return false
	}
	want, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil {
		return false
	}
	if uint32(len(want)) != argonKeyLen {
		return false
	}
	got := argon2.IDKey([]byte(password), salt, t, m, uint8(p), uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1
}

func passwordLooksWeak(pw string) string {
	switch {
	case len(pw) < 8:
		return "Password must be at least 8 characters"
	case len(pw) > 72:
		return "Password too long"
	}
	return ""
}

// handleLocalLogin POST /api/auth/login-local：用户名（sub）+ 口令。
// 用户不存在与口令错统一 401 invalid_credentials，不泄漏账号存在性。
func (a *App) handleLocalLogin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid", "Request body is not valid JSON")
		return
	}
	bad := func() { writeError(w, http.StatusUnauthorized, "invalid_credentials", "Invalid username or password") }
	// 支持 sub 或（唯一的）显示名登录——SSO 账号的 sub 是 uuid，本地直觉用名字
	username := strings.TrimSpace(body.Username)
	ids, err := a.store.MatchedUserIDs(r.Context(), username)
	if err != nil {
		apiError(w, err)
		return
	}
	if len(ids) != 1 {
		bad() // 0 个（防枚举）或多个同名都拒绝
		return
	}
	user, err := a.store.UserByID(r.Context(), ids[0])
	if err != nil {
		bad()
		return
	}
	if user.Disabled {
		writeError(w, http.StatusForbidden, "disabled", "Account disabled, contact an admin")
		return
	}
	var phc string
	if err := a.store.PasswordHash(r.Context(), user.ID, &phc); err != nil {
		bad()
		return
	}
	if phc == "" || !verifyPassword(body.Password, phc) {
		bad()
		return
	}
	if err := a.store.TouchLogin(r.Context(), user.ID); err != nil {
		apiError(w, err)
		return
	}
	_ = a.store.Audit(r.Context(), nil, AuditEntry{ActorUserID: user.ID, ActorSub: user.Sub,
		Action: "user.login", TargetType: "user", TargetID: user.ID, TargetName: user.Name,
		Detail: map[string]any{"method": "local"}, IP: clientIP(r)})
	a.auth.NewSession(w, r.Context(), a.store, user.ID)
	// 本地登录成功也回跳首页；前端 fetch 后自行 location 刷新
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleChangePassword POST /api/account/password：登录用户自助改口令（仅本地账号）。
func (a *App) handleChangePassword(w http.ResponseWriter, r *http.Request) {
	me, _, _ := userFrom(r)
	var body struct {
		OldPassword string `json:"old_password"`
		NewPassword string `json:"new_password"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid", "Request body is not valid JSON")
		return
	}
	var phc string
	if err := a.store.PasswordHash(r.Context(), me.ID, &phc); err != nil || phc == "" {
		writeError(w, http.StatusBadRequest, "no_local_password", "This account has no local password")
		return
	}
	if !verifyPassword(body.OldPassword, phc) {
		writeError(w, http.StatusUnauthorized, "invalid_credentials", "Incorrect current password")
		return
	}
	if msg := passwordLooksWeak(body.NewPassword); msg != "" {
		writeError(w, http.StatusUnprocessableEntity, "invalid", msg)
		return
	}
	hash, err := hashPassword(body.NewPassword)
	if err != nil {
		apiError(w, err)
		return
	}
	if err := a.store.SetPassword(r.Context(), me.ID, hash); err != nil {
		apiError(w, err)
		return
	}
	_ = a.store.Audit(r.Context(), nil, AuditEntry{ActorUserID: me.ID, ActorSub: me.Sub,
		Action: "user.password", TargetType: "user", TargetID: me.ID, TargetName: me.Name,
		Detail: map[string]any{"self": true}, IP: clientIP(r)})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
