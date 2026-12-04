package app

// Auth 处理门户 OIDC 登录（授权码流）与登录落地。
// 参数来自可热更新的 Settings（B 段演进为 provider 注册表的一员）；
// discovery 只在保存设置/启动 seed 时发生，登录过程不做网络预检。
// 会话解析（Cookie→用户）不依赖 OIDC，拆到 sessions.go 供全部登录方式共用。

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

type oidcCore struct {
	oauth2   *oauth2.Config
	verifier *oidc.IDTokenVerifier
}

type Auth struct {
	cfg *Config
	mu  sync.Mutex
	oc  *oidcCore
}

func NewAuth(cfg *Config) *Auth { return &Auth{cfg: cfg} }

func oidcHTTPCtx(ctx context.Context) context.Context {
	return context.WithValue(ctx, oauth2.HTTPClient, &http.Client{Timeout: 8 * time.Second})
}

// Test 只做 provider discovery（+JWKS 可达由 NewProvider 覆盖），不改运行状态。
func (a *Auth) Test(ctx context.Context, s OIDCSettings) error {
	_, err := oidc.NewProvider(oidcHTTPCtx(ctx), s.Issuer)
	return err
}

// Apply 切换到给定 OIDC 配置；失败返回错误并保留旧配置。
func (a *Auth) Apply(ctx context.Context, s OIDCSettings) error {
	if !s.Enabled {
		a.ApplyDisable()
		return nil
	}
	provider, err := oidc.NewProvider(oidcHTTPCtx(ctx), s.Issuer)
	if err != nil {
		return err
	}
	scopes := s.Scopes
	if len(scopes) == 0 {
		scopes = []string{"openid", "profile", "email"}
	}
	oc := &oidcCore{oauth2: &oauth2.Config{
		ClientID:     s.ClientID,
		ClientSecret: s.ClientSecret,
		RedirectURL:  a.cfg.PublicURL + "/api/auth/callback",
		Scopes:       scopes,
		Endpoint:     provider.Endpoint(),
	}, verifier: provider.Verifier(&oidc.Config{ClientID: s.ClientID})}
	a.mu.Lock()
	a.oc = oc
	a.mu.Unlock()
	return nil
}

func (a *Auth) ApplyDisable() {
	a.mu.Lock()
	a.oc = nil
	a.mu.Unlock()
}

func (a *Auth) Enabled() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.oc != nil
}

func (a *Auth) Login(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	oc := a.oc
	a.mu.Unlock()
	if oc == nil {
		writeError(w, http.StatusServiceUnavailable, "oidc_disabled", "SSO login is not enabled")
		return
	}
	st := makeToken()
	http.SetCookie(w, &http.Cookie{
		Name: "ovpn_login_state", Value: st, Path: "/", HttpOnly: true,
		Secure: a.cfg.CookieSecure, SameSite: http.SameSiteLaxMode, MaxAge: 300,
	})
	http.Redirect(w, r, oc.oauth2.AuthCodeURL(st, oidc.Nonce(st)), http.StatusFound)
}

type idClaims struct {
	Sub               string `json:"sub"`
	Name              string `json:"name"`
	PreferredUsername string `json:"preferred_username"`
	Nickname          string `json:"nickname"`
	Email             string `json:"email"`
}

func (a *Auth) Callback(w http.ResponseWriter, r *http.Request, s *Store, settings *Settings) {
	a.mu.Lock()
	oc := a.oc
	a.mu.Unlock()
	if oc == nil {
		writeError(w, http.StatusServiceUnavailable, "oidc_disabled", "SSO login is not enabled")
		return
	}
	if e := r.URL.Query().Get("error"); e != "" {
		writeError(w, http.StatusBadGateway, "oidc_error", e+": "+r.URL.Query().Get("error_description"))
		return
	}
	stateCookie, err := r.Cookie("ovpn_login_state")
	if err != nil || !validToken(stateCookie.Value, r.URL.Query().Get("state")) {
		writeError(w, http.StatusBadRequest, "invalid_state", "Login state mismatch, try again")
		return
	}
	token, err := oc.oauth2.Exchange(r.Context(), r.URL.Query().Get("code"),
		oauth2.SetAuthURLParam("redirect_uri", oc.oauth2.RedirectURL))
	if err != nil {
		writeError(w, http.StatusBadGateway, "oidc_exchange", "Token exchange failed")
		return
	}
	rawID, ok := token.Extra("id_token").(string)
	if !ok {
		writeError(w, http.StatusBadGateway, "oidc_idtoken", "Missing id_token")
		return
	}
	idt, err := oc.verifier.Verify(r.Context(), rawID)
	if err != nil {
		writeError(w, http.StatusBadGateway, "oidc_verify", "id_token verification failed")
		return
	}
	if !validToken(stateCookie.Value, idt.Nonce) {
		writeError(w, http.StatusBadGateway, "oidc_nonce", "Nonce mismatch")
		return
	}
	var c idClaims
	if err := idt.Claims(&c); err != nil {
		writeError(w, http.StatusBadGateway, "oidc_claims", "Failed to read identity claims")
		return
	}
	if !validSub(c.Sub) {
		writeError(w, http.StatusForbidden, "bad_subject", "Subject format unsupported")
		return
	}
	name := firstNonEmptyStr(c.Name, c.Nickname, c.PreferredUsername, c.Sub)
	user, err := s.UpsertLogin(r.Context(), c.Sub, name, c.Email,
		settings.isAdminSub(c.Sub), a.cfg.DefaultGroup, clientIP(r))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "db", "Failed to store user")
		return
	}
	if user.Disabled {
		writeError(w, http.StatusForbidden, "disabled", "Account disabled, contact an admin")
		return
	}
	a.NewSession(w, r.Context(), s, user.ID)
	http.SetCookie(w, &http.Cookie{Name: "ovpn_login_state", Value: "", Path: "/", MaxAge: -1})
	http.Redirect(w, r, a.cfg.PublicURL+"/", http.StatusFound)
}

// NewSession 建立门户会话并下发 Cookie（所有登录方式共用）。
func (a *Auth) NewSession(w http.ResponseWriter, ctx context.Context, s *Store, userID string) {
	sess := makeToken()
	ttl := a.cfg.SessionTTL
	if ttl <= 0 {
		ttl = 72 * time.Hour
	}
	exp := time.Now().Add(ttl)
	if _, err := s.Pool.Exec(ctx,
		`insert into sessions(token_hash,user_id,expires_at) values($1,$2,$3)`,
		hashToken(sess), userID, exp); err != nil {
		writeError(w, http.StatusInternalServerError, "db", "创建会话失败")
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: "ovpn_sess", Value: sess, Path: "/", HttpOnly: true,
		Secure: a.cfg.CookieSecure, SameSite: http.SameSiteLaxMode, Expires: exp,
	})
}

func (a *Auth) Logout(s *Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if ck, err := r.Cookie("ovpn_sess"); err == nil {
			s.Pool.Exec(r.Context(), `delete from sessions where token_hash=$1`, hashToken(ck.Value))
		}
		http.SetCookie(w, &http.Cookie{Name: "ovpn_sess", Value: "", Path: "/", MaxAge: -1})
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}
}

func (a *Auth) RevokeSession(ctx context.Context, s *Store, userID string) {
	s.Pool.Exec(ctx, `delete from sessions where user_id=$1`, userID)
}

type ctxKey struct{}

type authed struct {
	user  *User
	group *Group
}

func ctxWithUser(ctx context.Context, u *User, g *Group) context.Context {
	return context.WithValue(ctx, ctxKey{}, &authed{user: u, group: g})
}

func userFrom(r *http.Request) (*User, *Group, bool) {
	v, ok := r.Context().Value(ctxKey{}).(*authed)
	if !ok {
		return nil, nil, false
	}
	return v.user, v.group, true
}

// requireCSRF 防跨站：所有写操作必须携带该头。
func requireCSRF(r *http.Request) bool {
	return r.Method == http.MethodGet || r.Method == http.MethodHead ||
		r.Header.Get("X-CSRF") == "1"
}

func makeToken() string {
	b := make([]byte, 32)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

var subRe = regexp.MustCompile(`^[A-Za-z0-9._-]{2,64}$`)

func validSub(s string) bool {
	return s != "" && subRe.MatchString(s) && !strings.Contains(s, "--")
}

func clientIP(r *http.Request) string {
	if fwd := r.Header.Get("X-Forwarded-For"); fwd != "" {
		return strings.TrimSpace(strings.Split(fwd, ",")[0])
	}
	i := strings.LastIndex(r.RemoteAddr, ":")
	if i > 0 {
		return r.RemoteAddr[:i]
	}
	return r.RemoteAddr
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
