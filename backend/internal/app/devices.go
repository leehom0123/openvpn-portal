package app

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/leehom0123/openvpn-portal/backend/internal/pki"
)

// 业务错误（api.go 映射为 HTTP code）
var (
	ErrQuota     = errors.New("quota_exceeded")
	ErrDisabled  = errors.New("disabled")
	ErrNotFound  = errors.New("not_found")
	ErrForbidden = errors.New("forbidden")
)

// ConflictError/InvalidError 可选 Code：本地化键（前端 errors.<code>），Msg 为英文回退。
type ConflictError struct {
	Code string
	Msg  string
}

func (e *ConflictError) Error() string { return e.Msg }
func (e *ConflictError) code() string {
	if e.Code != "" {
		return e.Code
	}
	return "conflict"
}

type InvalidError struct {
	Code string
	Msg  string
}

func (e *InvalidError) Error() string { return e.Msg }
func (e *InvalidError) code() string {
	if e.Code != "" {
		return e.Code
	}
	return "invalid"
}

type DeviceRow struct {
	ID           string
	UserID       string
	OwnerName    string
	OwnerGroupID string
	Shortname    string // 属主命名空间段（域名中间段）
	Name         string
	Label        string
	CN           string
	VPNIP        string
	CertSerial   string
	Fingerprint  string
	NotBefore    time.Time
	NotAfter     time.Time
	Status       string // 计算后（过期落为 expired）
	RevokeReason string
	Note         string
	Transport    string // 发证时选的传输协议：auto / tcp（渲染进 .ovpn，换证沿用）
	IssuedAt     time.Time
	RenewedAt    *time.Time
	RevokedAt    *time.Time
}

const deviceCols = `d.id, d.user_id, u.name, u.group_id, u.shortname, d.name, d.label, d.cn, host(d.vpn_ip), d.cert_serial,
	d.cert_fingerprint, d.cert_not_before, d.cert_not_after,
	case when d.status='active' and d.cert_not_after < now() then 'expired' else d.status end,
	d.revoke_reason, d.note, d.transport, d.issued_at, d.renewed_at, d.revoked_at`

const deviceFrom = ` from devices d join users u on u.id = d.user_id `

func scanDevice(row pgx.Row) (*DeviceRow, error) {
	var d DeviceRow
	err := row.Scan(&d.ID, &d.UserID, &d.OwnerName, &d.OwnerGroupID, &d.Shortname, &d.Name, &d.Label, &d.CN, &d.VPNIP,
		&d.CertSerial, &d.Fingerprint, &d.NotBefore, &d.NotAfter, &d.Status,
		&d.RevokeReason, &d.Note, &d.Transport, &d.IssuedAt, &d.RenewedAt, &d.RevokedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &d, err
}

// DeviceDomain 设备完整域名：label.shortname.域名后缀。shortname 是属主的命名
// 空间段（users.shortname，全局唯一），label 仅要求在该命名空间内唯一；改短域名
// 会整体改变该用户的设备解析域名（DNS 任务随之换记录），证书 CN 不含域名段、
// 绑定锚点是 sub，因此换短域名不需要重发任何证书。
func (a *App) DeviceDomain(d *DeviceRow) string {
	return d.Label + "." + d.Shortname + "." + a.settingsCopy().DomainSuffix
}

// DomainOf 无 DeviceRow 上下文（发证事务内等）时的同款拼接。
func (a *App) DomainOf(label, shortname string) string {
	return label + "." + shortname + "." + a.settingsCopy().DomainSuffix
}

// GetDevice 读取单设备（可见性由调用方校验）。
func (a *App) GetDevice(ctx context.Context, id string) (*DeviceRow, error) {
	return scanDevice(a.store.Pool.QueryRow(ctx,
		`select `+deviceCols+deviceFrom+`where d.id=$1`, id))
}

// certTTLDays 发证/续期可选的证书有效期（天）；0 走服务器默认 CERT_TTL。
var certTTLDays = map[int]time.Duration{
	30: 30 * 24 * time.Hour, 90: 90 * 24 * time.Hour, 180: 180 * 24 * time.Hour,
	365: 365 * 24 * time.Hour, 1095: 1095 * 24 * time.Hour,
	1825: 1825 * 24 * time.Hour, 3650: 3650 * 24 * time.Hour,
}

// resolveCertTTL 解析用户选的有效期：白名单校验，并按 CA 到期日钳制
// （子证书不能活得比签发它的 CA 久；CA 已过期则拒绝签发）。
func (a *App) resolveCertTTL(days int) (time.Duration, error) {
	ttl := a.cfg.CertTTL
	if days != 0 {
		v, ok := certTTLDays[days]
		if !ok {
			return 0, &InvalidError{Code: "ttl_invalid", Msg: "ttl_days must be one of 30/90/180/365/1095/1825/3650 or omitted for server default"}
		}
		ttl = v
	}
	if caLeft := time.Until(a.ca.Cert().NotAfter); ttl > caLeft {
		ttl = caLeft
	}
	if ttl <= 0 {
		return 0, &InvalidError{Code: "ca_expired", Msg: "CA certificate already expired, cannot issue"}
	}
	return ttl, nil
}

// normalizeTransport 发证传输协议取值：''/auto=UDP 优先（服务器 tcp4-server 时
// 失败自动回退 TCP）；tcp=强制 TCP（渲染 proto tcp-client，UDP 被运营商打残的线路用）。
func normalizeTransport(v string) (string, error) {
	switch v {
	case "", "auto":
		return "auto", nil
	case "tcp":
		return "tcp", nil
	}
	return "", &InvalidError{Code: "transport_invalid", Msg: "transport must be auto or tcp"}
}

// IssueDevice 自助发证：事务内锁用户行做配额检查、分配 IP、写入证书与一次性领取令牌。
// ttlDays 为 0 时用服务器默认 CERT_TTL；可选值见 certTTLDays。
func (a *App) IssueDevice(ctx context.Context, actor *User, name, label, note string, ttlDays int, transport string) (*DeviceRow, string, error) {
	if actor.Disabled {
		return nil, "", ErrDisabled
	}
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 64 {
		return nil, "", &InvalidError{Code: "name_required", Msg: "Device name is required (max 64 chars)"}
	}
	note = strings.TrimSpace(note)
	if len(note) > 200 {
		return nil, "", &InvalidError{Code: "note_too_long", Msg: "Note too long"}
	}
	label = strings.ToLower(strings.TrimSpace(label))
	autoLabel := label == ""
	if !autoLabel && (!labelRe.MatchString(label) || strings.Contains(label, "--")) {
		return nil, "", &InvalidError{Code: "label_invalid", Msg: "Label: 1-26 chars, lowercase letters/digits/single hyphens, no leading/trailing hyphen"}
	}
	if !subRe.MatchString(actor.Sub) || strings.Contains(actor.Sub, "--") {
		return nil, "", &InvalidError{Code: "sub_unsupported", Msg: "Subject contains unsupported characters"}
	}
	ttl, err := a.resolveCertTTL(ttlDays)
	if err != nil {
		return nil, "", err
	}
	tp, err := normalizeTransport(transport)
	if err != nil {
		return nil, "", err
	}

	for attempt := 0; attempt < 5; attempt++ {
		candidate := label
		if autoLabel {
			candidate = uniqueLabel(name, attempt)
		}
		row, token, err := a.issueOnce(ctx, actor, name, candidate, note, autoLabel, ttl, tp)
		if errors.Is(err, errRetryIP) {
			continue
		}
		if err != nil {
			return nil, "", err
		}
		a.postIssueTx(ctx, row)
		return row, token, nil
	}
	return nil, "", &ConflictError{Code: "ip_conflict", Msg: "IP allocation conflict, please retry"}
}

var errRetryIP = errors.New("ip conflict")

func (a *App) issueOnce(ctx context.Context, actor *User, name, label, note string, autoLabel bool, ttl time.Duration, transport string) (*DeviceRow, string, error) {
	cn := label + "--" + actor.Sub
	issue, err := a.ca.Issue(cn, ttl, false)
	if err != nil {
		return nil, "", err
	}
	var out *DeviceRow
	var claimToken string
	err = pgx.BeginFunc(ctx, a.store.Pool, func(tx pgx.Tx) error {
		// 用户行锁：同一用户发证串行，防并发超发
		var grp string
		var disabled bool
		if err := tx.QueryRow(ctx,
			`select group_id, disabled from users where id=$1 for update`, actor.ID).
			Scan(&grp, &disabled); err != nil {
			return err
		}
		if disabled {
			return ErrDisabled
		}
		var quota int
		if err := tx.QueryRow(ctx, `select quota from groups where id=$1`, grp).Scan(&quota); err != nil {
			return err
		}
		used, err := a.store.CountActiveByUserTx(ctx, tx, actor.ID)
		if err != nil {
			return err
		}
		if used >= quota {
			return ErrQuota
		}
		ip, err := a.store.AllocIP(ctx, tx, a.cfg.PoolStart, a.cfg.PoolEnd)
		if err != nil {
			return err
		}
		claimToken = makeToken()
		var id string
		err = tx.QueryRow(ctx, `
			insert into devices(user_id,name,label,cn,vpn_ip,cert_serial,cert_fingerprint,
				cert_not_before,cert_not_after,note,transport,config)
			values($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
			on conflict on constraint devices_user_label_key do nothing
			returning id`,
			actor.ID, name, label, cn, ip, issue.Serial, issue.Fingerprint,
			issue.NotBefore, issue.NotAfter, note, transport, a.renderOVPN(issue, transport)).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) { // label 在该用户命名空间内被占用
			if autoLabel {
				return errRetryIP // 用外循环换后缀重试
			}
			return &ConflictError{Code: "label_taken", Msg: "Label already taken"}
		} else if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			insert into cert_serials(serial,device_id,fingerprint,not_before,not_after,cn)
			values($1,$2,$3,$4,$5,$6)
			on conflict(serial) do nothing`,
			issue.Serial, id, issue.Fingerprint, issue.NotBefore, issue.NotAfter, cn); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			insert into download_tokens(token_hash,device_id,created_by,config,expires_at)
			values($1,$2,$3,$4,$5)`,
			hashToken(claimToken), id, actor.ID, a.renderOVPN(issue, transport),
			time.Now().Add(a.cfg.DownloadTTL)); err != nil {
			return err
		}
		if err := a.store.Audit(ctx, tx, AuditEntry{ActorUserID: actor.ID, ActorSub: actor.Sub,
			Action: "device.issue", TargetType: "device", TargetID: id, TargetName: label,
			Detail: map[string]any{"vpn_ip": ip.String(), "serial": issue.Serial,
				"ttl_days": int(issue.NotAfter.Sub(issue.NotBefore).Hours() / 24),
				"transport": transport}, IP: actor.Sub}); err != nil {
			return err
		}
		if err := a.enqueueDeviceSync(ctx, tx, id, cn, label, a.DomainOf(label, actor.Shortname), ip.String(), true); err != nil {
			return err
		}
		var err2 error
		out, err2 = scanDevice(tx.QueryRow(ctx,
			`select `+deviceCols+deviceFrom+`where d.id=$1`, id))
		return err2
	})
	if err != nil {
		var pgErr interface{ SQLState() string }
		if errors.As(err, &pgErr) && pgErr.SQLState() == "23505" { // 唯一约束：并发抢同一 IP/序列
			return nil, "", errRetryIP
		}
		return nil, "", err
	}
	return out, claimToken, nil
}

// RenewDevice 换证：沿用设备记录（label、域名、VPN IP、属主），换新证书与领取令牌。
// 已过期的设备重新占用名额，需再过配额；active 设备不重复占用。
// 换证后客户端须重新下载 .ovpn（新证书嵌在配置里），ttlDays 语义同 IssueDevice；
// transport 传空沿用设备原值，否则按新值重渲染配置（换协议的正路）。
func (a *App) RenewDevice(ctx context.Context, actor, owner *User, dev *DeviceRow, ttlDays int, transport string) (*DeviceRow, string, error) {
	if actor.Disabled {
		return nil, "", ErrDisabled
	}
	if owner.Disabled {
		return nil, "", ErrDisabled
	}
	if dev.Status == "revoked" {
		return nil, "", &ConflictError{Code: "device_revoked", Msg: "Device revoked; issue a new certificate"}
	}
	ttl, err := a.resolveCertTTL(ttlDays)
	if err != nil {
		return nil, "", err
	}
	tp, err := normalizeTransport(orDefault(transport, dev.Transport))
	if err != nil {
		return nil, "", err
	}
	issue, err := a.ca.Issue(dev.CN, ttl, false)
	if err != nil {
		return nil, "", err
	}
	var claimToken string
	var out *DeviceRow
	err = pgx.BeginFunc(ctx, a.store.Pool, func(tx pgx.Tx) error {
		var disabled bool
		if err := tx.QueryRow(ctx,
			`select disabled from users where id=$1 for update`, owner.ID).Scan(&disabled); err != nil {
			return err
		}
		if disabled {
			return ErrDisabled
		}
		var status, currentSerial string
		var notAfter time.Time
		if err := tx.QueryRow(ctx,
			`select status, cert_not_after, cert_serial from devices where id=$1 for update`, dev.ID).
			Scan(&status, &notAfter, &currentSerial); err != nil {
			return err
		}
		expiredNow := status == "expired" || (status == "active" && notAfter.Before(time.Now()))
		if status == "revoked" {
			return &ConflictError{Code: "device_revoked", Msg: "Device revoked; issue a new certificate"}
		}
		if currentSerial != dev.CertSerial {
			return &ConflictError{Code: "device_stale", Msg: "Certificate updated; refresh and retry"}
		}
		if expiredNow {
			var grp string
			var quota int
			if err := tx.QueryRow(ctx,
				`select u.group_id, g.quota from users u join groups g on g.id=u.group_id where u.id=$1`,
				owner.ID).Scan(&grp, &quota); err != nil {
				return err
			}
			used, err := a.store.CountActiveByUserTx(ctx, tx, owner.ID)
			if err != nil {
				return err
			}
			if used >= quota {
				return ErrQuota
			}
		}
		if _, err := tx.Exec(ctx, `
			update cert_serials set superseded_at=now(), revoked_at=coalesce(revoked_at, now()),
				revoke_reason='superseded', cn=coalesce(cn,$2)
				where serial=$1 and revoked_at is null and superseded_at is null`,
			dev.CertSerial, dev.CN); err != nil {
			return err
		}
		claimToken = makeToken()
		if _, err := tx.Exec(ctx, `
			update devices set cert_serial=$2, cert_fingerprint=$3, cert_not_before=$4,
				cert_not_after=$5, status='active', revoked_at=null, revoke_reason='',
				renewed_at=now(), updated_at=now(), transport=$7, config=$6 where id=$1`,
			dev.ID, issue.Serial, issue.Fingerprint, issue.NotBefore, issue.NotAfter,
			a.renderOVPN(issue, tp), tp); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			insert into cert_serials(serial,device_id,fingerprint,not_before,not_after,cn)
			values($1,$2,$3,$4,$5,$6)`,
			issue.Serial, dev.ID, issue.Fingerprint, issue.NotBefore, issue.NotAfter, dev.CN); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `delete from download_tokens where device_id=$1`, dev.ID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			insert into download_tokens(token_hash,device_id,created_by,config,expires_at)
			values($1,$2,$3,$4,$5)`,
			hashToken(claimToken), dev.ID, actor.ID, a.renderOVPN(issue, tp),
			time.Now().Add(a.cfg.DownloadTTL)); err != nil {
			return err
		}
		if err := a.store.Audit(ctx, tx, AuditEntry{ActorUserID: actor.ID, ActorSub: actor.Sub,
			Action: "device.renew", TargetType: "device", TargetID: dev.ID, TargetName: dev.Label,
			Detail: map[string]any{"old_serial": dev.CertSerial, "serial": issue.Serial,
				"ttl_days": int(issue.NotAfter.Sub(issue.NotBefore).Hours() / 24),
				"transport": tp}}); err != nil {
			return err
		}
		if err := a.enqueueDeviceSync(ctx, tx, dev.ID, dev.CN, dev.Label, a.DomainOf(dev.Label, dev.Shortname), dev.VPNIP, true); err != nil {
			return err
		}
		var err2 error
		out, err2 = scanDevice(tx.QueryRow(ctx,
			`select `+deviceCols+deviceFrom+`where d.id=$1`, dev.ID))
		return err2
	})
	if err != nil {
		return nil, "", err
	}
	a.postIssueTx(ctx, out)
	return out, claimToken, nil
}

// RevokeDevice 属主吊销；进 CRL、释放名额、删 CCD、通知 DNS 钩子。
func (a *App) RevokeDevice(ctx context.Context, actor *User, dev *DeviceRow, reason string) error {
	err := pgx.BeginFunc(ctx, a.store.Pool, func(tx pgx.Tx) error {
		var status, currentSerial, cn, label, ip, shortname string
		if err := tx.QueryRow(ctx, `select d.status, d.cert_serial, d.cn, d.label, host(d.vpn_ip), u.shortname
				from devices d join users u on u.id = d.user_id where d.id=$1 for update of d`, dev.ID).
			Scan(&status, &currentSerial, &cn, &label, &ip, &shortname); err != nil {
			return err
		}
		if status == "revoked" {
			return &ConflictError{Code: "device_revoked", Msg: "Device revoked"}
		}
		if _, err := tx.Exec(ctx,
			`update devices set status='revoked', revoked_at=now(), revoke_reason=$2, updated_at=now(), config='' where id=$1`,
			dev.ID, reason); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx,
			`update cert_serials set revoked_at=now(), revoke_reason='revoked', cn=coalesce(cn,$2)
				where serial=$1 and revoked_at is null`,
			currentSerial, cn); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `delete from download_tokens where device_id=$1`, dev.ID); err != nil {
			return err
		}
		if err := a.enqueueDeviceSync(ctx, tx, dev.ID, cn, label, a.DomainOf(label, shortname), ip, false); err != nil {
			return err
		}
		return a.store.Audit(ctx, tx, AuditEntry{ActorUserID: actor.ID, ActorSub: actor.Sub,
			Action: "device.revoke", TargetType: "device", TargetID: dev.ID, TargetName: dev.Label,
			Detail: map[string]any{"reason": reason, "serial": currentSerial}})
	})
	if err != nil {
		return err
	}
	if err := a.RebuildCRL(ctx); err != nil {
		a.logf("吊销后重建 CRL 失败: %v", err)
	}
	a.RunSyncOnce(ctx)
	return nil
}

// RevokeAllForUser 管理员停用时吊销全部有效设备。
func (a *App) RevokeAllForUser(ctx context.Context, actor *User, userID, reason string) (int, error) {
	rows, err := a.store.Pool.Query(ctx,
		`select `+deviceCols+deviceFrom+`where d.user_id=$1 and d.status='active'`, userID)
	if err != nil {
		return 0, err
	}
	var devs []*DeviceRow
	for rows.Next() {
		var d DeviceRow
		if err := rows.Scan(&d.ID, &d.UserID, &d.OwnerName, &d.OwnerGroupID, &d.Shortname, &d.Name, &d.Label, &d.CN, &d.VPNIP,
			&d.CertSerial, &d.Fingerprint, &d.NotBefore, &d.NotAfter, &d.Status,
			&d.RevokeReason, &d.Note, &d.Transport, &d.IssuedAt, &d.RenewedAt, &d.RevokedAt); err != nil {
			rows.Close()
			return 0, err
		}
		devs = append(devs, &d)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	n := 0
	for _, d := range devs {
		if err := a.RevokeDevice(ctx, actor, d, reason); err == nil {
			n++
		} else if !errors.Is(err, ErrNotFound) {
			return n, err
		}
	}
	return n, nil
}

// DeleteDevice 删除已吊销或已过期的设备记录，释放 label 与 IP。
// 证书序列保留在 cert_serials（device_id 置空）直至到期前继续进 CRL。
func (a *App) DeleteDevice(ctx context.Context, actor *User, dev *DeviceRow) error {
	err := pgx.BeginFunc(ctx, a.store.Pool, func(tx pgx.Tx) error {
		var status, cn, label, ip, shortname string
		if err := tx.QueryRow(ctx, `
			select case when d.status='active' and d.cert_not_after <= now() then 'expired' else d.status end,
				d.cn, d.label, host(d.vpn_ip), u.shortname
			from devices d join users u on u.id = d.user_id where d.id=$1 for update of d`, dev.ID).
			Scan(&status, &cn, &label, &ip, &shortname); err != nil {
			return err
		}
		if status == "active" {
			return &ConflictError{Code: "revoke_first", Msg: "Revoke the device first"}
		}
		if _, err := tx.Exec(ctx,
			`update cert_serials set revoked_at=now(), revoke_reason='revoked', cn=coalesce(cn,$2)
				where serial=$1 and revoked_at is null and superseded_at is null`,
			dev.CertSerial, dev.CN); err != nil {
			return err
		}
		if err := a.enqueueDeviceSync(ctx, tx, dev.ID, cn, label, a.DomainOf(label, shortname), ip, false); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `delete from devices where id=$1`, dev.ID); err != nil {
			return err
		}
		return a.store.Audit(ctx, tx, AuditEntry{ActorUserID: actor.ID, ActorSub: actor.Sub,
			Action: "device.delete", TargetType: "device", TargetID: dev.ID, TargetName: dev.Label})
	})
	if err != nil {
		return err
	}
	if err := a.RebuildCRL(ctx); err != nil {
		a.logf("删除后重建 CRL 失败: %v", err)
	}
	a.RunSyncOnce(ctx)
	return nil
}

// RenameDevice 修改显示名和/或域名 label。改 label 不动证书：CN 保持签发时的
// label--sub 构成（内部固定标识，CCD 文件与换证沿用），域名成对重新登记
// （remove 旧 / add 新），VPN IP 与已下载配置不受影响。
func (a *App) RenameDevice(ctx context.Context, actor *User, dev *DeviceRow, name string, label *string, note *string) error {
	newName := strings.TrimSpace(name)
	if name != "" && newName == "" {
		return &InvalidError{Code: "name_required", Msg: "Device name is required (max 64 chars)"}
	}
	changeName := newName != "" && newName != dev.Name
	newLabel := dev.Label
	changeLabel := false
	if label != nil {
		v := strings.ToLower(strings.TrimSpace(*label))
		if !labelRe.MatchString(v) || strings.Contains(v, "--") {
			return &InvalidError{Code: "label_invalid", Msg: "Label: 1-26 chars, lowercase letters/digits/single hyphens, no leading/trailing hyphen"}
		}
		if v != dev.Label {
			newLabel, changeLabel = v, true
		}
	}
	newNote := dev.Note
	changeNote := false
	if note != nil {
		v := strings.TrimSpace(*note)
		if len(v) > 200 {
			return &InvalidError{Code: "note_too_long", Msg: "Note too long"}
		}
		if v != dev.Note {
			newNote, changeNote = v, true
		}
	}
	if !changeName && !changeLabel && !changeNote {
		return nil
	}
	targetName := newName
	if !changeName {
		targetName = dev.Name
	}
	err := pgx.BeginFunc(ctx, a.store.Pool, func(tx pgx.Tx) error {
		var cur string
		if err := tx.QueryRow(ctx, `select label from devices where id=$1 for update`, dev.ID).Scan(&cur); err != nil {
			return err
		}
		if changeLabel && cur != dev.Label {
			return &ConflictError{Code: "device_stale", Msg: "Device updated; refresh and retry"}
		}
		if _, err := tx.Exec(ctx, `update devices set name=$2, label=$3, note=$4, updated_at=now() where id=$1`,
			dev.ID, targetName, newLabel, newNote); err != nil {
			var pe *pgconn.PgError
			if errors.As(err, &pe) && pe.Code == "23505" {
				return &ConflictError{Code: "label_taken", Msg: "Label already used in this namespace"}
			}
			return err
		}
		if changeLabel && a.cfg.DNSHookCmd != "" {
			var shortname, ip string
			if err := tx.QueryRow(ctx, `select u.shortname, host(d.vpn_ip)
					from devices d join users u on u.id=d.user_id where d.id=$1`, dev.ID).
				Scan(&shortname, &ip); err != nil {
				return err
			}
			id := dev.ID
			if err := a.store.EnqueueSync(ctx, tx, "dns", "remove",
				dev.CN, a.DomainOf(dev.Label, shortname), ip, &id); err != nil {
				return err
			}
			if err := a.store.EnqueueSync(ctx, tx, "dns", "add",
				dev.CN, a.DomainOf(newLabel, shortname), ip, &id); err != nil {
				return err
			}
		}
		return a.store.Audit(ctx, tx, AuditEntry{ActorUserID: actor.ID, ActorSub: actor.Sub,
			Action: "device.rename", TargetType: "device", TargetID: dev.ID, TargetName: targetName,
			Detail: map[string]any{"old": dev.Name, "old_label": dev.Label, "label_changed": changeLabel, "note_changed": changeNote}})
	})
	if err != nil {
		return err
	}
	if changeLabel {
		a.RunSyncOnce(ctx)
	}
	return nil
}

// ClaimDownload 一次性领取：无论是否有会话，凭 token 拉取一次。
// 返回配置全文与设备名/label（下载文件名用，优先设备名）。
func (a *App) ClaimDownload(ctx context.Context, token string, actor *User, ip string) (string, string, string, error) {
	var devID, config string
	err := a.store.Pool.QueryRow(ctx, `
		update download_tokens t set used_at=now()
		from devices d join users u on u.id=d.user_id
		where t.device_id=d.id and t.token_hash=$1 and t.used_at is null and t.expires_at > now()
		  and d.status='active' and d.cert_not_after > now() and not u.disabled and t.config=d.config
		returning t.device_id, t.config`, hashToken(token)).Scan(&devID, &config)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", "", ErrNotFound
	}
	if err != nil {
		return "", "", "", err
	}
	var label, devName string
	_ = a.store.Pool.QueryRow(ctx, `select label, name from devices where id=$1`, devID).Scan(&label, &devName)
	sub, name := "-", ""
	var actorID any
	if actor != nil {
		sub, name, actorID = actor.Sub, actor.Name, actor.ID
	}
	_ = a.store.Audit(ctx, nil, AuditEntry{ActorUserID: actorID, ActorSub: sub,
		Action: "device.download", TargetType: "device", TargetID: devID, TargetName: name, Detail: map[string]any{"label": label}, IP: ip})
	return config, devName, label, nil
}

func firstN(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

var labelRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,24}[a-z0-9])?$`)
var ccdNameRe = regexp.MustCompile(`^[A-Za-z0-9._@=,-]{1,128}$`)

// uniqueLabel 由设备名生成候选 label；中文名回退随机前缀。attempt 用于加后缀重试。
// CN = label + "--" + sub（Casdoor sub 为 36 位 UUID，X509 CN 上限 64 → label ≤26）
func uniqueLabel(name string, attempt int) string {
	base := slug(name)
	if len(base) > 20 {
		base = strings.Trim(base[:20], "-")
	}
	if base == "" {
		base = "dev"
	}
	cand := base
	switch {
	case attempt == 0:
	case attempt < 10:
		cand = fmt.Sprintf("%s-%d", base, attempt)
	default:
		cand = fmt.Sprintf("%s-%s", base, randHex(3))
	}
	if !labelRe.MatchString(cand) {
		cand = "dev-" + randHex(3)
	}
	return cand
}

func randHex(n int) string {
	const hexdigits = "0123456789abcdef"
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "x00"
	}
	for i := range b {
		b[i] = hexdigits[b[i]%16]
	}
	return string(b)
}

// slug 保留 ASCII 字母数字与 - . _，其余（含中文）转 -；折叠连续 -，去首尾。
// SweepExpired 把已过有效期的 active 设备落成 expired（释放名额显示口径）。
func (a *App) SweepExpired(ctx context.Context) (int64, error) {
	tag, err := a.store.Pool.Exec(ctx,
		`update devices set status='expired', updated_at=now()
			where status='active' and cert_not_after < now()`)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

func (a *App) RebuildCRL(ctx context.Context) error {
	a.crlMu.Lock()
	defer a.crlMu.Unlock()
	serials, err := a.store.RevokedSerials(ctx)
	if err != nil {
		return err
	}
	rev := make([]pki.RevokedSerial, 0, len(serials))
	for _, r := range serials {
		rev = append(rev, pki.RevokedSerial{SerialHex: r.Serial, At: r.At, Reason: r.Reason})
	}
	// 吊销集合未变且 CRL 未到临期：不重写文件。SIGHUP 实测为 hard restart，
	// 运维侧用 PathModified 监视该文件按需 reload，空写会造成无谓重启。
	fp := crlFingerprint(rev)
	if fp == a.crlFP && a.crlFP != "" && time.Until(a.crlNext) > 4*time.Hour {
		if _, statErr := os.Stat(a.cfg.CRLPath); statErr == nil {
			return nil
		}
	}
	if err := a.ca.WriteCRL(a.cfg.CRLPath, rev, 24*time.Hour); err != nil {
		return err
	}
	a.crlFP = fp
	a.crlNext = time.Now().Add(24 * time.Hour)
	return nil
}

// crlFingerprint 对吊销条目集合（序列|吊销时间|reason）做与顺序无关的哈希。
// 仅重建时刻变化（thisUpdate/nextUpdate 前移）时指纹不变。
func crlFingerprint(rev []pki.RevokedSerial) string {
	lines := make([]string, 0, len(rev))
	for _, r := range rev {
		lines = append(lines, strings.ToLower(r.SerialHex)+"|"+
			r.At.UTC().Format(time.RFC3339)+"|"+r.Reason)
	}
	sort.Strings(lines)
	h := sha256.New()
	for _, l := range lines {
		h.Write([]byte(l))
		h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func slug(s string) string {
	var sb strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			sb.WriteRune(r)
			prevDash = false
		case r == ' ', r == '_', r == '.', r == '-', r == '/':
			if !prevDash && sb.Len() > 0 {
				sb.WriteByte('-')
				prevDash = true
			}
		}
	}
	out := strings.Trim(sb.String(), "-")
	out = strings.ReplaceAll(out, "--", "-")
	return out
}
