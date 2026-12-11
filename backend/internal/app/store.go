package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Store struct {
	Pool *pgxpool.Pool
}

func NewStore(ctx context.Context, url string) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, err
	}
	cfg.MaxConns = 8
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(ctx); err != nil {
		return nil, err
	}
	return &Store{Pool: pool}, nil
}

// Migrate 应用 migrations/*.sql，按文件名顺序，已应用的跳过。
func (s *Store) Migrate(ctx context.Context, fsys fs.FS) error {
	if _, err := s.Pool.Exec(ctx, `create table if not exists schema_migrations(
		version text primary key, applied_at timestamptz not null default now())`); err != nil {
		return err
	}
	entries, err := fs.Glob(fsys, "*.sql")
	if err != nil {
		return err
	}
	sort.Strings(entries)
	for _, name := range entries {
		var applied bool
		err := s.Pool.QueryRow(ctx,
			`select exists(select 1 from schema_migrations where version=$1)`, name).Scan(&applied)
		if err != nil {
			return err
		}
		if applied {
			continue
		}
		sqlBytes, err := fs.ReadFile(fsys, name)
		if err != nil {
			return err
		}
		err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, string(sqlBytes)); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
			_, err := tx.Exec(ctx,
				`insert into schema_migrations(version) values($1)`, name)
			return err
		})
		if err != nil {
			return err
		}
	}
	return nil
}

type User struct {
	ID        string     `json:"id"`
	Sub       string     `json:"sub"`
	Name      string     `json:"name"`
	Email     string     `json:"email"`
	Role      string     `json:"role"`
	Disabled  bool       `json:"disabled"`
	GroupID   string     `json:"group_id"`
	Shortname string     `json:"shortname"` // 设备域名命名空间段（迁移 0005）
	LastLogin *time.Time `json:"last_login_at"`
}

type Group struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Comment    string `json:"comment"`
	Quota      int    `json:"quota"`
	Visibility string `json:"visibility"`
}

const userCols = `id, sub, name, email, role, disabled, group_id, shortname, last_login_at`

func scanUser(row pgx.Row) (*User, error) {
	var u User
	var groupID *string
	var lastLogin *time.Time
	if err := row.Scan(&u.ID, &u.Sub, &u.Name, &u.Email, &u.Role,
		&u.Disabled, &groupID, &u.Shortname, &lastLogin); err != nil {
		return nil, err
	}
	if groupID != nil {
		u.GroupID = *groupID
	}
	u.LastLogin = lastLogin
	return &u, nil
}

func (s *Store) UserBySub(ctx context.Context, sub string) (*User, error) {
	return scanUser(s.Pool.QueryRow(ctx,
		`select `+userCols+` from users where sub=$1`, sub))
}

func (s *Store) UserByID(ctx context.Context, id string) (*User, error) {
	return scanUser(s.Pool.QueryRow(ctx,
		`select `+userCols+` from users where id=$1`, id))
}

// UpsertLogin 登录时同步身份：不存在则建（默认组），存在则刷新资料与登录时间；
// admin_subjects 命中则确保 role=admin（不会降级已有管理员）。写 user.login 审计。
func (s *Store) UpsertLogin(ctx context.Context, sub, name, email string, forceAdmin bool, defaultGroup, ip string) (*User, error) {
	var groupID string
	err := s.Pool.QueryRow(ctx,
		`select id from groups where name=$1`, defaultGroup).Scan(&groupID)
	if err != nil {
		return nil, fmt.Errorf("默认组 %q 不存在: %w", defaultGroup, err)
	}
	role := roleOf(forceAdmin)
	// shortname 由库内 gen_shortname 派生；并发同名首登有唯一索引兜底，重试一次即可
	var execErr error
	for attempt := 0; attempt < 2; attempt++ {
		_, execErr = s.Pool.Exec(ctx, `
			insert into users(sub, name, email, role, group_id, last_login_at, shortname)
			values($1,$2,$3,$4,$5,now(),gen_shortname($1,$2))
			on conflict(sub) do update set
				name=excluded.name, email=excluded.email, last_login_at=now(), updated_at=now(),
				role=case when $6 then 'admin' else users.role end`,
			sub, name, email, role, groupID, forceAdmin)
		if execErr == nil {
			break
		}
		var pe *pgconn.PgError
		if !errors.As(execErr, &pe) || pe.Code != "23505" {
			return nil, execErr
		}
	}
	if execErr != nil {
		return nil, execErr
	}
	user, err := s.UserBySub(ctx, sub)
	if err != nil {
		return nil, err
	}
	_ = s.Audit(ctx, nil, AuditEntry{ActorUserID: user.ID, ActorSub: sub,
		Action: "user.login", TargetType: "user", TargetID: user.ID, TargetName: name, IP: ip})
	return user, nil
}

func roleOf(admin bool) string {
	if admin {
		return "admin"
	}
	return "user"
}

// ---------- 本地口令账号 ----------

// PasswordHash 读取用户口令散列（无口令返回空串）。
func (s *Store) PasswordHash(ctx context.Context, userID string, out *string) error {
	return s.Pool.QueryRow(ctx,
		`select password_hash from users where id=$1`, userID).Scan(out)
}

func (s *Store) SetPassword(ctx context.Context, userID, hash string) error {
	_, err := s.Pool.Exec(ctx,
		`update users set password_hash=$2, updated_at=now() where id=$1`, userID, hash)
	return err
}

// TouchLogin 仅刷新登录时间（本地登录不走 UpsertLogin，避免覆盖显示资料）。
func (s *Store) TouchLogin(ctx context.Context, userID string) error {
	_, err := s.Pool.Exec(ctx,
		`update users set last_login_at=now(), updated_at=now() where id=$1`, userID)
	return err
}

// MatchedUserIDs 本地登录标识解析：sub 或显示名精确匹配（同名多人时由调用方拒绝）。
func (s *Store) MatchedUserIDs(ctx context.Context, username string) ([]string, error) {
	rows, err := s.Pool.Query(ctx,
		`select id::text from users where sub=$1 or name=$1 limit 3`, username)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// HasLocalUsers 是否存在设置了口令的账号（决定登录页是否出本地登录框）。
func (s *Store) HasLocalUsers(ctx context.Context) (bool, error) {
	var ok bool
	err := s.Pool.QueryRow(ctx,
		`select exists(select 1 from users where password_hash <> '')`).Scan(&ok)
	return ok, err
}

// CreateLocalUser 管理员建本地账号；sub 冲突返回 ConflictError。
func (s *Store) CreateLocalUser(ctx context.Context, sub, name, email, hash, groupID, role string) (*User, error) {
	_, err := s.Pool.Exec(ctx, `
		insert into users(sub, name, email, role, group_id, password_hash, shortname)
		values($1,$2,$3,$4,$5,$6,gen_shortname($1,$2))`, sub, name, email, role, groupID, hash)
	if err != nil {
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "23505" {
			return nil, &ConflictError{Code: "sub_taken", Msg: "Username already exists"}
		}
		return nil, err
	}
	return s.UserBySub(ctx, sub)
}

func (s *Store) Group(ctx context.Context, id string) (*Group, error) {
	var g Group
	err := s.Pool.QueryRow(ctx,
		`select id, name, comment, quota, visibility from groups where id=$1`, id).
		Scan(&g.ID, &g.Name, &g.Comment, &g.Quota, &g.Visibility)
	if err != nil {
		return nil, err
	}
	return &g, nil
}

// QuotaUsed 当前占用名额的有效设备数（active 且未过期）。
func (s *Store) QuotaUsed(ctx context.Context, userID string) (int, error) {
	var n int
	err := s.Pool.QueryRow(ctx, `
		select count(*) from devices
		where user_id=$1 and status='active' and cert_not_after > now()`, userID).Scan(&n)
	return n, err
}

func (s *Store) CountActiveByUserTx(ctx context.Context, tx pgx.Tx, userID string) (int, error) {
	var n int
	err := tx.QueryRow(ctx, `
		select count(*) from devices
		where user_id=$1 and status='active' and cert_not_after > now()`, userID).Scan(&n)
	return n, err
}

// AllocIP 在池内找未占用地址；在事务内调用（同事务锁用户行防同用户并发，
// 跨用户冲突由唯一约束+重试兜底）。
func (s *Store) AllocIP(ctx context.Context, tx pgx.Tx, start, end net.IP) (net.IP, error) {
	lo, hi := ipToU32(start), ipToU32(end)
	for v := lo; v <= hi; v++ {
		ip := u32ToIP(v)
		var taken bool
		if err := tx.QueryRow(ctx,
			`select exists(select 1 from devices where vpn_ip=$1)`, ip).Scan(&taken); err != nil {
			return nil, err
		}
		if !taken {
			return ip, nil
		}
	}
	return nil, fmt.Errorf("VPN 地址池已用尽")
}

type execer interface {
	Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error)
}

func (s *Store) Audit(ctx context.Context, tx execer, entry AuditEntry) error {
	if tx == nil {
		tx = s.Pool
	}
	dj, _ := json.Marshal(entry.Detail)
	if entry.Detail == nil {
		dj = []byte("{}")
	}
	_, err := tx.Exec(ctx, `
		insert into audit_logs(actor_user_id, actor_sub, action, target_type, target_id, target_name, detail, ip)
		values($1,$2,$3,$4,$5,$6,$7,$8)`,
		entry.ActorUserID, entry.ActorSub, entry.Action, entry.TargetType,
		entry.TargetID, entry.TargetName, dj, entry.IP)
	return err
}

type AuditEntry struct {
	ActorUserID any
	ActorSub    string
	Action      string
	TargetType  string
	TargetID    string
	TargetName  string
	Detail      map[string]any
	IP          string
}

// RevokedSerials 查询全部吊销/替换序列并交给签发器写 CRL 文件。
// 未到期判定：not_after 为空（导入且无到期信息）视为不过期，永久保留。
func (s *Store) RevokedSerials(ctx context.Context) ([]SerialRev, error) {
	rows, err := s.Pool.Query(ctx, `
		select serial, revoked_at, superseded_at, revoke_reason, source from cert_serials
		where (revoked_at is not null or superseded_at is not null)
		and (not_after is null or not_after > now())`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SerialRev
	for rows.Next() {
		var r SerialRev
		var revoked, superseded *time.Time
		var source string
		if err := rows.Scan(&r.Serial, &revoked, &superseded, &r.Reason, &source); err != nil {
			return nil, err
		}
		if source == "imported" {
			// 导入条目沿用原 reason 文本（imported:<code>），到期前不剔除
			if superseded != nil {
				r.At = *superseded
			} else {
				r.At = *revoked
			}
			out = append(out, r)
			continue
		}
		r.Reason = "revoke"
		if superseded != nil {
			r.Reason = "superseded"
			r.At = *superseded
		} else {
			r.At = *revoked
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// 停用用户的在用证书临时列入 CRL（暂停拨号）；重新启用后自动移出。
	// 时间取用户状态最后变更时刻，保证 CRL 集合指纹稳定、不触发无谓重写。
	srows, err := s.Pool.Query(ctx, `
		select cs.serial, u.updated_at
		from cert_serials cs
		join devices d on d.id = cs.device_id
		join users u on u.id = d.user_id
		where u.disabled and cs.source = 'portal'
		  and cs.revoked_at is null and cs.superseded_at is null
		  and (cs.not_after is null or cs.not_after > now())`)
	if err != nil {
		return nil, err
	}
	defer srows.Close()
	for srows.Next() {
		var r SerialRev
		if err := srows.Scan(&r.Serial, &r.At); err != nil {
			return nil, err
		}
		r.Reason = "owner-disabled"
		out = append(out, r)
	}
	return out, srows.Err()
}

type SerialRev struct {
	Serial string
	At     time.Time
	Reason string
}
