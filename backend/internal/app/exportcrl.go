package app

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// ExportRevokedIndex 把门户自身产生的吊销/替换记录输出为 openssl ca index.txt
// 的 R 行片段，用于生产回滚：crl-verify 指回 EasyRSA 体系前，把这些行并入
// index.txt 再 gencrl，切换期间新增的吊销不会因回滚而丢失。
// CN 取自设备表；设备记录已删除时用 revoked-<serial> 占位（该字段仅作信息，
// gencrl 只依据序列号）。
func (a *App) ExportRevokedIndex(ctx context.Context) (string, error) {
	rows, err := a.store.Pool.Query(ctx, `
		select cs.serial,
		       coalesce(cs.revoked_at, cs.superseded_at) as at,
		       cs.not_after,
		       coalesce(cs.cn, d.cn, 'revoked-'||cs.serial)
		from cert_serials cs
		left join devices d on d.id = cs.device_id
		where cs.source = 'portal'
		  and (cs.revoked_at is not null or cs.superseded_at is not null)
		order by at`)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var sb strings.Builder
	n := 0
	for rows.Next() {
		var serial, cn string
		var at time.Time
		var notAfter *time.Time
		if err := rows.Scan(&serial, &at, &notAfter, &cn); err != nil {
			return "", err
		}
		exp := at.Add(10 * 365 * 24 * time.Hour) // 缺到期信息时保守取 10 年
		if notAfter != nil {
			exp = *notAfter
		}
		// R \t 到期 \t 吊销日期 \t 序列(大写十六进制) \t unknown \t DN
		// openssl ca 要求十六进制位数为偶数，奇数长度补前导 0
		ser := strings.ToUpper(serial)
		if len(ser)%2 == 1 {
			ser = "0" + ser
		}
		fmt.Fprintf(&sb, "R\t%s\t%s\t%s\tunknown\t/CN=%s\n",
			exp.UTC().Format("060102150405Z"), at.UTC().Format("060102150405Z"),
			ser, cn)
		n++
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	a.logf("导出门户吊销 index 片段 %d 条", n)
	return sb.String(), nil
}
