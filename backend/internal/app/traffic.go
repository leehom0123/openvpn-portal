package app

// 流量统计：把 OpenVPN status 快照（约 10 秒一份）做相邻差值，按设备×分钟增量入库；
// 周期（今日/本周/本月）按设置 traffic_tz（空=服务器系统时区）边界聚合。
// 方向口径：OpenVPN status 的 Bytes Received/Sent 为服务端视角，本模块统一换算为
// 客户端视角——rx=下行（=服务端 Sent）、tx=上行（=服务端 Received）。
//
// 口径（已知限制，文档同步说明）：
//   - 进程重启 / CN 首次出现：只立基线不累计（首快照前流量少记 ≤1 个快照周期）；
//   - 重连或 openvpn 重启使计数归零：cur < prev 时按 cur 全量入当期（基线前少记同理）；
//   - 断线末段：快照间隔（默认 10 秒，随 openvpn status 指令周期）内最后一段少记；
//     不足一个周期的短会话可能整体少记。management 断线钩子可与其它管理客户端
//     冲突（同一时刻仅一个连接），不引入；
//   - 重复快照（文件 TIME 未推进）自然产生 0 增量，不重复计数；
//   - 增量入库失败时基线不推进，下个快照按更大区间重算（不丢增量、不重复计）；
//   - rate 取最近一对有效快照差值折算，离线或无成对样本时为 null。

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

// serverTZName 探测服务器当前时区的 IANA 名（设置页展示/初始值用）。
// Linux 常见 /etc/localtime → zoneinfo 软链；探测不到返回 ""（运行期直接跟随 time.Local）。
func serverTZName() string {
	if link, err := os.Readlink("/etc/localtime"); err == nil {
		if i := strings.Index(link, "zoneinfo/"); i >= 0 {
			name := link[i+len("zoneinfo/"):]
			if _, err := time.LoadLocation(name); err == nil {
				return name
			}
		}
	}
	if tz := strings.TrimPrefix(os.Getenv("TZ"), ":"); tz != "" {
		if _, err := time.LoadLocation(tz); err == nil {
			return tz
		}
	}
	return ""
}

// trafficLoc 当前设置生效的统计时区；未配置（空）或名称不可解析 = 服务器系统时区。
func (a *App) trafficLoc() *time.Location {
	if name := strings.TrimSpace(a.settingsCopy().TrafficTZ); name != "" {
		if loc, err := time.LoadLocation(name); err == nil {
			return loc
		}
	}
	return time.Local
}

// trafficTZName 生效时区的展示名（与实际分桶用的 trafficLoc 同源，不回显未生效的配置）。
func (a *App) trafficTZName() string {
	loc := a.trafficLoc()
	if loc == time.Local {
		if n := serverTZName(); n != "" {
			return n
		}
		_, off := time.Now().Zone()
		sign := "+"
		if off < 0 {
			sign, off = "-", -off
		}
		return fmt.Sprintf("UTC%s%d", sign, off/3600)
	}
	return loc.String()
}

type trafficAcc struct {
	rx, tx int64
	at     time.Time // 该累计值对应快照的 TIME
	since  time.Time // 会话连接时刻（变化=新会话）
}

type TrafficRate struct {
	Rx, Tx float64
	At     time.Time
}

type trafficSampler struct {
	mu    sync.Mutex
	prev  map[string]trafficAcc
	rates map[string]TrafficRate
}

func newTrafficSampler() *trafficSampler {
	return &trafficSampler{prev: map[string]trafficAcc{}, rates: map[string]TrafficRate{}}
}

// ObserveTraffic 由状态刷新循环调用：对每辆在线设备做增量采样入库。
func (a *App) ObserveTraffic(ctx context.Context) {
	if a.traf == nil {
		return
	}
	snap := a.st.Snapshot()
	if snap.Stale || snap.Updated.IsZero() {
		return
	}
	// CN → device id（含 revoked：掉线前流量也要入账）
	idByCN := map[string]string{}
	rows, err := a.store.Pool.Query(ctx, `select id::text, cn from devices`)
	if err != nil {
		a.logf("流量采样取设备失败: %v", err)
		return
	}
	for rows.Next() {
		var id, cn string
		if err := rows.Scan(&id, &cn); err != nil {
			rows.Close()
			return
		}
		idByCN[cn] = id
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return
	}

	s := a.traf
	s.mu.Lock()
	seen := map[string]bool{}
	var ups []string      // (device,minute,rx,tx)
	var advanced []string // 入库成功后才推进基线的 CN
	var pending []trafficAcc
	for cn, c := range snap.Clients {
		devID, ok := idByCN[cn]
		if !ok {
			continue
		}
		seen[cn] = true
		// 方向换算：OpenVPN status 的 Bytes Received/Sent 是服务端视角，
		// 对用户展示取客户端视角 → rx(下行)=Sent，tx(上行)=Received。
		cur := trafficAcc{rx: c.BytesTx, tx: c.BytesRx, at: snap.Updated, since: c.Since}
		p, have := s.prev[cn]
		if !have {
			s.prev[cn] = cur // 首次（含重启后）：立基线
			continue
		}
		if !cur.at.After(p.at) {
			continue // 重复/旧快照
		}
		incRx, incTx := cur.rx-p.rx, cur.tx-p.tx
		if incRx < 0 || cur.since != p.since {
			incRx = cur.rx // 计数重置/新会话：从 0 起算
		}
		if incTx < 0 || cur.since != p.since {
			incTx = cur.tx
		}
		dt := cur.at.Sub(p.at).Seconds()
		if dt > 0 && (incRx > 0 || incTx > 0) {
			s.rates[cn] = TrafficRate{Rx: float64(incRx) / dt, Tx: float64(incTx) / dt, At: cur.at}
		}
		if incRx == 0 && incTx == 0 {
			s.prev[cn] = cur
			continue
		}
		// 区间 (p.at, cur.at] 记入后一刻的分钟桶（误差 ≤1 分钟）
		ups = append(ups, fmt.Sprintf("('%s','%s',%d,%d)", devID,
			cur.at.UTC().Truncate(time.Minute).Format(time.RFC3339), incRx, incTx))
		// 基线推进延后到入库成功之后：失败时下个快照按更大区间重算，不丢增量
		advanced = append(advanced, cn)
		pending = append(pending, cur)
	}
	for cn := range s.prev {
		if !seen[cn] {
			delete(s.prev, cn) // 断线：末段（≤1 周期）不补记
			delete(s.rates, cn)
		}
	}
	s.mu.Unlock()

	if len(ups) == 0 {
		return
	}
	_, err = a.store.Pool.Exec(ctx, `
		insert into device_traffic(device_id,minute,rx,tx) values `+joinComma(ups)+`
		on conflict(device_id,minute) do update
		set rx=device_traffic.rx+excluded.rx, tx=device_traffic.tx+excluded.tx`)
	if err != nil {
		a.logf("流量增量入库失败（下个采样周期按更大区间重算）: %v", err)
		return
	}
	s.mu.Lock()
	for i, cn := range advanced {
		s.prev[cn] = pending[i]
	}
	s.mu.Unlock()
}

func joinComma(xs []string) string {
	out := ""
	for i, x := range xs {
		if i > 0 {
			out += ","
		}
		out += x
	}
	return out
}

// trafficPeriods 返回今日/本周一/本月一号在给定统计时区的起点（UTC instant）。
func trafficPeriods(loc *time.Location, now time.Time) (today, week, month time.Time) {
	lt := now.In(loc)
	t0 := time.Date(lt.Year(), lt.Month(), lt.Day(), 0, 0, 0, 0, loc)
	wd := (int(lt.Weekday()) + 6) % 7 // 周一=0
	w0 := t0.AddDate(0, 0, -wd)
	m0 := time.Date(lt.Year(), lt.Month(), 1, 0, 0, 0, 0, loc)
	return t0, w0, m0
}

type TrafficRow struct {
	DeviceID string
	TodayRx  int64
	TodayTx  int64
	WeekRx   int64
	WeekTx   int64
	MonthRx  int64
	MonthTx  int64
}

// TrafficTotals 一次查询聚合全部设备三个周期（rx=下行、tx=上行，见文件头口径）。
// 谓词取三边界最小值：三个周期起点里最早的是月初，谓词后 GROUP BY 只扫保留窗内
// 不早于它的行（400 天窗口下仍会扫部分旧行，但量级由分钟桶数决定，可用）。
func (a *App) TrafficTotals(ctx context.Context) (map[string]TrafficRow, error) {
	t0, w0, m0 := trafficPeriods(a.trafficLoc(), time.Now())
	lo := t0
	for _, c := range []time.Time{w0, m0} {
		if c.Before(lo) {
			lo = c
		}
	}
	rows, err := a.store.Pool.Query(ctx, `
		select device_id::text,
			coalesce(sum(rx) filter (where minute>=$1),0), coalesce(sum(tx) filter (where minute>=$1),0),
			coalesce(sum(rx) filter (where minute>=$2),0), coalesce(sum(tx) filter (where minute>=$2),0),
			coalesce(sum(rx) filter (where minute>=$3),0), coalesce(sum(tx) filter (where minute>=$3),0)
		from device_traffic
		where minute >= $4
		group by device_id`, t0, w0, m0, lo)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]TrafficRow{}
	for rows.Next() {
		var r TrafficRow
		if err := rows.Scan(&r.DeviceID, &r.TodayRx, &r.TodayTx, &r.WeekRx, &r.WeekTx, &r.MonthRx, &r.MonthTx); err != nil {
			return nil, err
		}
		out[r.DeviceID] = r
	}
	return out, rows.Err()
}

// RateFor 取某设备 CN 的最近实时速率（无成对样本返回 false）。
func (a *App) RateFor(cn string) (TrafficRate, bool) {
	s := a.traf
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.rates[cn]
	return r, ok
}

// PruneTraffic 保留 400 天（跨年后仍可回看去年完整数据）。
func (a *App) PruneTraffic(ctx context.Context) error {
	_, err := a.store.Pool.Exec(ctx,
		`delete from device_traffic where minute < now() - interval '400 days'`)
	return err
}

// handleTraffic GET /api/traffic：列表按设备可见性；流量数字沿用在线明细权限
// （属主或管理员），其他可见者只看到设备行。
func (a *App) handleTraffic(w http.ResponseWriter, r *http.Request) {
	u, g, _ := userFrom(r)
	devs, err := a.fetchDevices(r.Context(), u, g, r.URL.Query().Get("q"), nil)
	if err != nil {
		apiError(w, err)
		return
	}
	totals, err := a.TrafficTotals(r.Context())
	if err != nil {
		apiError(w, err)
		return
	}
	snap := a.st.Snapshot()
	items := make([]map[string]any, 0, len(devs))
	for _, d := range devs {
		op := d.UserID == u.ID || u.Role == "admin"
		it := map[string]any{
			"id": d.ID, "name": d.Name, "label": d.Label,
			"domain": d.Label + "." + a.settingsCopy().DomainSuffix,
			"mine":   d.UserID == u.ID,
			"owner":  map[string]any{"id": d.UserID, "name": d.OwnerName},
		}
		if op {
			t := totals[d.ID]
			pair := func(rx, tx int64) map[string]int64 { return map[string]int64{"rx": rx, "tx": tx} }
			it["today"] = pair(t.TodayRx, t.TodayTx)
			it["week"] = pair(t.WeekRx, t.WeekTx)
			it["month"] = pair(t.MonthRx, t.MonthTx)
			online := snap.ClientForCN(d.CN) != nil
			it["online"] = online
			if rate, ok := a.RateFor(d.CN); ok && freshRate(rate) {
				it["rate"] = map[string]float64{"rx": rate.Rx, "tx": rate.Tx}
			}
		}
		items = append(items, it)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "tz": a.trafficTZName()})
}
