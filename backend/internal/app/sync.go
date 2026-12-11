package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// EnqueueSync 登记一条 CCD/DNS 同步任务；同类别、同键的未完成任务被新任务覆盖。
// 去重键：ccd 按 CN（文件名即 CN），dns 按完整域名——label 仅是用户命名空间内的
// 设备段，域名才是全局资源，跨用户同名时，迟到的旧 remove 不得越过新 add 去删除
// 登记（dns 任务的 label 列存的就是完整域名）。
// deviceID 传 nil 时用 pgtype 之外的 uuid 字符串亦可（列可空）。
func (s *Store) EnqueueSync(ctx context.Context, x execer, kind, op, cn, label, vpnIP string, deviceID *string) error {
	if x == nil {
		x = s.Pool
	}
	key := cn
	if kind == "dns" {
		key = label
	}
	if _, err := x.Exec(ctx,
		`update sync_jobs set state='done', updated_at=now()
		where kind=$1 and (case when kind='dns' then label else cn end)=cast($2 as text)
		and state <> 'done'`, kind, key); err != nil {
		return err
	}
	_, err := x.Exec(ctx, `
		insert into sync_jobs(kind,op,device_id,cn,label,vpn_ip)
		values($1,$2,$3,$4,$5,$6)`,
		kind, op, deviceID, cn, label, vpnIP)
	return err
}

type SyncJob struct {
	ID        int64     `json:"id"`
	Kind      string    `json:"kind"`
	Op        string    `json:"op"`
	CN        string    `json:"cn"`
	Label     string    `json:"label"`
	VPNIP     string    `json:"vpn_ip"`
	State     string    `json:"state"`
	Attempts  int       `json:"attempts"`
	LastError string    `json:"last_error"`
	NextTry   time.Time `json:"next_try"`
}

func (s *Store) DueSyncJobs(ctx context.Context, limit int) ([]SyncJob, error) {
	rows, err := s.Pool.Query(ctx, `
		select id, kind, op, cn, label, vpn_ip, state, attempts, last_error, next_try
		from sync_jobs where state <> 'done' and next_try <= now()
		order by id limit $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SyncJob
	for rows.Next() {
		var j SyncJob
		if err := rows.Scan(&j.ID, &j.Kind, &j.Op, &j.CN, &j.Label, &j.VPNIP,
			&j.State, &j.Attempts, &j.LastError, &j.NextTry); err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

func (s *Store) OpenSyncJobs(ctx context.Context) ([]SyncJob, error) {
	rows, err := s.Pool.Query(ctx, `
		select id, kind, op, cn, label, vpn_ip, state, attempts, last_error, next_try
		from sync_jobs where state <> 'done' order by id limit 200`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SyncJob
	for rows.Next() {
		var j SyncJob
		if err := rows.Scan(&j.ID, &j.Kind, &j.Op, &j.CN, &j.Label, &j.VPNIP,
			&j.State, &j.Attempts, &j.LastError, &j.NextTry); err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

func (s *Store) finishSyncJob(ctx context.Context, id int64, jerr error) {
	if jerr == nil {
		_, _ = s.Pool.Exec(ctx,
			`update sync_jobs set state='done', last_error='', updated_at=now() where id=$1`, id)
		return
	}
	// 指数退避封顶 30 分钟；连续失败 20 次后标记 error 供人工查看
	_, _ = s.Pool.Exec(ctx, `
		update sync_jobs set attempts=attempts+1, last_error=$2,
		state = case when attempts+1 >= 20 then 'error' else 'pending' end,
		next_try = now() + make_interval(secs => least(1800, 30 * (1 << least(attempts,6)))::int),
		updated_at=now() where id=$1`, id, firstN(jerr.Error(), 300))
}

func (s *Store) RetrySyncJob(ctx context.Context, id int64) error {
	_, err := s.Pool.Exec(ctx,
		`update sync_jobs set state='pending', attempts=0, next_try=now(), updated_at=now() where id=$1 and state <> 'done'`,
		id)
	return err
}

// SyncJobRunnable 执行前复查：任务未被覆盖（done）且没有更新的同键任务排在其后。
// 覆盖并发窗口——reconciler 已读出快照后、执行前，业务路径又入队了同键新任务
// （典型：同名域名被新用户接管，迟到的旧 remove 不得再删新登记）。
func (s *Store) SyncJobRunnable(ctx context.Context, id int64) (bool, error) {
	var ok bool
	err := s.Pool.QueryRow(ctx, `
		select j.state <> 'done' and not exists (
		  select 1 from sync_jobs n
		  where n.kind = j.kind
		    and ((n.kind='dns' and n.label = j.label) or (n.kind='ccd' and n.cn = j.cn))
		    and n.id > j.id)
		from sync_jobs j where j.id = $1`, id).Scan(&ok)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return ok, err
}

// ---------- 执行器 ----------

// enqueueDeviceSync 在业务事务内登记 CCD/DNS 任务，保证与设备状态同事务生效。
// domain 为设备完整域名（label.shortname.后缀），dns 任务以其为去重键与记录内容。
func (a *App) enqueueDeviceSync(ctx context.Context, tx execer, id, cn, label, domain, ip string, add bool) error {
	op := "remove"
	if add {
		op = "add"
	}
	devID := id
	if err := a.store.EnqueueSync(ctx, tx, "ccd", op, cn, label, ip, &devID); err != nil {
		return err
	}
	if a.cfg.DNSHookCmd != "" {
		if err := a.store.EnqueueSync(ctx, tx, "dns", op, cn, domain, ip, &devID); err != nil {
			return err
		}
	}
	return nil
}

// postIssueTx 发证/换证提交后：重建 CRL 并立即尝试同步（失败留在任务表重试）。
func (a *App) postIssueTx(ctx context.Context, d *DeviceRow) {
	if err := a.RebuildCRL(ctx); err != nil {
		a.logf("重建 CRL 失败: %v", err)
	}
	a.RunSyncOnce(ctx) // 快速路径；失败的任务留在 sync_jobs 由定时器重试
}

// RunCCDAdd 写 CCD 文件（幂等，可重复执行）。
func (a *App) RunCCDAdd(cn, ip string) error {
	if a.cfg.CCDDir == "" {
		return nil
	}
	if !ccdNameRe.MatchString(cn) {
		return fmt.Errorf("CN %q 不适合写 CCD 文件", cn)
	}
	content := fmt.Sprintf("ifconfig-push %s %s\n", ip, a.cfg.Netmask)
	if err := os.MkdirAll(a.cfg.CCDDir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(a.cfg.CCDDir, cn), []byte(content), 0o644)
}

func (a *App) runCCDRemove(cn string) error {
	if a.cfg.CCDDir == "" {
		return nil
	}
	if !ccdNameRe.MatchString(cn) {
		return nil
	}
	err := os.Remove(filepath.Join(a.cfg.CCDDir, cn))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// runDNS 执行 dns 任务：domain 为任务登记的完整域名，label 从 CN 反推
// （CN = label--sub，label 内不含 "--"），payload 契约保持
// {op,label,domain,vpn_ip,ts} 不变。
func (a *App) runDNS(op, domain, cn, ip string) error {
	if a.cfg.DNSHookCmd == "" {
		return nil
	}
	label := cn
	if i := strings.Index(cn, "--"); i >= 0 {
		label = cn[:i]
	}
	payload, _ := json.Marshal(map[string]any{
		"op": op, "label": label,
		"domain": domain,
		"vpn_ip": ip, "ts": time.Now().Format(time.RFC3339),
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-c", a.cfg.DNSHookCmd)
	cmd.Stdin = strings.NewReader(string(payload))
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%v: %s", err, firstN(string(out), 200))
	}
	return nil
}

// jobLock 取同键任务的执行锁（键与 EnqueueSync 去重键一致：ccd 按 CN、dns 按域名）。
// hook 落地不是数据库事务能覆盖的，复查通过到 hook 生效之间仍有窗口：
// 旧 remove 阻塞在 hook 时，同域名新 add 可能先行执行完，随后 remove 的 hook
// 才生效删掉新登记。按键串行 + 锁内复查关掉该窗口：等待锁期间被覆盖的任务
// 复查不过直接跳过；仍在执行的任务按 id 顺序先落地，新任务随后覆盖其结果。
func (a *App) jobLock(kind, cn, label string) func() {
	k := kind + "\x00" + cn
	if kind == "dns" {
		k = kind + "\x00" + label
	}
	m, _ := a.jobMu.LoadOrStore(k, new(sync.Mutex))
	mu := m.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// RunSyncOnce 处理一批到期任务，返回执行条数。reconciler 与业务快速路径共用。
func (a *App) RunSyncOnce(ctx context.Context) int {
	jobs, err := a.store.DueSyncJobs(ctx, 20)
	if err != nil {
		return 0
	}
	return a.RunSyncSnapshot(ctx, jobs)
}

// RunSyncSnapshot 按给定任务快照执行（与 RunSyncOnce 拆分供并发回归测试）。
// 每条先取同键执行锁再复查：被同键新任务覆盖则跳过；复查通过后 hook 独占执行，
// 同键新任务只能排队在后（最终状态由更新的任务决定）。
func (a *App) RunSyncSnapshot(ctx context.Context, jobs []SyncJob) int {
	for _, j := range jobs {
		unlock := a.jobLock(j.Kind, j.CN, j.Label)
		run, err := a.store.SyncJobRunnable(ctx, j.ID)
		if err != nil || !run {
			unlock()
			continue
		}
		var jerr error
		switch j.Kind + " " + j.Op {
		case "ccd add":
			jerr = a.RunCCDAdd(j.CN, j.VPNIP)
		case "ccd remove":
			jerr = a.runCCDRemove(j.CN)
		case "dns add", "dns remove":
			jerr = a.runDNS(j.Op, j.Label, j.CN, j.VPNIP)
		default:
			jerr = fmt.Errorf("未知任务类别")
		}
		if jerr != nil {
			a.logf("同步任务 %d(%s %s %s) 失败: %v", j.ID, j.Kind, j.Op, j.CN, jerr)
		}
		a.store.finishSyncJob(ctx, j.ID, jerr)
		unlock()
	}
	return len(jobs)
}

// ResyncAll 启动对账：现役设备补 add 任务；门户格式但已无现役设备的 CCD 文件补 remove。
func (a *App) ResyncAll(ctx context.Context) error {
	suffix := a.settingsCopy().DomainSuffix
	rows, err := a.store.Pool.Query(ctx, `
		select d.id::text, d.cn, d.label, d.label || '.' || u.shortname || '.' || $1, host(d.vpn_ip)
		from devices d join users u on u.id = d.user_id
		where d.status='active' and d.cert_not_after > now()`, suffix)
	if err != nil {
		return err
	}
	live := map[string]bool{}
	type ent struct{ id, cn, label, domain, ip string }
	var ents []ent
	for rows.Next() {
		var e ent
		if err := rows.Scan(&e.id, &e.cn, &e.label, &e.domain, &e.ip); err != nil {
			rows.Close()
			return err
		}
		live[e.cn] = true
		ents = append(ents, e)
	}
	rows.Close()
	for _, e := range ents {
		id := e.id
		if err := a.store.EnqueueSync(ctx, nil, "ccd", "add", e.cn, e.label, e.ip, &id); err != nil {
			return err
		}
		if a.cfg.DNSHookCmd != "" {
			if err := a.store.EnqueueSync(ctx, nil, "dns", "add", e.cn, e.domain, e.ip, &id); err != nil {
				return err
			}
		}
	}
	if a.cfg.CCDDir != "" {
		fis, err := os.ReadDir(a.cfg.CCDDir)
		if err == nil {
			for _, fi := range fis {
				cn := fi.Name()
				// 只清理门户命名形态（label--sub）的孤儿文件，遗留 CN 一律不碰
				if !strings.Contains(cn, "--") || live[cn] || !ccdNameRe.MatchString(cn) {
					continue
				}
				if err := a.store.EnqueueSync(ctx, nil, "ccd", "remove", cn, "", "", nil); err != nil {
					return err
				}
			}
		}
	}
	a.RunSyncOnce(ctx)
	return nil
}

var _ = pgx.BeginFunc // 保留依赖导入（事务辅助在其它文件使用）
