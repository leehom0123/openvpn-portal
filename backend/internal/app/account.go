package app

// 用户自助短域名（users.shortname，设备域名命名空间段）。

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// validShortname 与 users.shortname 的库端 check 同规则：label 形态且不含 "--"。
func validShortname(s string) bool {
	return labelRe.MatchString(s) && !strings.Contains(s, "--")
}

// SetShortname 修改用户短域名。事务内锁用户行改列，并为该用户在用设备成对
// 入队 DNS remove（旧域名）/add（新域名）——证书 CN 与 CCD 文件名不含域名段，
// 均不受影响。无在用设备时只改列。提交后立即跑一轮同步，失败留在任务表重试。
func (a *App) SetShortname(ctx context.Context, actor *User, targetID, shortname string) error {
	shortname = strings.ToLower(strings.TrimSpace(shortname))
	if !validShortname(shortname) {
		return &InvalidError{Code: "shortname_invalid",
			Msg: "Short domain: 1-26 chars, lowercase letters/digits/single hyphens, no leading/trailing hyphen, no --"}
	}
	suffix := a.settingsCopy().DomainSuffix
	var changed bool
	err := pgx.BeginFunc(ctx, a.store.Pool, func(tx pgx.Tx) error {
		var old, targetName string
		if err := tx.QueryRow(ctx,
			`select shortname, name from users where id=$1 for update`, targetID).Scan(&old, &targetName); err != nil {
			return err
		}
		changed = old != shortname
		if !changed {
			return nil
		}
		if _, err := tx.Exec(ctx,
			`update users set shortname=$2, updated_at=now() where id=$1`, targetID, shortname); err != nil {
			var pe *pgconn.PgError
			if errors.As(err, &pe) && pe.Code == "23505" {
				return &ConflictError{Code: "shortname_taken", Msg: "Short domain already taken"}
			}
			return err
		}
		if a.cfg.DNSHookCmd != "" {
			rows, err := tx.Query(ctx, `
				select id::text, cn, label, host(vpn_ip) from devices
				where user_id=$1 and status='active' and cert_not_after > now()`, targetID)
			if err != nil {
				return err
			}
			type ent struct{ id, cn, label, ip string }
			var devs []ent
			for rows.Next() {
				var e ent
				if err := rows.Scan(&e.id, &e.cn, &e.label, &e.ip); err != nil {
					rows.Close()
					return err
				}
				devs = append(devs, e)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
			for _, d := range devs {
				id := d.id
				if err := a.store.EnqueueSync(ctx, tx, "dns", "remove",
					d.cn, d.label+"."+old+"."+suffix, d.ip, &id); err != nil {
					return err
				}
				if err := a.store.EnqueueSync(ctx, tx, "dns", "add",
					d.cn, d.label+"."+shortname+"."+suffix, d.ip, &id); err != nil {
					return err
				}
			}
		}
		return a.store.Audit(ctx, tx, AuditEntry{ActorUserID: actor.ID, ActorSub: actor.Sub,
			Action: "user.shortname", TargetType: "user", TargetID: targetID, TargetName: targetName,
			Detail: map[string]any{"from": old, "to": shortname}})
	})
	if err != nil {
		return err
	}
	if changed {
		a.RunSyncOnce(ctx)
	}
	return nil
}

// handleAccountShortname POST /api/account/shortname：登录用户自助改短域名。
func (a *App) handleAccountShortname(w http.ResponseWriter, r *http.Request) {
	me, _, _ := userFrom(r)
	var body struct {
		Shortname string `json:"shortname"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1024)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid", "Request body is not valid JSON")
		return
	}
	if err := a.SetShortname(r.Context(), me, me.ID, body.Shortname); err != nil {
		apiError(w, err)
		return
	}
	fresh, err := a.store.UserByID(r.Context(), me.ID)
	if err != nil {
		apiError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "shortname": fresh.Shortname})
}
