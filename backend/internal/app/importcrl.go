package app

import (
	"bufio"
	"context"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"math/big"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// ImportCRL 把既有（EasyRSA/openssl ca 体系）CRL 的吊销记录并入门户的序列库。
// 幂等：同序列已存在则跳过（不覆盖门户自己的记录）。
// indexTxt 可选，提供 openssl ca index.txt 文本以补齐每台证书的到期时间；
// 无到期信息的导入条目按“永不过期”保留（保守策略，防止过早从 CRL 剔除）。
// 导入完成后重建门户 CRL（独立输出到 cfg.CRLPath，先不改服务端 crl-verify 指向）。
type ImportSummary struct {
	Entries         int `json:"entries"`     // 来源 CRL 中的吊销条目数
	Inserted        int `json:"inserted"`    // 新入库条数
	Skipped         int `json:"skipped"`     // 已存在被跳过
	WithExpiry      int `json:"with_expiry"` // 由 index.txt 补齐到期时间的条数
	RetainedForever int `json:"retained_forever"`
}

func (a *App) ImportCRL(ctx context.Context, crlPEM, indexTxt, actorSub string) (ImportSummary, error) {
	var s ImportSummary
	block, _ := pem.Decode([]byte(crlPEM))
	if block == nil || block.Type != "X509 CRL" {
		return s, fmt.Errorf("不是 X509 CRL PEM")
	}
	crl, err := x509.ParseRevocationList(block.Bytes)
	if err != nil {
		return s, fmt.Errorf("解析 CRL: %w", err)
	}
	if err := crl.CheckSignatureFrom(a.ca.Cert()); err != nil {
		return s, fmt.Errorf("CRL 签名校验失败（不是本 CA 的 CRL？）: %w", err)
	}
	expiries, indexCNs := parseIndexExpiry(indexTxt)
	s.Entries = len(crl.RevokedCertificateEntries)

	err = pgx.BeginFunc(ctx, a.store.Pool, func(tx pgx.Tx) error {
		for _, e := range crl.RevokedCertificateEntries {
			serial := strings.ToLower(e.SerialNumber.Text(16))
			reason := importedReason(e.ReasonCode)
			var notAfter any
			if t, ok := expiries[serial]; ok {
				notAfter = t
				s.WithExpiry++
			} else {
				s.RetainedForever++
			}
			tag, err := tx.Exec(ctx, `
				insert into cert_serials(serial, device_id, fingerprint, not_before, not_after,
					revoked_at, revoke_reason, source, imported_at, cn)
				values($1, null, '', $2, $3, $4, $5, 'imported', now(), $6)
				on conflict (serial) do nothing`,
				serial, crl.ThisUpdate, notAfter, e.RevocationTime, reason, indexCNs[serial])
			if err != nil {
				return err
			}
			if tag.RowsAffected() > 0 {
				s.Inserted++
			} else {
				s.Skipped++
			}
		}
		return a.store.Audit(ctx, tx, AuditEntry{ActorSub: actorSub,
			Action: "crl.import", TargetType: "crl", TargetName: block.Type,
			Detail: map[string]any{"entries": s.Entries, "inserted": s.Inserted,
				"skipped": s.Skipped, "with_expiry": s.WithExpiry}})
	})
	if err != nil {
		return s, err
	}
	if err := a.RebuildCRL(ctx); err != nil {
		return s, fmt.Errorf("导入后重建 CRL 失败: %w", err)
	}
	return s, nil
}

func importedReason(code int) string {
	return fmt.Sprintf("imported:%d", code)
}

// parseIndexExpiry 解析 openssl ca / EasyRSA 的 index.txt。实测格式（openssl 3.x）：
// 状态 \t 到期 \t 吊销日期 \t 序列(十六进制) \t unknown \t  distinguished name（如 /CN=xxx）
// 返回 序列(小写去前导零)->到期时间 与 ->通用名。
func parseIndexExpiry(text string) (map[string]time.Time, map[string]string) {
	out := map[string]time.Time{}
	cns := map[string]string{}
	for _, f := range scanIndex(text) {
		t, ok := parseASN1Time(f[1])
		if !ok || f[3] == "" {
			continue
		}
		serial := strings.ToLower(strings.ReplaceAll(f[3], ":", ""))
		if n, ok := new(big.Int).SetString(serial, 16); ok {
			k := strings.ToLower(n.Text(16))
			out[k] = t
			cns[k] = dnCN(f[5])
		}
	}
	return out, cns
}

// scanIndex 把 index.txt 拆成字段行（跳过注释与短行），字段数已验证 >=6。
func scanIndex(text string) [][]string {
	var rows [][]string
	sc := bufio.NewScanner(strings.NewReader(text))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if f := strings.Split(line, "\t"); len(f) >= 6 {
			rows = append(rows, f)
		}
	}
	return rows
}

// dnCN 从 openssl index.txt 第 6 字段的 DN（如 /CN=host,O=x）中提取通用名。
func dnCN(dn string) string {
	for _, part := range strings.Split(dn, "/") {
		if v, found := strings.CutPrefix(part, "CN="); found {
			return v
		}
	}
	return ""
}

func parseASN1Time(s string) (time.Time, bool) {
	for _, layout := range []string{"20060102150405Z", "060102150405Z"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// LegacyCNList 从 index.txt 提取仍有效（V 且未过期）证书的通用名，
// 供逐项核对后填入 auth-oauth2 的 bypass.common-names。
func LegacyCNList(indexTxt string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, f := range scanIndex(indexTxt) {
		if f[0] != "V" {
			continue
		}
		t, ok := parseASN1Time(f[1])
		if !ok || !time.Now().Before(t) {
			continue // 已过期
		}
		cn := dnCN(f[5])
		if cn != "" && !seen[cn] {
			seen[cn] = true
			out = append(out, cn)
		}
	}
	sort.Strings(out)
	return out, nil
}
