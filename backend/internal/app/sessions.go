package app

// 会话解析中间件：Cookie(ovpn_sess) → (User,Group) 注入 context。
// 与具体登录方式（OIDC/本地/LDAP）无关，任何方式签发的会话都走这里。

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
)

func (a *App) sessions(s *Store) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ck, err := r.Cookie("ovpn_sess")
			if err != nil || ck.Value == "" {
				next.ServeHTTP(w, r)
				return
			}
			var u *User
			var g *Group
			var userID string
			err = s.Pool.QueryRow(r.Context(), `
				select user_id from sessions
				where token_hash=$1 and expires_at > now()`, hashToken(ck.Value)).Scan(&userID)
			if err == nil {
				u, err = s.UserByID(r.Context(), userID)
			}
			if err == nil {
				g, err = s.Group(r.Context(), u.GroupID)
			}
			if err != nil {
				http.SetCookie(w, &http.Cookie{Name: "ovpn_sess", Value: "", Path: "/", MaxAge: -1})
				s.Pool.Exec(context.Background(), `delete from sessions where token_hash=$1`, hashToken(ck.Value))
				next.ServeHTTP(w, r)
				return
			}
			if !u.Disabled {
				s.Pool.Exec(r.Context(), `update sessions set last_seen_at=now() where token_hash=$1`, hashToken(ck.Value))
			}
			next.ServeHTTP(w, r.WithContext(ctxWithUser(r.Context(), u, g)))
		})
	}
}

func hashToken(t string) string {
	h := sha256.Sum256([]byte(t))
	return hex.EncodeToString(h[:])
}

func validToken(want, got string) bool {
	return want != "" && got != "" && subtleEqual(want, got)
}

func subtleEqual(x, y string) bool {
	if len(x) != len(y) {
		return false
	}
	var v byte
	for i := range len(x) {
		v |= x[i] ^ y[i]
	}
	return v == 0
}
