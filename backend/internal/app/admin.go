package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ---------- 管理员：用户 ----------

func (a *App) handleAdminUsers(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	groupID := r.URL.Query().Get("group_id")
	args := []any{}
	where := "where true"
	if q != "" {
		args = append(args, "%"+q+"%")
		where += ` and (u.name ilike $1 or u.sub ilike $1 or u.email ilike $1)`
	}
	if groupID != "" {
		args = append(args, groupID)
		where += ` and u.group_id = $` + strconv.Itoa(len(args))
	}
	rows, err := a.store.Pool.Query(r.Context(), `
		select u.id, u.sub, u.name, u.email, u.role, u.disabled, u.group_id, u.shortname, u.last_login_at,
		(u.password_hash <> ''),
		(select count(*) from devices d where d.user_id=u.id and d.status='active' and d.cert_not_after>now()),
		(select count(*) from devices d where d.user_id=u.id and d.status<>'revoked' and d.cert_not_after<=now()),
		(select count(*) from devices d where d.user_id=u.id and d.status='revoked')
		from users u `+where+` order by u.name`, args...)
	if err != nil {
		apiError(w, err)
		return
	}
	defer rows.Close()
	items := make([]map[string]any, 0)
	for rows.Next() {
		var id, sub, name, email, role, gid, shortname string
		var disabled, hasPassword bool
		var lastLogin *time.Time
		var active, expired, revoked int
		if err := rows.Scan(&id, &sub, &name, &email, &role, &disabled, &gid, &shortname, &lastLogin,
			&hasPassword, &active, &expired, &revoked); err != nil {
			apiError(w, err)
			return
		}
		items = append(items, map[string]any{
			"id": id, "sub": sub, "name": name, "email": email, "role": role,
			"disabled": disabled, "group_id": gid, "shortname": shortname, "last_login_at": lastLogin,
			"has_password": hasPassword,
			"devices":      map[string]any{"active": active, "expired": expired, "revoked": revoked},
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// handleAdminUserCreate POST /api/admin/users：管理员直建本地口令账号（不依赖 OIDC）。
func (a *App) handleAdminUserCreate(w http.ResponseWriter, r *http.Request) {
	admin, _, _ := userFrom(r)
	var body struct {
		Sub      string `json:"sub"`
		Name     string `json:"name"`
		Email    string `json:"email"`
		Password string `json:"password"`
		GroupID  string `json:"group_id"`
		Role     string `json:"role"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 8192)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid", "Request body is not valid JSON")
		return
	}
	body.Sub = strings.TrimSpace(body.Sub)
	body.Name = strings.TrimSpace(body.Name)
	if !validSub(body.Sub) {
		writeError(w, http.StatusUnprocessableEntity, "invalid", "用户名需为 2-64 位字母数字及 . _ -（不含 --）")
		return
	}
	if body.Name == "" {
		writeError(w, http.StatusUnprocessableEntity, "invalid", "显示名不能为空")
		return
	}
	if msg := passwordLooksWeak(body.Password); msg != "" {
		writeError(w, http.StatusUnprocessableEntity, "invalid", msg)
		return
	}
	if body.Role == "" {
		body.Role = "user"
	}
	if body.Role != "user" && body.Role != "admin" {
		writeError(w, http.StatusUnprocessableEntity, "invalid", "角色取值非法")
		return
	}
	groupID := body.GroupID
	if groupID == "" {
		groupID = a.cfg.DefaultGroup
	}
	var gid string
	// 组可按名称（默认组）或 uuid 指定；id 是 uuid，不能用字符串直接比较
	if err := a.store.Pool.QueryRow(r.Context(),
		`select id from groups where name=$1`, groupID).Scan(&gid); err != nil {
		if err2 := a.store.Pool.QueryRow(r.Context(),
			`select id from groups where id::text=$1`, groupID).Scan(&gid); err2 != nil {
			writeError(w, http.StatusUnprocessableEntity, "invalid", "目标组不存在")
			return
		}
	}
	hash, err := hashPassword(body.Password)
	if err != nil {
		apiError(w, err)
		return
	}
	user, err := a.store.CreateLocalUser(r.Context(), body.Sub, body.Name, strings.TrimSpace(body.Email), hash, gid, body.Role)
	if err != nil {
		apiError(w, err)
		return
	}
	_ = a.store.Audit(r.Context(), nil, AuditEntry{ActorUserID: admin.ID, ActorSub: admin.Sub,
		Action: "user.create", TargetType: "user", TargetID: user.ID, TargetName: user.Name,
		Detail: map[string]any{"role": body.Role, "method": "local"}})
	writeJSON(w, http.StatusCreated, map[string]any{
		"id": user.ID, "sub": user.Sub, "name": user.Name, "email": user.Email,
		"role": user.Role, "disabled": user.Disabled, "group_id": user.GroupID,
		"last_login_at": user.LastLogin, "has_password": true,
		"devices": map[string]any{"active": 0, "expired": 0, "revoked": 0},
	})
}

func (a *App) handleAdminUserPatch(w http.ResponseWriter, r *http.Request) {
	admin, _, _ := userFrom(r)
	target, err := a.store.UserByID(r.Context(), r.PathValue("id"))
	if err != nil {
		apiError(w, ErrNotFound)
		return
	}
	var body struct {
		Role            *string `json:"role"`
		GroupID         *string `json:"group_id"`
		Disabled        *bool   `json:"disabled"`
		RevokeOnDisable bool    `json:"revoke_certificates_on_disable"`
		Password        *string `json:"password"`
		Shortname       *string `json:"shortname"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid", "Request body is not valid JSON")
		return
	}
	var pwHash string
	if body.Password != nil {
		if msg := passwordLooksWeak(*body.Password); msg != "" {
			writeError(w, http.StatusUnprocessableEntity, "invalid", msg)
			return
		}
		var hErr error
		pwHash, hErr = hashPassword(*body.Password)
		if hErr != nil {
			apiError(w, hErr)
			return
		}
	}
	err = pgx.BeginFunc(r.Context(), a.store.Pool, func(tx pgx.Tx) error {
		// 防止把系统锁在门外：最后一名“启用中的管理员”不能被降级或停用
		losingAdmin := target.Role == "admin" && !target.Disabled &&
			((body.Role != nil && *body.Role == "user") || (body.Disabled != nil && *body.Disabled))
		if losingAdmin {
			var n int
			if err := tx.QueryRow(r.Context(),
				`select count(*) from (select 1 from users where role='admin' and not disabled for update) t`).Scan(&n); err != nil {
				return err
			}
			if n <= 1 {
				return &ConflictError{Code: "last_admin", Msg: "At least one active admin must remain"}
			}
		}
		if body.Role != nil && *body.Role != target.Role {
			if *body.Role != "user" && *body.Role != "admin" {
				return &InvalidError{Code: "role_invalid", Msg: "Invalid role"}
			}
			if _, err := tx.Exec(r.Context(),
				`update users set role=$2, updated_at=now() where id=$1`, target.ID, *body.Role); err != nil {
				return err
			}
			_ = a.store.Audit(r.Context(), tx, AuditEntry{ActorUserID: admin.ID, ActorSub: admin.Sub,
				Action: "user.role", TargetType: "user", TargetID: target.ID, TargetName: target.Name,
				Detail: map[string]any{"from": target.Role, "to": *body.Role}})
		}
		if body.GroupID != nil && *body.GroupID != target.GroupID {
			var name string
			if err := tx.QueryRow(r.Context(),
				`select name from groups where id=$1`, *body.GroupID).Scan(&name); err != nil {
				return &InvalidError{Code: "group_missing", Msg: "Target group not found"}
			}
			if _, err := tx.Exec(r.Context(),
				`update users set group_id=$2, updated_at=now() where id=$1`, target.ID, *body.GroupID); err != nil {
				return err
			}
			_ = a.store.Audit(r.Context(), tx, AuditEntry{ActorUserID: admin.ID, ActorSub: admin.Sub,
				Action: "user.group", TargetType: "user", TargetID: target.ID, TargetName: target.Name,
				Detail: map[string]any{"from": target.GroupID, "to": *body.GroupID, "to_name": name}})
		}
		if body.Disabled != nil && *body.Disabled != target.Disabled {
			action := "user.enable"
			if *body.Disabled {
				action = "user.disable"
			}
			if _, err := tx.Exec(r.Context(),
				`update users set disabled=$2, updated_at=now() where id=$1`, target.ID, *body.Disabled); err != nil {
				return err
			}
			if _, err := tx.Exec(r.Context(),
				`delete from sessions where user_id=$1`, target.ID); err != nil {
				return err
			}
			if err := a.store.Audit(r.Context(), tx, AuditEntry{ActorUserID: admin.ID, ActorSub: admin.Sub,
				Action: action, TargetType: "user", TargetID: target.ID, TargetName: target.Name}); err != nil {
				return err
			}
		}
		if body.Password != nil {
			if _, err := tx.Exec(r.Context(),
				`update users set password_hash=$2, updated_at=now() where id=$1`, target.ID, pwHash); err != nil {
				return err
			}
			// 重置口令后踢掉该用户全部会话，旧凭据不再可用
			if _, err := tx.Exec(r.Context(),
				`delete from sessions where user_id=$1`, target.ID); err != nil {
				return err
			}
			_ = a.store.Audit(r.Context(), tx, AuditEntry{ActorUserID: admin.ID, ActorSub: admin.Sub,
				Action: "user.password", TargetType: "user", TargetID: target.ID, TargetName: target.Name,
				Detail: map[string]any{"by": "admin"}})
		}
		return nil
	})
	if err != nil {
		apiError(w, err)
		return
	}
	if body.Shortname != nil && *body.Shortname != target.Shortname {
		if err := a.SetShortname(r.Context(), admin, target.ID, *body.Shortname); err != nil {
			apiError(w, err)
			return
		}
	}
	// 停用/启用改变“停用用户证书在 CRL 中”的集合，立即重建（文件内容变化时
	// PathModified 才触发 reload，集合未变不重写、不打扰在线会话）
	if body.Disabled != nil && *body.Disabled != target.Disabled {
		if err := a.RebuildCRL(r.Context()); err != nil {
			a.logf("用户停用状态变更后重建 CRL 失败: %v", err)
		}
	}
	if body.Disabled != nil && *body.Disabled && body.RevokeOnDisable {
		n, err := a.RevokeAllForUser(r.Context(), admin, target.ID, "admin-disable")
		if err != nil {
			apiError(w, err)
			return
		}
		_ = a.store.Audit(r.Context(), nil, AuditEntry{ActorUserID: admin.ID, ActorSub: admin.Sub,
			Action: "user.revoke_all", TargetType: "user", TargetID: target.ID, TargetName: target.Name,
			Detail: map[string]any{"count": n}})
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ---------- 管理员：组 ----------

type groupRow struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Comment     string    `json:"comment"`
	Quota       int       `json:"quota"`
	Visibility  string    `json:"visibility"`
	MemberCount int       `json:"member_count"`
	ActiveDevs  int       `json:"active_devices"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

func (a *App) handleAdminGroups(w http.ResponseWriter, r *http.Request) {
	rows, err := a.store.Pool.Query(r.Context(), `
		select g.id, g.name, g.comment, g.quota, g.visibility,
		(select count(*) from users u where u.group_id=g.id),
		(select count(*) from devices d join users u on u.id=d.user_id
			where u.group_id=g.id and d.status='active' and d.cert_not_after>now()),
		g.created_at, g.updated_at
		from groups g order by g.name`)
	if err != nil {
		apiError(w, err)
		return
	}
	defer rows.Close()
	items := []groupRow{}
	for rows.Next() {
		var g groupRow
		if err := rows.Scan(&g.ID, &g.Name, &g.Comment, &g.Quota, &g.Visibility,
			&g.MemberCount, &g.ActiveDevs, &g.CreatedAt, &g.UpdatedAt); err != nil {
			apiError(w, err)
			return
		}
		items = append(items, g)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

type groupPatch struct {
	Name       *string `json:"name"`
	Comment    *string `json:"comment"`
	Quota      *int    `json:"quota"`
	Visibility *string `json:"visibility"`
}

func validGroupPatch(p *groupPatch) error {
	if p.Name != nil && !groupNameRe.MatchString(*p.Name) {
		return &InvalidError{Code: "group_name_invalid", Msg: "Group name: lowercase letters, digits, _ and - (2-41 chars)"}
	}
	if p.Quota != nil && (*p.Quota < 1 || *p.Quota > 100) {
		return &InvalidError{Code: "quota_range", Msg: "Quota must be between 1 and 100"}
	}
	if p.Visibility != nil {
		switch *p.Visibility {
		case "user", "group", "everyone":
		default:
			return &InvalidError{Code: "visibility_invalid", Msg: "Invalid visibility"}
		}
	}
	return nil
}

var groupNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{1,40}$`)

func (a *App) handleAdminGroupCreate(w http.ResponseWriter, r *http.Request) {
	admin, _, _ := userFrom(r)
	var p groupPatch
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&p); err != nil || p.Name == nil {
		writeError(w, http.StatusBadRequest, "invalid", "需要 JSON 且包含 name")
		return
	}
	quota, vis, comment := 3, "user", ""
	if p.Quota != nil {
		quota = *p.Quota
	}
	if p.Visibility != nil {
		vis = *p.Visibility
	}
	if p.Comment != nil {
		comment = *p.Comment
	}
	if err := validGroupPatch(&p); err != nil {
		apiError(w, err)
		return
	}
	var id string
	_, err := a.store.Pool.Exec(r.Context(), `
		insert into groups(name, comment, quota, visibility) values($1,$2,$3,$4)`,
		*p.Name, comment, quota, vis)
	if err != nil {
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "23505" {
			apiError(w, &ConflictError{Code: "group_exists", Msg: "Group name already exists"})
			return
		}
		apiError(w, err)
		return
	}
	if err := a.store.Pool.QueryRow(r.Context(),
		`select id from groups where name=$1`, *p.Name).Scan(&id); err != nil {
		apiError(w, err)
		return
	}
	_ = a.store.Audit(r.Context(), nil, AuditEntry{ActorUserID: admin.ID, ActorSub: admin.Sub,
		Action: "group.create", TargetType: "group", TargetID: id, TargetName: *p.Name})
	writeJSON(w, http.StatusCreated, map[string]any{"id": id})
}

func (a *App) handleAdminGroupPatch(w http.ResponseWriter, r *http.Request) {
	admin, _, _ := userFrom(r)
	var p groupPatch
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&p); err != nil {
		writeError(w, http.StatusBadRequest, "invalid", "Request body is not valid JSON")
		return
	}
	if err := validGroupPatch(&p); err != nil {
		apiError(w, err)
		return
	}
	sets := []string{}
	args := []any{r.PathValue("id")}
	add := func(col string, v any) {
		args = append(args, v)
		sets = append(sets, col+"=$"+strconv.Itoa(len(args)))
	}
	if p.Name != nil {
		var cur string
		if err := a.store.Pool.QueryRow(r.Context(),
			`select name from groups where id=$1`, r.PathValue("id")).Scan(&cur); err != nil {
			apiError(w, ErrNotFound)
			return
		}
		if cur == a.cfg.DefaultGroup && *p.Name != cur {
			apiError(w, &ConflictError{Code: "default_group_rename", Msg: "The default group cannot be renamed (login joins by name)"})
			return
		}
		add("name", *p.Name)
	}
	if p.Comment != nil {
		add("comment", *p.Comment)
	}
	if p.Quota != nil {
		add("quota", *p.Quota)
	}
	if p.Visibility != nil {
		add("visibility", *p.Visibility)
	}
	if len(sets) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}
	sets = append(sets, "updated_at=now()")
	q := `update groups set ` + strings.Join(sets, ", ") + ` where id=$1`
	tag, err := a.store.Pool.Exec(r.Context(), q, args...)
	if err != nil {
		apiError(w, &ConflictError{Code: "group_update_conflict", Msg: "Update failed: group name may already exist"})
		return
	}
	if tag.RowsAffected() == 0 {
		apiError(w, ErrNotFound)
		return
	}
	_ = a.store.Audit(r.Context(), nil, AuditEntry{ActorUserID: admin.ID, ActorSub: admin.Sub,
		Action: "group.update", TargetType: "group", TargetID: r.PathValue("id"),
		Detail: map[string]any{"patch": p}})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) handleAdminGroupDelete(w http.ResponseWriter, r *http.Request) {
	admin, _, _ := userFrom(r)
	id := r.PathValue("id")
	var members int
	var name string
	err := a.store.Pool.QueryRow(r.Context(), `
		select (select count(*) from users where group_id=g.id), g.name
		from groups g where g.id=$1`, id).Scan(&members, &name)
	if err != nil {
		apiError(w, ErrNotFound)
		return
	}
	if members > 0 {
		apiError(w, &ConflictError{Code: "group_has_members", Msg: "Group still has members"})
		return
	}
	if name == a.cfg.DefaultGroup {
		apiError(w, &ConflictError{Code: "default_group_delete", Msg: "The default group cannot be deleted"})
		return
	}
	if _, err := a.store.Pool.Exec(r.Context(), `delete from groups where id=$1`, id); err != nil {
		apiError(w, err)
		return
	}
	_ = a.store.Audit(r.Context(), nil, AuditEntry{ActorUserID: admin.ID, ActorSub: admin.Sub,
		Action: "group.delete", TargetType: "group", TargetID: id, TargetName: name})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ---------- 管理员：审计 ----------

func (a *App) handleAdminAudit(w http.ResponseWriter, r *http.Request) {
	qs := r.URL.Query()
	args := []any{}
	where := []string{"true"}
	addCond := func(cond string, v any) {
		args = append(args, v)
		where = append(where, strings.ReplaceAll(cond, "?", "$"+strconv.Itoa(len(args))))
	}
	if v := qs.Get("action"); v != "" {
		addCond("al.action = ?", v)
	}
	if v := qs.Get("actor"); v != "" {
		args = append(args, "%"+v+"%")
		i := "$" + strconv.Itoa(len(args))
		where = append(where, `(coalesce(u.name,'') ilike `+i+` or al.actor_sub ilike `+i+`)`)
	}
	if v := qs.Get("from"); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid", "from 需要 RFC3339 时间")
			return
		}
		addCond("al.ts >= ?", t)
	}
	if v := qs.Get("to"); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid", "to 需要 RFC3339 时间")
			return
		}
		addCond("al.ts <= ?", t)
	}
	limit, _ := strconv.Atoi(qs.Get("limit"))
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	offset, _ := strconv.Atoi(qs.Get("offset"))
	if offset < 0 {
		offset = 0
	}
	rows, err := a.store.Pool.Query(r.Context(), `
		select al.id, al.ts, al.actor_sub, coalesce(u.name, ''), al.action, al.target_type,
		al.target_id, al.target_name, al.detail, al.ip
		from audit_logs al left join users u on u.id = al.actor_user_id
		where `+strings.Join(where, " and ")+`
		order by al.id desc limit $`+strconv.Itoa(len(args)+1)+` offset $`+strconv.Itoa(len(args)+2),
		append(args, limit, offset)...)
	if err != nil {
		apiError(w, err)
		return
	}
	defer rows.Close()
	items := []map[string]any{}
	for rows.Next() {
		var id int64
		var ts time.Time
		var actorSub, actorName, action, targetType, targetID, targetName, ip string
		var detail []byte
		if err := rows.Scan(&id, &ts, &actorSub, &actorName, &action, &targetType,
			&targetID, &targetName, &detail, &ip); err != nil {
			apiError(w, err)
			return
		}
		items = append(items, map[string]any{
			"id": id, "ts": ts, "actor_sub": actorSub, "actor_name": actorName,
			"action": action, "target_type": targetType, "target_id": targetID,
			"target_name": targetName, "detail": json.RawMessage(detail), "ip": ip,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "limit": limit, "offset": offset})
}

// ---------- 管理员：CCD/DNS 同步任务 ----------

func (a *App) handleAdminSyncJobs(w http.ResponseWriter, r *http.Request) {
	jobs, err := a.store.OpenSyncJobs(r.Context())
	if err != nil {
		apiError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": jobs})
}

func (a *App) handleAdminSyncRetry(w http.ResponseWriter, r *http.Request) {
	var id int64
	if _, err := fmt.Sscanf(r.PathValue("id"), "%d", &id); err != nil {
		writeError(w, http.StatusBadRequest, "invalid", "任务 ID 非法")
		return
	}
	if err := a.store.RetrySyncJob(r.Context(), id); err != nil {
		apiError(w, err)
		return
	}
	a.RunSyncOnce(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
