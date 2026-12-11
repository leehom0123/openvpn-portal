package app

// 总看板（管理员专属）：全站设备/在线数与三周期流量聚合。
// 个人看板复用 /api/traffic 属主行，不另设接口；此处只补"全站口径"，
// 普通用户直访 403，防止绕过前端拿全站数据。

import (
	"net/http"
	"time"
)

// handleDashboardSite GET /api/dashboard/site
func (a *App) handleDashboardSite(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var total, active, online int
	// active 与设备列表一致：status=active 且证书未过期（过期由清扫器异步标记，这里实时判断）
	err := a.store.Pool.QueryRow(ctx,
		`select count(*),
		        count(*) filter (where status='active' and cert_not_after > now())
		 from devices`).Scan(&total, &active)
	if err != nil {
		apiError(w, err)
		return
	}
	snap := a.st.Snapshot()
	if !snap.Stale && !snap.Updated.IsZero() {
		// 在线数按门户在册设备计（status 文件可能含已删设备的历史 CN）
		cns := make([]string, 0, len(snap.Clients))
		for cn := range snap.Clients {
			cns = append(cns, cn)
		}
		online = 0
		if len(cns) > 0 {
			if err := a.store.Pool.QueryRow(ctx,
				`select count(*) from devices where cn = any($1)`, cns).Scan(&online); err != nil {
				apiError(w, err)
				return
			}
		}
	}
	totals, err := a.TrafficTotals(ctx)
	if err != nil {
		apiError(w, err)
		return
	}
	var sum struct{ rx, tx [3]int64 } // 0=today 1=week 2=month
	for _, t := range totals {
		sum.rx[0] += t.TodayRx
		sum.tx[0] += t.TodayTx
		sum.rx[1] += t.WeekRx
		sum.tx[1] += t.WeekTx
		sum.rx[2] += t.MonthRx
		sum.tx[2] += t.MonthTx
	}
	// 全站速率 = 各在册设备最近速率之和（无成对样本的设备不计）
	var rateRx, rateTx float64
	rows, err := a.store.Pool.Query(ctx, `select cn from devices`)
	if err != nil {
		apiError(w, err)
		return
	}
	for rows.Next() {
		var cn string
		if err := rows.Scan(&cn); err != nil {
			rows.Close()
			apiError(w, err)
			return
		}
		if rt, ok := a.RateFor(cn); ok && freshRate(rt) {
			rateRx += rt.Rx
			rateTx += rt.Tx
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		apiError(w, err)
		return
	}
	pair := func(i int) map[string]int64 {
		return map[string]int64{"rx": sum.rx[i], "tx": sum.tx[i]}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"devices_total": total,
		"active":        active,
		"online":        online,
		"today":         pair(0),
		"week":          pair(1),
		"month":         pair(2),
		"rate":          map[string]float64{"rx": rateRx, "tx": rateTx},
		"status_stale":  snap.Stale,
		"tz":            a.trafficTZName(),
	})
}

// freshRate 速率样本新鲜度（与 /api/traffic 同口径：2 分钟内）。
func freshRate(rt TrafficRate) bool {
	return time.Since(rt.At) < 2*time.Minute
}
