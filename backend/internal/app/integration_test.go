package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"io/fs"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/leehom0123/openvpn-portal/backend"
	"github.com/leehom0123/openvpn-portal/backend/internal/pki"
	"github.com/leehom0123/openvpn-portal/backend/internal/status"
)

// 集成测试：需要真实 PostgreSQL。
// TEST_DATABASE_URL=postgres://postgres:portaltest@10.66.1.33:15433/portal_test?sslmode=disable
func TestPortalIntegration(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("未设置 TEST_DATABASE_URL，跳过集成测试")
	}
	ctx := context.Background()
	schema := fmt.Sprintf("it_%d", time.Now().UnixNano())
	connStr := dsn + "&search_path=" + schema

	store, err := NewStore(ctx, connStr)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Pool.Close()
	if _, err := store.Pool.Exec(ctx, "create schema "+schema); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_, _ = store.Pool.Exec(context.Background(), "drop schema "+schema+" cascade")
	}()
	sub, err := fs.Sub(backend.MigrationsFS, "migrations")
	must(err)
	must(store.Migrate(ctx, sub))

	dir := t.TempDir()
	ca := testCA(t, dir)
	cfg := &Config{
		DomainSuffix: "ov.gzbit.cn", PublicURL: "http://portal.test", DefaultGroup: "default",
		PoolStart: net.ParseIP("10.99.0.10"), PoolEnd: net.ParseIP("10.99.0.250"),
		Netmask: "255.255.255.0", CertTTL: time.Hour, DownloadTTL: time.Minute, SessionTTL: time.Hour,
		CRLPath: filepath.Join(dir, "crl.pem"), CCDDir: filepath.Join(dir, "ccd"),
		StatusFile: filepath.Join(dir, "status.log"),
	}
	st := status.NewReader(cfg.StatusFile, time.Minute)
	app := &App{cfg: cfg, store: store, ca: ca, caPEM: readFile(dir + "/ca.crt"),
		st: st, log: log.New(io.Discard, "", 0), traf: newTrafficSampler()}
	app.settings = Settings{Title: "VPN 门户", DomainSuffix: cfg.DomainSuffix}
	must(app.RebuildCRL(ctx))
	handler := app.Routes(nil)
	srv := httptest.NewServer(injectUser(store, handler))
	defer srv.Close()

	mkUser := func(sub, name string, admin bool) *User {
		t.Helper()
		u, err := store.UpsertLogin(ctx, sub, name, sub+"@x.cn", admin, "default", "127.0.0.1")
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	intoNewGroup := func(userID string, quota int, vis string) string {
		t.Helper()
		var gid string
		must(store.Pool.QueryRow(ctx,
			`insert into groups(name, quota, visibility) values($1,$2,$3) returning id`,
			"grp"+randSuffix(), quota, vis).Scan(&gid))
		must(store.Pool.Exec(ctx, `update users set group_id=$2 where id=$1`, userID, gid))
		return gid
	}

	t.Run("并发发证守配额", func(t *testing.T) {
		u := mkUser("quota-one", "甲", false)
		intoNewGroup(u.ID, 2, "user")
		var wg sync.WaitGroup
		var mu sync.Mutex
		var ok, quota int
		for i := 0; i < 6; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				_, _, err := app.IssueDevice(ctx, u, fmt.Sprintf("PC-%d", i), "", "", 0, "auto")
				mu.Lock()
				defer mu.Unlock()
				switch err {
				case nil:
					ok++
				case ErrQuota:
					quota++
				default:
					t.Errorf("意外错误: %v", err)
				}
			}(i)
		}
		wg.Wait()
		if ok != 2 || quota != 4 {
			t.Fatalf("期望 2 成功 4 超额，实际 %d/%d", ok, quota)
		}
		var ips, labels int
		must(store.Pool.QueryRow(ctx,
			`select count(distinct vpn_ip), count(distinct label) from devices where user_id=$1`, u.ID).
			Scan(&ips, &labels))
		if ips != 2 || labels != 2 {
			t.Fatalf("IP/label 应各不相同: %d %d", ips, labels)
		}
	})

	t.Run("换证保留设备身份并进CRL", func(t *testing.T) {
		u := mkUser("renew-one", "乙", false)
		intoNewGroup(u.ID, 3, "user")
		dev, token, err := app.IssueDevice(ctx, u, "ThinkPad", "tp-lab", "", 0, "auto")
		must(err)
		oldSerial := dev.CertSerial
		dev2, token2, err := app.RenewDevice(ctx, u, u, dev, 0, "")
		must(err)
		if _, _, _, err := app.ClaimDownload(ctx, token, u, "1.2.3.4"); err != ErrNotFound {
			t.Fatal("换证后旧令牌仍可领取", err)
		}
		if dev2.ID != dev.ID || dev2.Label != dev.Label || dev2.VPNIP != dev.VPNIP || dev2.CN != dev.CN {
			t.Fatal("换证改变了设备身份")
		}
		if dev2.CertSerial == oldSerial {
			t.Fatal("序列未更换")
		}
		if _, _, _, err := app.ClaimDownload(ctx, token2, u, "1.2.3.4"); err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := app.ClaimDownload(ctx, token2, u, "1.2.3.4"); err != ErrNotFound {
			t.Fatal("一次性令牌重复可用")
		}
		crl := readCRL(t, cfg.CRLPath)
		if !crlHas(crl, oldSerial) {
			t.Fatal("旧序列未进 CRL")
		}
		cfgstr := string(mustBytes(store, ctx, `select config from devices where id=$1`, dev.ID))
		if !strings.Contains(cfgstr, "PRIVATE KEY") {
			t.Fatal("下载配置缺少私钥")
		}
		must(app.RevokeDevice(ctx, u, dev, "test-stale-snapshot"))
		if !crlHas(readCRL(t, cfg.CRLPath), dev2.CertSerial) {
			t.Fatal("吊销必须使用当前证书序列")
		}
	})

	t.Run("吊销与到期都释放名额", func(t *testing.T) {
		u := mkUser("slot-one", "丙", false)
		intoNewGroup(u.ID, 1, "user")
		d1, _, err := app.IssueDevice(ctx, u, "dev-a", "", "", 0, "auto")
		must(err)
		must(app.RevokeDevice(ctx, u, d1, "test"))
		d2, _, err := app.IssueDevice(ctx, u, "dev-b", "", "", 0, "auto")
		must(err) // 吊销后名额已释放
		must(store.Pool.Exec(ctx,
			`update devices set cert_not_after = now() - interval '1 minute' where id=$1`, d2.ID))
		n, err := app.SweepExpired(ctx)
		must(err)
		if n < 1 {
			t.Fatal("清扫未生效")
		}
		d3, _, err := app.IssueDevice(ctx, u, "dev-c", "", "", 0, "auto")
		must(err)
		// 名额被 d3 占用时，过期设备换证需再过配额 → 拒绝
		if _, _, err := app.RenewDevice(ctx, u, u, d2, 0, ""); err != ErrQuota {
			t.Fatalf("期望配额拒绝，实际 %v", err)
		}
		must(app.RevokeDevice(ctx, u, d3, "test"))
		revived, _, err := app.RenewDevice(ctx, u, u, d2, 0, "")
		must(err)
		if revived.Status != "active" || revived.Label != d2.Label || revived.VPNIP != d2.VPNIP {
			t.Fatal("复活未保持设备身份")
		}
	})

	t.Run("可见性与操作权限", func(t *testing.T) {
		alice := mkUser("alice", "Alice", false)
		bob := mkUser("bob", "Bob", false)
		carol := mkUser("carol", "Carol", false)
		admin := mkUser("admin-guy", "Admin", true)
		_ = admin
		gA := intoNewGroup(alice.ID, 5, "group")
		must(store.Pool.Exec(ctx, `update users set group_id=$1 where id=$2`, gA, bob.ID))
		gB := intoNewGroup(carol.ID, 5, "user")
		_ = gB

		da, _, err := app.IssueDevice(ctx, alice, "alice-laptop", "alice-pc", "", 0, "auto")
		must(err)
		_, _, err = app.IssueDevice(ctx, bob, "bob-laptop", "bob-pc", "", 0, "auto")
		must(err)
		_, _, err = app.IssueDevice(ctx, carol, "carol-laptop", "carol-pc", "", 0, "auto")
		must(err)

		must(os.WriteFile(cfg.StatusFile, []byte(fmt.Sprintf(`TIME,%d
TITLE,test
HEADER,CLIENT_LIST,Common Name,Real Address,Bytes Received,Bytes Sent,Connected Since (time_t),Username
CLIENT_LIST,%s,10.66.9.9:1111,10,20,%d,u-alice
HEADER,ROUTING_TABLE,Virtual Address,Common Name,Real Address,Last Ref
ROUTING_TABLE,%s,%s,10.66.9.9:1111,%d
END
`, time.Now().Unix(), da.CN, time.Now().Unix(), da.VPNIP, da.CN, time.Now().Unix())), 0o644))
		st.Refresh()

		items := getUser(t, srv, "bob", "/api/devices")
		if len(items) != 2 {
			t.Fatalf("bob 应看到 2 台（同组），实际 %d", len(items))
		}
		online := 0
		for _, it := range items {
			if it["mine"] == false {
				if it["label"] != "alice-pc" {
					t.Fatalf("看到了组外设备: %v", it["label"])
				}
				for _, key := range []string{"cn", "note", "cert_serial", "fingerprint"} {
					if _, ok := it[key]; ok {
						t.Fatalf("他人设备暴露字段 %s", key)
					}
				}
				// 他人设备允许 owner（仅 id+name，供列表标注属主），但不带 sub
				if o, ok := it["owner"].(map[string]any); !ok || o["name"] == nil || o["sub"] != nil {
					t.Fatalf("他人设备 owner 应仅含 id+name: %v", it["owner"])
				}
			}
			if o := it["online"].(map[string]any); o["connected"] == true {
				if _, ok := o["real_addr"]; ok {
					t.Fatal("他人设备暴露实际连接地址")
				}
				online++
			}
		}
		if online != 1 {
			t.Fatalf("在线状态未映射: %d", online)
		}
		items = getUser(t, srv, "carol", "/api/devices")
		if len(items) != 1 {
			t.Fatalf("carol 应只看到自己 1 台，实际 %d", len(items))
		}
		items = getUser(t, srv, "admin-guy", "/api/devices")
		own3 := 0
		labels := map[string]bool{"alice-pc": true, "bob-pc": true, "carol-pc": true}
		for _, it := range items {
			if labels[it["label"].(string)] {
				own3++
				if it["can_operate"] != true {
					t.Fatalf("管理员应有他人设备操作权限: %v", it["label"])
				}
			}
		}
		if own3 != 3 {
			t.Fatalf("管理员应看到这 3 台，实际 %d", own3)
		}
		// 在线会话（bob 可见 alice 的设备）
		items = getUser(t, srv, "bob", "/api/devices?online=1")
		if len(items) != 1 || items[0]["label"] != "alice-pc" {
			t.Fatalf("会话可见错误: %v", items)
		}

		code, body := req(http.MethodPatch, srv.URL+"/api/devices/"+da.ID, "admin-guy", true,
			map[string]any{"name": "renamed-by-admin"})
		if code != http.StatusOK {
			t.Fatalf("管理员代改名应 200: %d %s", code, body)
		}
		// 管理员可代重下载属主配置（含私钥，用于用户丢文件）
		if code, _ = req(http.MethodGet, srv.URL+"/api/devices/"+da.ID+"/download", "admin-guy", false, nil); code != http.StatusOK {
			t.Fatalf("管理员代下载应 200: %d", code)
		}
		code, body = req(http.MethodPost, srv.URL+"/api/devices/"+da.ID+"/renew", "bob", true, nil)
		if code != http.StatusForbidden {
			t.Fatalf("bob 换他人证应 403: %d %s", code, body)
		}
		code, body = req(http.MethodGet, srv.URL+"/api/devices/"+da.ID, "carol", false, nil)
		if code != http.StatusNotFound {
			t.Fatalf("carol 看 alice 设备应 404: %d %s", code, body)
		}
		code, body = req(http.MethodPost, srv.URL+"/api/devices", "alice", false,
			map[string]any{"name": "csrf-test"})
		if code != http.StatusForbidden {
			t.Fatalf("缺 X-CSRF 应 403: %d %s", code, body)
		}
		code, body = req(http.MethodGet, srv.URL+"/api/devices/"+da.ID+"/download", "alice", false, nil)
		if code != 200 || !strings.Contains(string(body), "PRIVATE KEY") {
			t.Fatalf("重新下载失败: %d %s", code, firstN(string(body), 120))
		}
	})

	t.Run("删除释放label并保留CRL", func(t *testing.T) {
		u := mkUser("del-one", "丁", false)
		intoNewGroup(u.ID, 3, "user")
		dev, _, err := app.IssueDevice(ctx, u, "del-me", "keep-label", "", 0, "auto")
		must(err)
		oldSerial := dev.CertSerial
		must(app.RevokeDevice(ctx, u, dev, "test"))
		must(app.DeleteDevice(ctx, u, dev))
		_, _, err = app.IssueDevice(ctx, u, "again", "keep-label", "", 0, "auto")
		must(err) // label 已释放
		crl := readCRL(t, cfg.CRLPath)
		if !crlHas(crl, oldSerial) {
			t.Fatal("删除后 CRL 丢失了未到期序列")
		}
	})

	t.Run("停用用户拒操作并可全部吊销", func(t *testing.T) {
		u := mkUser("dis-one", "戊", false)
		intoNewGroup(u.ID, 3, "user")
		dev, _, err := app.IssueDevice(ctx, u, "dis-pc", "dis-pc", "", 0, "auto")
		must(err)
		must(store.Pool.Exec(ctx, `update users set disabled=true where id=$1`, u.ID))
		if _, _, err := app.IssueDevice(ctx, u, "x", "", "", 0, "auto"); err != ErrDisabled {
			t.Fatalf("停用发证应拒绝: %v", err)
		}
		// 停用即暂停：在用证书进 CRL；重新启用后移出（无需重发证）
		must(app.RebuildCRL(ctx))
		if !crlHas(readCRL(t, cfg.CRLPath), dev.CertSerial) {
			t.Fatal("停用用户的在用证书应临时列入 CRL")
		}
		must(store.Pool.Exec(ctx, `update users set disabled=false where id=$1`, u.ID))
		must(app.RebuildCRL(ctx))
		if crlHas(readCRL(t, cfg.CRLPath), dev.CertSerial) {
			t.Fatal("重新启用后证书应从 CRL 移出")
		}
		must(store.Pool.Exec(ctx, `update users set disabled=true where id=$1`, u.ID))
		must(app.RebuildCRL(ctx))
		admin := mkUser("admin-guy2", "Admin2", true)
		n, err := app.RevokeAllForUser(ctx, admin, u.ID, "admin-disable")
		must(err)
		if n != 1 {
			t.Fatalf("应吊销 1 台: %d", n)
		}
		crl := readCRL(t, cfg.CRLPath)
		if !crlHas(crl, dev.CertSerial) {
			t.Fatal("停用吊销未进 CRL")
		}
	})

	t.Run("CRL导入幂等且保留历史吊销到到期", func(t *testing.T) {
		certPem, _ := os.ReadFile(dir + "/ca.crt")
		keyPem, _ := os.ReadFile(dir + "/ca.key")
		cb, _ := pem.Decode(certPem)
		cert, err := x509.ParseCertificate(cb.Bytes)
		must(err)
		kb, _ := pem.Decode(keyPem)
		key, err := x509.ParsePKCS1PrivateKey(kb.Bytes)
		must(err)
		mkSerial := func(hexs string) *big.Int {
			n, ok := new(big.Int).SetString(hexs, 16)
			if !ok {
				t.Fatal(hexs)
			}
			return n
		}
		revokedAt := time.Now().Add(-24 * time.Hour).UTC().Truncate(time.Second)
		lst := &x509.RevocationList{
			RevokedCertificateEntries: []x509.RevocationListEntry{
				{SerialNumber: mkSerial("aa01"), RevocationTime: revokedAt, ReasonCode: 1},
				{SerialNumber: mkSerial("bb02"), RevocationTime: revokedAt, ReasonCode: 6},
			},
			Number: big.NewInt(1), ThisUpdate: revokedAt, NextUpdate: revokedAt.Add(24 * time.Hour),
		}
		der, err := x509.CreateRevocationList(rand.Reader, lst, cert, key)
		must(err)
		extCRL := string(pem.EncodeToMemory(&pem.Block{Type: "X509 CRL", Bytes: der}))
		indexTxt := "V\t351231235959Z\t\tCC03\tunknown\t/CN=legacy-old\n" +
			"R\t361231235959Z\t251101000000Z\tBB02\tunknown\t/CN=legacy-b\n" +
			"E\t20200101000000Z\t\tDD04\tunknown\t/CN=legacy-x\n"

		sum, err := app.ImportCRL(ctx, extCRL, indexTxt, "tester")
		must(err)
		if sum.Entries != 2 || sum.Inserted != 2 || sum.WithExpiry != 1 || sum.RetainedForever != 1 {
			t.Fatalf("导入汇总异常: %+v", sum)
		}
		crl := readCRL(t, cfg.CRLPath)
		if !crlHas(crl, "aa01") || !crlHas(crl, "bb02") {
			t.Fatal("导入序列未进入门户 CRL")
		}
		var holdCode = -1
		for _, e := range crl.RevokedCertificateEntries {
			if e.SerialNumber.Cmp(mkSerial("bb02")) == 0 {
				holdCode = e.ReasonCode
			}
		}
		if holdCode != 6 {
			t.Fatalf("导入 reason 未保留: %d", holdCode)
		}
		sum2, err := app.ImportCRL(ctx, extCRL, indexTxt, "tester")
		must(err)
		if sum2.Inserted != 0 || sum2.Skipped != 2 {
			t.Fatalf("重复导入不幂等: %+v", sum2)
		}
		// 到期后自动从 CRL 剔除；无到期信息的永久保留
		must(store.Pool.Exec(ctx,
			`update cert_serials set not_after = now() - interval '1 hour' where serial='aa01'`))
		must(app.RebuildCRL(ctx))
		crl = readCRL(t, cfg.CRLPath)
		if crlHas(crl, "aa01") {
			t.Fatal("已过期的导入条目应退出 CRL")
		}
		if !crlHas(crl, "bb02") {
			t.Fatal("bb02 未到期应保留")
		}
		// 门户自己的吊销不受影响
		u := mkUser("imp-user", "CRL导入用户", false)
		intoNewGroup(u.ID, 3, "user")
		d, _, err := app.IssueDevice(ctx, u, "imp-pc", "imp-pc", "", 0, "auto")
		must(err)
		must(app.RevokeDevice(ctx, u, d, "x"))
		if !crlHas(readCRL(t, cfg.CRLPath), d.CertSerial) {
			t.Fatal("导入后门户吊销链路失效")
		}
		cns, err := LegacyCNList(indexTxt)
		must(err)
		if len(cns) != 1 || cns[0] != "legacy-old" {
			t.Fatalf("有效存量 CN 名单错误: %v", cns)
		}
		var nImp int
		must(store.Pool.QueryRow(ctx,
			`select count(*) from audit_logs where action='crl.import'`).Scan(&nImp))
		if nImp < 2 {
			t.Fatal("导入审计缺失")
		}
	})

	t.Run("CCD与DNS失败可重试", func(t *testing.T) {
		u := mkUser("sync-one", "甲二", false)
		intoNewGroup(u.ID, 5, "user")
		// CCD 故障注入：CCDDir 指向一个普通文件 -> MkdirAll 失败
		blocked := filepath.Join(dir, "ccd-blocked")
		must(os.WriteFile(blocked, []byte("x"), 0o644))
		cfg.CCDDir = blocked
		dev, _, err := app.IssueDevice(ctx, u, "retry-pc", "retry-pc", "", 0, "auto")
		must(err) // 发证本身不因同步失败而回滚
		jobs, err := store.OpenSyncJobs(ctx)
		must(err)
		var ccdJob *SyncJob
		for i := range jobs {
			if jobs[i].Kind == "ccd" && jobs[i].Op == "add" && jobs[i].CN == dev.CN {
				ccdJob = &jobs[i]
			}
		}
		if ccdJob == nil || ccdJob.State == "done" {
			t.Fatalf("CCD 任务应留在待重试: %+v", jobs)
		}
		if ccdJob.LastError == "" || ccdJob.Attempts < 1 {
			t.Fatalf("失败信息未记录: %+v", *ccdJob)
		}
		// 恢复 -> 重试成功
		cfg.CCDDir = filepath.Join(dir, "ccd2")
		forceDue(ctx, store)
		app.RunSyncOnce(ctx)
		b, err := os.ReadFile(filepath.Join(cfg.CCDDir, dev.CN))
		must(err)
		if !strings.Contains(string(b), "ifconfig-push "+dev.VPNIP) {
			t.Fatalf("恢复后 CCD 内容错误: %s", b)
		}
		jobs, err = store.OpenSyncJobs(ctx)
		must(err)
		for _, j := range jobs {
			if j.ID == ccdJob.ID {
				t.Fatalf("重试成功后任务未关闭: %+v", j)
			}
		}
		// DNS 故障注入 -> 恢复 -> 吊销/删除释放同名 -> 同名重发
		hookLog := filepath.Join(dir, "dns.log")
		cfg.DNSHookCmd = "sh -c false"
		dev2, _, err := app.IssueDevice(ctx, u, "retry-dns", "retry-dns", "", 0, "auto")
		must(err)
		jobs, _ = store.OpenSyncJobs(ctx)
		var dnsJob *SyncJob
		for i := range jobs {
			if jobs[i].Kind == "dns" && jobs[i].CN == dev2.CN {
				dnsJob = &jobs[i]
			}
		}
		if dnsJob == nil {
			t.Fatal("DNS 任务未挂起")
		}
		cfg.DNSHookCmd = "cat >> " + filepath.ToSlash(hookLog)
		forceDue(ctx, store)
		app.RunSyncOnce(ctx)
		logTxt := readFile(hookLog)
		if !strings.Contains(logTxt, `"op":"add"`) || !strings.Contains(logTxt, "retry-dns") {
			t.Fatalf("DNS add 未补发: %s", logTxt)
		}
		must(app.RevokeDevice(ctx, u, dev2, "sync-test"))
		must(app.DeleteDevice(ctx, u, dev2))
		logTxt = readFile(hookLog)
		if !strings.Contains(logTxt, `"op":"remove"`) {
			t.Fatalf("DNS remove 未送达: %s", logTxt)
		}
		if _, err := os.Stat(filepath.Join(cfg.CCDDir, dev2.CN)); !os.IsNotExist(err) {
			t.Fatal("删除后 CCD 文件残留")
		}
		dev3, _, err := app.IssueDevice(ctx, u, "again", "retry-dns", "", 0, "auto")
		must(err) // 同名 label 已释放
		if _, err := os.Stat(filepath.Join(cfg.CCDDir, dev3.CN)); err != nil {
			t.Fatal("同名重发后 CCD 未写回")
		}
	})

	t.Run("同命名空间复用：过时DNS remove被新add覆盖；跨用户同名互不干扰", func(t *testing.T) {
		ca := mkUser("dns-reuse-a", "甲用", false)
		cb := mkUser("dns-reuse-b", "乙用", false)
		intoNewGroup(ca.ID, 5, "user")
		intoNewGroup(cb.ID, 5, "user")
		cfg.CCDDir = filepath.Join(dir, "ccd3")
		hookLog := filepath.Join(dir, "dns-reuse.log")
		domA := "shared-pc." + ca.Shortname + ".ov.gzbit.cn"
		domB := "shared-pc." + cb.Shortname + ".ov.gzbit.cn"
		cfg.DNSHookCmd = "cat >> " + filepath.ToSlash(hookLog)
		devA, _, err := app.IssueDevice(ctx, ca, "共享机", "shared-pc", "", 0, "auto")
		must(err)
		// DNS 故障注入下吊销+删除：remove 进队列待重试
		cfg.DNSHookCmd = "sh -c false"
		must(app.RevokeDevice(ctx, ca, devA, "reuse-test"))
		must(app.DeleteDevice(ctx, ca, devA))
		jobs, _ := store.OpenSyncJobs(ctx)
		hasRemove := false
		for _, j := range jobs {
			if j.Kind == "dns" && j.Op == "remove" && j.Label == domA {
				hasRemove = true
			}
		}
		if !hasRemove {
			t.Fatalf("应存在挂起的 DNS remove(%s): %+v", domA, jobs)
		}
		// 同一用户内复用同名（删除后 label 释放）：新 add 必须覆盖旧 remove
		cfg.DNSHookCmd = "cat >> " + filepath.ToSlash(hookLog)
		devA2, _, err := app.IssueDevice(ctx, ca, "共享机2", "shared-pc", "", 0, "auto")
		must(err)
		jobs, _ = store.OpenSyncJobs(ctx)
		for _, j := range jobs {
			if j.Kind == "dns" && j.Op == "remove" && j.Label == domA {
				t.Fatalf("过时 remove 未被新 add 覆盖: %+v", j)
			}
		}
		forceDue(ctx, store)
		app.RunSyncOnce(ctx)
		logTxt := readFile(hookLog)
		if strings.Count(logTxt, `"op":"add"`) != 2 || strings.Contains(logTxt, `"op":"remove"`) {
			t.Fatalf("DNS 记录应只有两次 add、无 remove: %s", logTxt)
		}
		// 跨用户同名：域名天然不同，A 的 remove 只碰 A 的登记
		must(app.RevokeDevice(ctx, ca, devA2, "reuse-test"))
		must(app.DeleteDevice(ctx, ca, devA2))
		logTxt = readFile(hookLog)
		if !strings.Contains(logTxt, `"op":"remove"`) ||
			!strings.Contains(logTxt, `"domain":"`+domA+`"`) {
			t.Fatalf("A 域名的 remove 未送达: %s", logTxt)
		}
		devB, _, err := app.IssueDevice(ctx, cb, "共享机B", "shared-pc", "", 0, "auto")
		must(err)
		must(app.RevokeDevice(ctx, cb, devB, "reuse-test"))
		must(app.DeleteDevice(ctx, cb, devB))
		logTxt = readFile(hookLog)
		if !strings.Contains(logTxt, `"domain":"`+domB+`"`) {
			t.Fatalf("B 域名登记未送达: %s", logTxt)
		}
	})

	t.Run("已读出的remove被同域名add覆盖后不得执行", func(t *testing.T) {
		ca := mkUser("race-a", "竞态甲", false)
		intoNewGroup(ca.ID, 5, "user")
		cfg.CCDDir = filepath.Join(dir, "ccd4")
		hookLog := filepath.Join(dir, "race.log")
		cfg.DNSHookCmd = "cat >> " + filepath.ToSlash(hookLog)
		devA, _, err := app.IssueDevice(ctx, ca, "竞态机", "race-pc", "", 0, "auto")
		must(err)
		cfg.DNSHookCmd = "sh -c false"
		must(app.RevokeDevice(ctx, ca, devA, "race"))
		must(app.DeleteDevice(ctx, ca, devA))
		// 模拟 reconciler：取出到期快照后被业务挂起（remove 尚未执行）
		forceDue(ctx, store)
		snap, err := store.DueSyncJobs(ctx, 50)
		must(err)
		domA := "race-pc." + ca.Shortname + ".ov.gzbit.cn"
		hasRemove := false
		for _, j := range snap {
			if j.Kind == "dns" && j.Op == "remove" && j.Label == domA {
				hasRemove = true
			}
		}
		if !hasRemove {
			t.Fatalf("快照应含 dns remove(%s): %+v", domA, snap)
		}
		// 快照之后：同域名被同用户复用接管（add 入队并把旧 remove 置 done）
		cfg.DNSHookCmd = "cat >> " + filepath.ToSlash(hookLog)
		devB, _, err := app.IssueDevice(ctx, ca, "竞态机B", "race-pc", "", 0, "auto")
		must(err)
		// reconciler 苏醒，按旧快照执行：remove 必须被执行前复查跳过
		app.RunSyncSnapshot(ctx, snap)
		logTxt := readFile(hookLog)
		if !strings.Contains(logTxt, `"op":"add"`) {
			t.Fatalf("接管 add 应已送达: %s", logTxt)
		}
		if strings.Contains(logTxt, `"op":"remove"`) {
			t.Fatalf("过时 remove 不得执行（会误删新登记）: %s", logTxt)
		}
		// B 的设备正常下线，remove 才送达
		must(app.RevokeDevice(ctx, ca, devB, "race"))
		must(app.DeleteDevice(ctx, ca, devB))
		if !strings.Contains(readFile(hookLog), `"op":"remove"`) {
			t.Fatal("B 设备的真实 remove 未送达")
		}
		// 回滚导出：门户产生的吊销（含 superseded）须成 index.txt R 行
		out, err := app.ExportRevokedIndex(ctx)
		must(err)
		if !strings.Contains(out, "race-pc") {
			t.Fatalf("导出缺吊销记录: %s", out)
		}
		for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
			f := strings.Split(line, "\t")
			if len(f) != 6 || f[0] != "R" || len(f[3])%2 != 0 {
				t.Fatalf("导出行不是 index 格式: %q", line)
			}
		}
	})

	t.Run("执行互斥：阻塞remove执行中新add不得先行落地", func(t *testing.T) {
		ca := mkUser("lock-a", "锁甲", false)
		intoNewGroup(ca.ID, 5, "user")
		cfg.CCDDir = filepath.Join(dir, "ccd5")
		hookLog := filepath.Join(dir, "dns-lock.log")
		hook := filepath.Join(dir, "blocking-hook.sh")
		// remove 先到时自旋等待 hold.flag 释放（可控阻塞，<10s 由调用方控制）
		must(os.WriteFile(hook, []byte(
			"#!/bin/sh\nin=$(cat)\ncase \"$in\" in\n"+
				"  *'\"op\":\"remove\"'*) touch "+filepath.ToSlash(dir)+"/hook-started;"+
				" while [ -f "+filepath.ToSlash(dir)+"/hold.flag ]; do sleep 0.05; done ;;\nesac\n"+
				"printf '%s\\n' \"$in\" >> "+filepath.ToSlash(hookLog)+"\n"), 0o755))
		cfg.DNSHookCmd = "cat >> " + filepath.ToSlash(hookLog)
		devA, _, err := app.IssueDevice(ctx, ca, "锁机", "lock-pc", "", 0, "auto")
		must(err)
		// 故障注入下吊销+删除：remove 挂起队列
		cfg.DNSHookCmd = "sh -c false"
		must(app.RevokeDevice(ctx, ca, devA, "lock"))
		must(app.DeleteDevice(ctx, ca, devA))
		// 换阻塞 hook 后开始执行 remove：hook 自旋，任务处于"执行中"
		cfg.DNSHookCmd = "sh " + filepath.ToSlash(hook)
		forceDue(ctx, store)
		snap, err := store.DueSyncJobs(ctx, 50)
		must(err)
		must(os.WriteFile(filepath.Join(dir, "hold.flag"), []byte("1"), 0o644))
		removeDone := make(chan struct{})
		go func() { app.RunSyncSnapshot(ctx, snap); close(removeDone) }()
		waitFile(filepath.Join(dir, "hook-started"), 3*time.Second)
		// 阻塞窗口内同用户复用同域名：快速路径的 add 应被同键执行锁挡在后面
		type issueRes struct {
			ip  string
			err error
		}
		issueB := make(chan issueRes, 1)
		go func() {
			d, _, err := app.IssueDevice(ctx, ca, "锁机B", "lock-pc", "", 0, "auto")
			ip := ""
			if d != nil {
				ip = d.VPNIP
			}
			issueB <- issueRes{ip, err}
		}()
		time.Sleep(300 * time.Millisecond)
		if txt := readFile(hookLog); strings.Contains(txt, `"op":"remove"`) {
			t.Fatalf("remove 不应已完成（hold 未释放）: %s", txt)
		}
		// 释放：remove 先完成（删除），复用同名的 add 随后落地（域名重新登记）
		must(os.Remove(filepath.Join(dir, "hold.flag")))
		resB := <-issueB
		if resB.err != nil {
			t.Fatalf("复用发证失败: %v", resB.err)
		}
		<-removeDone
		lines := strings.Split(strings.TrimSpace(readFile(hookLog)), "\n")
		removeAt, addBAt := -1, -1
		for i, l := range lines {
			if strings.Contains(l, `"op":"remove"`) {
				removeAt = i
			}
			// A 的 IP 被复用属正常（删除即释放），按位置识别：remove 之后的 add 即复用机
			if removeAt >= 0 && i > removeAt && strings.Contains(l, `"op":"add"`) {
				addBAt = i
			}
		}
		if addBAt < 0 || removeAt < 0 {
			t.Fatalf("必须存在 remove 及其后覆盖的 add: %s", readFile(hookLog))
		}
	})

	t.Run("自助短域名：改名校验、域名联动与DNS换登记", func(t *testing.T) {
		ca := mkUser("sn-self", "短域名甲", false)
		cb := mkUser("sn-other", "短域名乙", false)
		intoNewGroup(ca.ID, 3, "user")
		intoNewGroup(cb.ID, 3, "user")
		cfg.CCDDir = filepath.Join(dir, "ccd6")
		hookLog := filepath.Join(dir, "dns-shortname.log")
		cfg.DNSHookCmd = "cat >> " + filepath.ToSlash(hookLog)
		defer func() { cfg.DNSHookCmd = "" }()

		// /api/me 带 shortname（首登按用户名/sub 派生）
		code, body := req(http.MethodGet, srv.URL+"/api/me", "sn-self", false, nil)
		if code != http.StatusOK || !strings.Contains(string(body), `"shortname":"`+ca.Shortname+`"`) {
			t.Fatalf("me 应回显 shortname: %d %s", code, body)
		}
		// 设备域名 = label.shortname.后缀 三段
		code, body = req(http.MethodPost, srv.URL+"/api/devices", "sn-self", true,
			map[string]any{"name": "短域名机", "label": "sn-pc"})
		if code != http.StatusCreated ||
			!strings.Contains(string(body), `"domain":"sn-pc.`+ca.Shortname+`.ov.gzbit.cn"`) {
			t.Fatalf("设备域名应为三段: %d %s", code, body)
		}
		// 非法值 422；占用 409；合法改名 200 并联动域名与 DNS 登记
		for _, bad := range []string{"a--b", "-x", "toolongname-toolongname-toolong"} {
			code, body = req(http.MethodPost, srv.URL+"/api/account/shortname", "sn-self", true,
				map[string]any{"shortname": bad})
			if code != http.StatusUnprocessableEntity || !strings.Contains(string(body), "shortname_invalid") {
				t.Fatalf("非法短域名 %q 应 422: %d %s", bad, code, body)
			}
		}
		code, body = req(http.MethodPost, srv.URL+"/api/account/shortname", "sn-self", true,
			map[string]any{"shortname": "laptop"})
		if code != http.StatusOK {
			t.Fatalf("改短域名应 200: %d %s", code, body)
		}
		_, body = req(http.MethodGet, srv.URL+"/api/me", "sn-self", false, nil)
		if !strings.Contains(string(body), `"shortname":"laptop"`) {
			t.Fatalf("me 应回显新短域名: %s", body)
		}
		_, body = req(http.MethodGet, srv.URL+"/api/devices", "sn-self", false, nil)
		if !strings.Contains(string(body), `"domain":"sn-pc.laptop.ov.gzbit.cn"`) {
			t.Fatalf("在用设备域名应随短域名更新: %s", body)
		}
		logTxt := readFile(hookLog)
		if !strings.Contains(logTxt, `"domain":"sn-pc.`+ca.Shortname+`.ov.gzbit.cn"`) ||
			!strings.Contains(logTxt, `"domain":"sn-pc.laptop.ov.gzbit.cn"`) {
			t.Fatalf("DNS 应先清旧域名再登记新域名: %s", logTxt)
		}
		// 跨用户占用：他人已用的短域名 409；同 label 不同命名空间允许
		code, body = req(http.MethodPost, srv.URL+"/api/account/shortname", "sn-other", true,
			map[string]any{"shortname": "laptop"})
		if code != http.StatusConflict || !strings.Contains(string(body), "shortname_taken") {
			t.Fatalf("占用短域名应 409: %d %s", code, body)
		}
		code, body = req(http.MethodPost, srv.URL+"/api/devices", "sn-other", true,
			map[string]any{"name": "同名机", "label": "sn-pc"})
		if code != http.StatusCreated ||
			!strings.Contains(string(body), `"domain":"sn-pc.`+cb.Shortname+`.ov.gzbit.cn"`) {
			t.Fatalf("跨用户同 label 应放行且域名隔离: %d %s", code, body)
		}
		// 设备 label 可改：域名换登记，CN/序列不动（不重发证）
		devID := strings.SplitN(string(body), `"id":"`, 2)[1]
		devID = devID[:strings.Index(devID, `"`)]
		code, body = req(http.MethodPatch, srv.URL+"/api/devices/"+devID, "sn-other", true,
			map[string]any{"label": "sn-phone"})
		if code != http.StatusOK {
			t.Fatalf("改 label 应 200: %d %s", code, body)
		}
		if _, body = req(http.MethodGet, srv.URL+"/api/devices/"+devID, "sn-other", false, nil); !strings.Contains(string(body), `"domain":"sn-phone.`+cb.Shortname+`.ov.gzbit.cn"`) ||
			!strings.Contains(string(body), `"cn":"sn-pc--`+cb.Sub+`"`) {
			t.Fatalf("label 改后域名应更新且 CN 保持签发形态: %s", body)
		}
		logTxt = readFile(hookLog)
		if !strings.Contains(logTxt, `"domain":"sn-pc.`+cb.Shortname+`.ov.gzbit.cn"`) ||
			!strings.Contains(logTxt, `"domain":"sn-phone.`+cb.Shortname+`.ov.gzbit.cn"`) {
			t.Fatalf("label 改名应成对换 DNS 登记: %s", logTxt)
		}
		// 管理员可代改（PATCH）；审计留痕
		code, body = req(http.MethodPatch, srv.URL+"/api/admin/users/"+cb.ID, "sn-self", true,
			map[string]any{"shortname": "phone"})
		// sn-self 非管理员 → 403；换 settings 用例的管理员身份又太靠后，这里验证权限即可
		if code != http.StatusForbidden {
			t.Fatalf("非管理员改他人短域名应 403: %d %s", code, body)
		}
		// 大小写归一：输入大写自动转小写保存（不 422）；放最后，避免改写上方断言依赖的 shortname
		code, body = req(http.MethodPost, srv.URL+"/api/account/shortname", "sn-other", true,
			map[string]any{"shortname": "Phone"})
		if code != http.StatusOK || !strings.Contains(string(body), `"shortname":"phone"`) {
			t.Fatalf("大写短域名应归一为小写: %d %s", code, body)
		}
	})

	t.Run("证书有效期可选并被CA钳制", func(t *testing.T) {
		ttlUser := mkUser("ttl-user", "有效期用户", false)
		intoNewGroup(ttlUser.ID, 3, "user")
		idOf := func(b []byte) string {
			s := strings.SplitN(string(b), `"id":"`, 2)[1]
			return s[:strings.Index(s, `"`)]
		}
		notAfterOf := func(b []byte) time.Time {
			s := strings.SplitN(string(b), `"not_after":"`, 2)[1]
			v, err := time.Parse(time.RFC3339, s[:strings.Index(s, `"`)])
			if err != nil {
				t.Fatalf("not_after 解析失败: %v %s", err, b)
			}
			return v
		}
		// 非白名单天数 422
		code, body := req(http.MethodPost, srv.URL+"/api/devices", "ttl-user", true,
			map[string]any{"name": "ttl机", "ttl_days": 45})
		if code != http.StatusUnprocessableEntity || !strings.Contains(string(body), "ttl_invalid") {
			t.Fatalf("非白名单 ttl_days 应 422: %d %s", code, body)
		}
		// 10 年超过测试 CA 剩余（~72h），签发成功但到期被钳到 CA 自身
		code, body = req(http.MethodPost, srv.URL+"/api/devices", "ttl-user", true,
			map[string]any{"name": "ttl机", "ttl_days": 3650})
		if code != http.StatusCreated {
			t.Fatalf("10 年发证应 201: %d %s", code, body)
		}
		caLeft := ca.Cert().NotAfter
		if na := notAfterOf(body); na.After(caLeft.Add(time.Second)) || na.Before(caLeft.Add(-30*time.Minute)) {
			t.Fatalf("发证到期应被钳到 CA 到期 %v，实际 %v", caLeft, na)
		}
		devID := idOf(body)
		// 非法传输协议 422；tcp 发证后领取链接里的配置锁 tcp-client
		code, body = req(http.MethodPost, srv.URL+"/api/devices", "ttl-user", true,
			map[string]any{"name": "ttl机2", "transport": "quic"})
		if code != http.StatusUnprocessableEntity || !strings.Contains(string(body), "transport_invalid") {
			t.Fatalf("非法 transport 应 422: %d %s", code, body)
		}
		code, body = req(http.MethodPost, srv.URL+"/api/devices", "ttl-user", true,
			map[string]any{"name": "ttl机2", "transport": "tcp"})
		if code != http.StatusCreated {
			t.Fatalf("transport=tcp 发证应 201: %d %s", code, body)
		}
		tk := strings.SplitN(string(body), `"token":"`, 2)[1]
		tk = tk[:strings.Index(tk, `"`)]
		code, body = req(http.MethodGet, srv.URL+"/api/downloads/"+tk, "", false, nil)
		if code != http.StatusOK || !strings.Contains(string(body), "proto tcp-client") {
			t.Fatalf("tcp 设备配置应锁 tcp-client: %d %.120s", code, body)
		}
		// 换证同样可选有效期：新证书、新到期，仍被 CA 钳制
		code, body = req(http.MethodPost, srv.URL+"/api/devices/"+devID+"/renew", "ttl-user", true,
			map[string]any{"ttl_days": 90})
		if code != http.StatusOK {
			t.Fatalf("换证 ttl_days=90 应 200: %d %s", code, body)
		}
		if na := notAfterOf(body); na.After(caLeft.Add(time.Second)) {
			t.Fatalf("换证到期不得超 CA: %v", na)
		}
		// 审计留痕：ttl_days 记入发证明细（钳制后的实际天数，不钉死数值）
		mkUser("ttl-admin", "有效期管理员", true)
		_, ab := req(http.MethodGet, srv.URL+"/api/admin/audit?action=device.issue", "ttl-admin", false, nil)
		if !strings.Contains(string(ab), `"ttl_days":`) {
			t.Fatalf("发证审计应含 ttl_days: %s", ab)
		}
	})

	t.Run("CRL无变化不重写文件", func(t *testing.T) {
		must(app.RebuildCRL(ctx)) // 同步 remove/add 过程中的既有吊销，确保指纹缓存最新
		mt1 := statModTime(cfg.CRLPath)
		time.Sleep(50 * time.Millisecond)
		must(app.RebuildCRL(ctx))
		if !statModTime(cfg.CRLPath).Equal(mt1) {
			t.Fatal("吊销集合未变时必须跳过写盘（PathModified 防误触发）")
		}
		// 吊销集合变化必须重写
		u := mkUser("crl-write", "写盘用户", false)
		intoNewGroup(u.ID, 3, "user")
		d, _, err := app.IssueDevice(ctx, u, "crl-w", "crl-w", "", 0, "auto")
		must(err)
		must(app.RevokeDevice(ctx, u, d, "x"))
		if statModTime(cfg.CRLPath).Equal(mt1) {
			t.Fatal("新增吊销后 CRL 未重写")
		}
		mt2 := statModTime(cfg.CRLPath)
		time.Sleep(50 * time.Millisecond)
		must(app.RebuildCRL(ctx))
		if !statModTime(cfg.CRLPath).Equal(mt2) {
			t.Fatal("变化后再次重建又空写了一次")
		}
	})

	t.Run("流量采样与周期聚合", func(t *testing.T) {
		au := mkUser("traf-alice", "流量alice", false)
		intoNewGroup(au.ID, 3, "user")
		dev, _, err := app.IssueDevice(ctx, au, "流量机", "traf-pc", "", 0, "auto")
		must(err)
		bu := mkUser("traf-bob", "流量bob", false)
		intoNewGroup(bu.ID, 3, "user")
		cu := mkUser("traf-carol", "流量carol", false)
		intoNewGroup(cu.ID, 3, "everyone")
		mkUser("traf-admin", "流量管理员", true)

		writeSt := func(tEpoch, sinceEpoch, rx, tx int64) {
			content := fmt.Sprintf(
				"TIME,x,%d\n"+
					"HEADER,CLIENT_LIST,Common Name,Real Address,Bytes Received,Bytes Sent,Connected Since (time_t),x\n"+
					"CLIENT_LIST,\"%s\",\"1.2.3.4:1\",%d,%d,%d,v\n"+
					"HEADER,ROUTING_TABLE,Virtual Address,Common Name,Last Ref\n"+
					"ROUTING_TABLE,\"10.99.0.9\",\"%s\",%d\n"+
					"END,x\n", tEpoch, dev.CN, rx, tx, sinceEpoch, dev.CN, tEpoch)
			must(os.WriteFile(cfg.StatusFile, []byte(content), 0o644))
			st.Refresh()
			app.ObserveTraffic(ctx)
		}
		now := time.Now().Unix()
		lt := time.Now().In(time.Local) // 用例阶段 settings.TrafficTZ 为空 → trafficLoc=本地
		if d := lt.Truncate(24*time.Hour).AddDate(0, 0, 1).Sub(lt); d < 3*time.Minute {
			t.Skip("距当日周期边界不足 3 分钟，跳过（防跨午夜 flaky）")
		}
		// CLIENT_LIST 列 (Bytes Received, Bytes Sent) 是服务端视角：
		// up(上行)=Received 增量，down(下行)=Sent 增量。
		writeSt(now, now-600, 1000, 2000)    // 首采只立基线
		writeSt(now, now-600, 1000, 2000)    // 重复快照 → 无增量
		writeSt(now+10, now-600, 1500, 2700) // 正常差值 → up+500 / down+700
		writeSt(now+20, now, 300, 400)       // 重连重置 → up+300 / down+400（基线前少记）

		type period struct {
			Rx int64 `json:"rx"`
			Tx int64 `json:"tx"`
		}
		var tv struct {
			Items []struct {
				ID     string             `json:"id"`
				Today  *period            `json:"today"`
				Week   *period            `json:"week"`
				Month  *period            `json:"month"`
				Rate   map[string]float64 `json:"rate"`
				Online *bool              `json:"online"`
			} `json:"items"`
		}
		code, body := req(http.MethodGet, srv.URL+"/api/traffic", "traf-alice", false, nil)
		if code != http.StatusOK {
			t.Fatalf("属主查流量应 200: %d %s", code, body)
		}
		must(json.Unmarshal(body, &tv))
		if len(tv.Items) != 1 {
			t.Fatalf("属主只应看到自己 1 台: %s", body)
		}
		it := tv.Items[0]
		if it.Today == nil || it.Today.Rx != 1100 || it.Today.Tx != 800 {
			t.Fatalf("今日聚合应 down1100/up800: %s", body)
		}
		if it.Week == nil || it.Week.Rx != 1100 || it.Month == nil || it.Month.Rx != 1100 {
			t.Fatalf("周/月应同号 1100: %s", body)
		}
		if it.Online == nil || !*it.Online {
			t.Fatalf("应在线: %s", body)
		}
		if it.Rate == nil || it.Rate["rx"] < 35 || it.Rate["rx"] > 45 {
			t.Fatalf("下行速率应≈40B/s: %s", body)
		}
		if it.Rate["tx"] < 25 || it.Rate["tx"] > 35 {
			t.Fatalf("上行速率应≈30B/s: %s", body)
		}
		// 管理员同号
		if _, body = req(http.MethodGet, srv.URL+"/api/traffic", "traf-admin", false, nil); !strings.Contains(string(body), "\"today\":{\"rx\":1100") {
			t.Fatalf("管理员应见聚合: %s", body)
		}
		// 在线会话与流量页同源带实时速率
		if _, body = req(http.MethodGet, srv.URL+"/api/devices?online=1", "traf-alice", false, nil); !strings.Contains(string(body), `"rate":{"rx":`) {
			t.Fatalf("在线会话应带实时速率: %s", body)
		}
		// 同组（同用户可见）不可见
		if _, body = req(http.MethodGet, srv.URL+"/api/traffic", "traf-bob", false, nil); !strings.Contains(string(body), `"items":[]`) {
			t.Fatalf("bob 不应看到: %s", body)
		}
		// everyone 可见者：有行、无数字（流量权限沿用在线明细）
		if _, body = req(http.MethodGet, srv.URL+"/api/traffic", "traf-carol", false, nil); !strings.Contains(string(body), "traf-pc") || strings.Contains(string(body), "today") {
			t.Fatalf("可见者不应拿到数字: %s", body)
		}
		// 总看板：属主 403，管理员全站同口径
		if code, _ = req(http.MethodGet, srv.URL+"/api/dashboard/site", "traf-alice", false, nil); code != http.StatusForbidden {
			t.Fatalf("普通用户直访总看板应 403: %d", code)
		}
		_, body = req(http.MethodGet, srv.URL+"/api/dashboard/site", "traf-admin", false, nil)
		var site struct {
			DevicesTotal int                `json:"devices_total"`
			Online       int                `json:"online"`
			Today        period             `json:"today"`
			Rate         map[string]float64 `json:"rate"`
			Tz           string             `json:"tz"`
		}
		must(json.Unmarshal(body, &site))
		// （同库有其它子测试的设备，只断言下界与本用例在线数）
		if site.DevicesTotal < 1 || site.Online != 1 {
			t.Fatalf("总看板设备/在线数不符: %s", body)
		}
		if site.Today.Rx != 1100 || site.Today.Tx != 800 {
			t.Fatalf("总看板今日聚合应 down1100/up800: %s", body)
		}
		if site.Rate["rx"] < 35 || site.Rate["rx"] > 45 {
			t.Fatalf("总看板下行速率应≈40: %s", body)
		}
		if site.Tz == "" {
			t.Fatalf("总看板应带生效时区: %s", body)
		}
		// 清场：合法空快照（后续用例看到在线集为空、prev 被清）
		must(os.WriteFile(cfg.StatusFile, []byte(fmt.Sprintf(
			"TIME,x,%d\nHEADER,CLIENT_LIST,Common Name\nHEADER,ROUTING_TABLE,Virtual Address\nEND,x\n",
			time.Now().Unix())), 0o644))
		st.Refresh()
	})

	t.Run("最后启用管理员与默认组保护", func(t *testing.T) {
		only := mkUser("sole-admin", "独管", true)
		// 之前子测试建立的管理员全部停用，构造“最后一名启用管理员”场景
		must(store.Pool.Exec(ctx,
			`update users set disabled=true where role='admin' and id <> $1`, only.ID))
		code, body := req(http.MethodPatch, srv.URL+"/api/admin/users/"+only.ID, "sole-admin", true,
			map[string]any{"role": "user"})
		if code != http.StatusConflict {
			t.Fatalf("最后启用管理员降级应 409: %d %s", code, body)
		}
		code, body = req(http.MethodPatch, srv.URL+"/api/admin/users/"+only.ID, "sole-admin", true,
			map[string]any{"disabled": true})
		if code != http.StatusConflict {
			t.Fatalf("最后启用管理员停用应 409: %d %s", code, body)
		}
		second := mkUser("second-admin", "二管", false)
		code, _ = req(http.MethodPatch, srv.URL+"/api/admin/users/"+second.ID, "sole-admin", true,
			map[string]any{"role": "admin"})
		if code != http.StatusOK {
			t.Fatalf("提升第二管理员应 200: %d", code)
		}
		code, _ = req(http.MethodPatch, srv.URL+"/api/admin/users/"+only.ID, "sole-admin", true,
			map[string]any{"role": "user"})
		if code != http.StatusOK {
			t.Fatalf("有第二名管理员后降级应 200: %d", code)
		}
		var gid string
		must(store.Pool.QueryRow(ctx, `select id from groups where name='default'`).Scan(&gid))
		code, body = req(http.MethodDelete, srv.URL+"/api/admin/groups/"+gid, "second-admin", true, nil)
		if code != http.StatusConflict {
			t.Fatalf("默认组删除应 409: %d %s", code, body)
		}
		code, _ = req(http.MethodPatch, srv.URL+"/api/admin/groups/"+gid, "second-admin", true,
			map[string]any{"name": "renamed-default"})
		if code != http.StatusConflict {
			t.Fatalf("默认组改名应 409: %d", code)
		}
	})

	t.Run("可配置设置与品牌", func(t *testing.T) {
		app.auth = NewAuth(cfg)
		must(app.LoadSettings(ctx))
		const adminSub = "settings-admin"
		su := mkUser(adminSub, "配置管理员", true)
		intoNewGroup(su.ID, 5, "user")
		mkUser("plain-user", "普通用户", false)

		code, body := req(http.MethodGet, srv.URL+"/api/admin/settings", adminSub, false, nil)
		if code != http.StatusOK {
			t.Fatalf("管理员读设置应 200: %d %s", code, body)
		}
		var got struct {
			Title        string         `json:"title"`
			OIDC         map[string]any `json:"oidc"`
			HasSecret    bool           `json:"has_secret"`
			LoginMethods []string       `json:"login_methods"`
		}
		must(json.Unmarshal(body, &got))
		if got.Title != "VPN 门户" || got.HasSecret || len(got.LoginMethods) != 0 {
			t.Fatalf("env 无 OIDC 时 seed 应禁用+默认标题: %+v", got)
		}
		if code, _ = req(http.MethodGet, srv.URL+"/api/admin/settings", "plain-user", false, nil); code != http.StatusForbidden {
			t.Fatalf("普通用户读设置应 403: %d", code)
		}

		// 非法 admin_subjects（含 --）
		code, _ = req(http.MethodPut, srv.URL+"/api/admin/settings", adminSub, true,
			map[string]any{"title": "x", "oidc": map[string]any{"enabled": false},
				"admin_subjects": []string{"a--b"}})
		if code != http.StatusUnprocessableEntity {
			t.Fatalf("含 -- 的 sub 应 422: %d", code)
		}
		// 改标题 + 合法 subjects
		code, body = req(http.MethodPut, srv.URL+"/api/admin/settings", adminSub, true,
			map[string]any{"title": "我的 VPN", "oidc": map[string]any{"enabled": false},
				"admin_subjects": []string{"pre-alice,pre-bob"}})
		if code != http.StatusOK {
			t.Fatalf("改标题应 200: %d %s", code, body)
		}
		code, body = req(http.MethodGet, srv.URL+"/api/meta", "", false, nil)
		if !strings.Contains(string(body), `"title":"我的 VPN"`) {
			t.Fatalf("meta 应带新标题: %s", body)
		}

		// OIDC：mock discovery
		var oidcSrvURL string
		oidcMux := http.NewServeMux()
		oidcMux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"issuer":%q,"authorization_endpoint":%q,"token_endpoint":%q,"jwks_uri":%q}`,
				oidcSrvURL, oidcSrvURL+"/authorize", oidcSrvURL+"/token", oidcSrvURL+"/keys")
		})
		oidcMux.HandleFunc("/keys", func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(`{"keys":[]}`))
		})
		oidcSrv := httptest.NewServer(oidcMux)
		defer oidcSrv.Close()
		oidcSrvURL = oidcSrv.URL

		code, body = req(http.MethodPut, srv.URL+"/api/admin/settings", adminSub, true,
			map[string]any{"title": "我的 VPN", "admin_subjects": []string{"pre-alice", "pre-bob"},
				"oidc": map[string]any{"enabled": true, "issuer": oidcSrv.URL,
					"client_id": "cid", "client_secret": "sec"}})
		if code != http.StatusOK {
			t.Fatalf("启用合法 OIDC 应 200: %d %s", code, body)
		}
		if !strings.Contains(string(body), `"has_secret":true`) ||
			!strings.Contains(string(body), `"client_secret":""`) {
			t.Fatalf("secret 应答内掩码且 has_secret=true: %s", body)
		}
		if !strings.Contains(string(body), `"oidc"`) {
			t.Fatalf("login_methods 应含 oidc: %s", body)
		}
		// 留空 secret 保持旧值：再 PUT 不带 secret
		code, body = req(http.MethodPut, srv.URL+"/api/admin/settings", adminSub, true,
			map[string]any{"title": "我的 VPN", "admin_subjects": []string{},
				"oidc": map[string]any{"enabled": true, "issuer": oidcSrv.URL, "client_id": "cid"}})
		if code != http.StatusOK || !strings.Contains(string(body), `"has_secret":true`) {
			t.Fatalf("secret 留空应保持旧值: %d %s", code, body)
		}
		// 模拟启动时 provider 未就绪：内存 provider 被清空但设置仍启用，
		// 登录入口应惰性重试 discovery 恢复 302，而不是持续 503 oidc_disabled
		app.auth.ApplyDisable()
		{
			loginReq, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/auth/login", nil)
			noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			}}
			resp, err := noFollow.Do(loginReq)
			must(err)
			loc := resp.Header.Get("Location")
			resp.Body.Close()
			if resp.StatusCode != http.StatusFound || !strings.HasPrefix(loc, oidcSrvURL+"/authorize") {
				t.Fatalf("login 惰性重试应恢复 302 到 authorize: %d %q", resp.StatusCode, loc)
			}
		}
		// discovery 失败 → 400 且原配置不变
		code, body = req(http.MethodPut, srv.URL+"/api/admin/settings", adminSub, true,
			map[string]any{"title": "我的 VPN", "admin_subjects": []string{},
				"oidc": map[string]any{"enabled": true, "issuer": "http://127.0.0.1:1",
					"client_id": "cid", "client_secret": "s"}})
		if code != http.StatusBadRequest || !strings.Contains(string(body), "oidc_test_failed") {
			t.Fatalf("discovery 失败应 400 oidc_test_failed: %d %s", code, body)
		}
		if _, b2 := req(http.MethodGet, srv.URL+"/api/admin/settings", adminSub, false, nil); !strings.Contains(string(b2), oidcSrv.URL) {
			t.Fatalf("测试失败后原 issuer 应保留: %s", b2)
		}
		// 禁用后 login_methods 清空
		code, body = req(http.MethodPut, srv.URL+"/api/admin/settings", adminSub, true,
			map[string]any{"title": "我的 VPN", "admin_subjects": []string{},
				"oidc": map[string]any{"enabled": false}})
		if code != http.StatusOK {
			t.Fatalf("禁用 oidc 应 200: %d %s", code, body)
		}

		// branding：raw 上传
		rawReq := func(method string, data []byte) (int, []byte) {
			r, _ := http.NewRequest(method, srv.URL+"/api/admin/branding/logo", bytes.NewReader(data))
			r.Header.Set("X-Test-Sub", adminSub)
			r.Header.Set("X-CSRF", "1")
			r.Header.Set("Content-Type", "application/octet-stream")
			resp, err := http.DefaultClient.Do(r)
			must(err)
			defer resp.Body.Close()
			b, _ := io.ReadAll(resp.Body)
			return resp.StatusCode, b
		}
		png := append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{0xAB}, 32)...)
		if code, body = rawReq(http.MethodPut, png); code != http.StatusOK {
			t.Fatalf("上传 png logo 应 200: %d %s", code, body)
		}
		code, body = req(http.MethodGet, srv.URL+"/api/branding/logo", "", false, nil)
		if code != http.StatusOK || !strings.Contains(string(body), "\x89PNG") {
			t.Fatalf("公开读取 logo 应 200+内容: %d", code)
		}
		if code, _ = rawReq(http.MethodPut, []byte("this-is-not-an-image")); code != http.StatusBadRequest {
			t.Fatalf("伪造 logo 应 400: %d", code)
		}
		if code, _ = rawReq(http.MethodDelete, nil); code != http.StatusOK {
			t.Fatalf("删 logo 应 200: %d", code)
		}
		if code, _ = req(http.MethodGet, srv.URL+"/api/branding/logo", "", false, nil); code != http.StatusNotFound {
			t.Fatalf("删后 logo 应 404: %d", code)
		}

		// 域名后缀：非法 422；改后 meta、设备 domain、GET 回显联动；不传保持旧值
		setBody := map[string]any{"title": "我的 VPN", "admin_subjects": []string{},
			"oidc": map[string]any{"enabled": false}}
		code, body = req(http.MethodPut, srv.URL+"/api/admin/settings", adminSub, true,
			map[string]any{"domain_suffix": "Bad_Suffix", "title": "x",
				"oidc": map[string]any{"enabled": false}})
		if code != http.StatusUnprocessableEntity || !strings.Contains(string(body), "domain_invalid") {
			t.Fatalf("非法后缀应 422 domain_invalid: %d %s", code, body)
		}
		code, body = req(http.MethodPut, srv.URL+"/api/admin/settings", adminSub, true,
			map[string]any{"domain_suffix": "VPN.Example.com", "title": "我的 VPN",
				"admin_subjects": []string{}, "oidc": map[string]any{"enabled": false}})
		if code != http.StatusOK || !strings.Contains(string(body), `"domain_suffix":"vpn.example.com"`) {
			t.Fatalf("合法后缀应 200 且小写归一: %d %s", code, body)
		}
		if _, body = req(http.MethodGet, srv.URL+"/api/meta", "", false, nil); !strings.Contains(string(body), `"domain_suffix":"vpn.example.com"`) {
			t.Fatalf("meta 应带新后缀: %s", body)
		}
		code, body = req(http.MethodPost, srv.URL+"/api/devices", adminSub, true,
			map[string]any{"name": "后缀联动", "label": "suffix-check"})
		wantDom := "suffix-check." + su.Shortname + ".vpn.example.com"
		if code != http.StatusCreated || !strings.Contains(string(body), `"domain":"`+wantDom+`"`) {
			t.Fatalf("新发设备 domain 应跟随新后缀与短域名: %d %s", code, body)
		}
		if _, body = req(http.MethodGet, srv.URL+"/api/devices", adminSub, false, nil); !strings.Contains(string(body), wantDom) {
			t.Fatalf("设备列表 domain 应为新后缀: %s", body)
		}
		// 不传字段 → 与旧值一致（fallback 语义）
		code, body = req(http.MethodPut, srv.URL+"/api/admin/settings", adminSub, true, setBody)
		if code != http.StatusOK || !strings.Contains(string(body), `"domain_suffix":"vpn.example.com"`) {
			t.Fatalf("不传后缀应保持旧值: %d %s", code, body)
		}
		// 统计时区：非法 422；合法回显；/api/traffic 带生效值
		code, body = req(http.MethodPut, srv.URL+"/api/admin/settings", adminSub, true,
			map[string]any{"title": "我的 VPN", "admin_subjects": []string{}, "traffic_tz": "Mars/Olympus_Mons",
				"oidc": map[string]any{"enabled": false}})
		if code != http.StatusUnprocessableEntity || !strings.Contains(string(body), "traffic_tz_invalid") {
			t.Fatalf("非法时区应 422 traffic_tz_invalid: %d %s", code, body)
		}
		code, body = req(http.MethodPut, srv.URL+"/api/admin/settings", adminSub, true,
			map[string]any{"title": "我的 VPN", "admin_subjects": []string{}, "traffic_tz": "Europe/Berlin",
				"oidc": map[string]any{"enabled": false}})
		if code != http.StatusOK || !strings.Contains(string(body), `"traffic_tz":"Europe/Berlin"`) {
			t.Fatalf("合法时区应 200 且回显: %d %s", code, body)
		}
		if _, body = req(http.MethodGet, srv.URL+"/api/traffic", adminSub, false, nil); !strings.Contains(string(body), `"tz":"Europe/Berlin"`) {
			t.Fatalf("/api/traffic 应带生效时区: %s", body)
		}
		// 空 = 跟随服务器：回显空、effective 非空
		code, body = req(http.MethodPut, srv.URL+"/api/admin/settings", adminSub, true,
			map[string]any{"title": "我的 VPN", "admin_subjects": []string{}, "traffic_tz": "",
				"oidc": map[string]any{"enabled": false}})
		if code != http.StatusOK || !strings.Contains(string(body), `"traffic_tz":""`) ||
			strings.Contains(string(body), `"traffic_tz_effective":""`) {
			t.Fatalf("空时区应回退服务器并给出 effective: %d %s", code, body)
		}
	})

	t.Run("本地用户登录与口令管理", func(t *testing.T) {
		const ladmin = "local-admin"
		mkUser(ladmin, "本地管理员", true)

		post := func(path, sub string, body any) (int, []byte) {
			return req(http.MethodPost, srv.URL+path, sub, true, body)
		}
		reqC := func(method, path, cookie string, csrf bool, body any) (int, []byte) {
			var rdr io.Reader
			if body != nil {
				b, _ := json.Marshal(body)
				rdr = bytes.NewReader(b)
			}
			r, _ := http.NewRequest(method, srv.URL+path, rdr)
			if cookie != "" {
				r.AddCookie(&http.Cookie{Name: "ovpn_sess", Value: cookie})
			}
			if csrf {
				r.Header.Set("X-CSRF", "1")
			}
			r.Header.Set("Content-Type", "application/json")
			resp, err := http.DefaultClient.Do(r)
			must(err)
			defer resp.Body.Close()
			b, _ := io.ReadAll(resp.Body)
			return resp.StatusCode, b
		}
		// 建号校验：弱口令/非法 sub → 422
		if code, _ := post("/api/admin/users", ladmin, map[string]any{
			"sub": "dev-user", "name": "x", "password": "Short1"}); code != http.StatusUnprocessableEntity {
			t.Fatalf("弱口令应 422: %d", code)
		}
		if code, _ := post("/api/admin/users", ladmin, map[string]any{
			"sub": "a--b", "name": "x", "password": "Passw0rd!"}); code != http.StatusUnprocessableEntity {
			t.Fatalf("含 -- 的用户名应 422: %d", code)
		}
		code, body := post("/api/admin/users", ladmin, map[string]any{
			"sub": "localuser1", "name": "本地账号", "password": "Passw0rd!"})
		if code != http.StatusCreated || !strings.Contains(string(body), `"has_password":true`) {
			t.Fatalf("建本地账号应 201+has_password: %d %s", code, body)
		}
		var newUserID string
		{
			var m map[string]any
			must(json.Unmarshal(body, &m))
			newUserID, _ = m["id"].(string)
		}
		if code, _ := post("/api/admin/users", ladmin, map[string]any{
			"sub": "localuser1", "name": "dup", "password": "Passw0rd!"}); code != http.StatusConflict {
			t.Fatalf("重名应 409: %d", code)
		}
		// 有口令账号后 login_methods 含 local
		if _, b := req(http.MethodGet, srv.URL+"/api/meta", "", false, nil); !strings.Contains(string(b), `"local"`) {
			t.Fatalf("meta login_methods 应含 local: %s", b)
		}

		// 本地登录（走真实会话 Cookie，不走 X-Test-Sub）
		login := func(username, pw string) (int, string) {
			b, _ := json.Marshal(map[string]string{"username": username, "password": pw})
			r, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/auth/login-local", bytes.NewReader(b))
			r.Header.Set("X-CSRF", "1")
			r.Header.Set("Content-Type", "application/json")
			resp, err := http.DefaultClient.Do(r)
			must(err)
			defer resp.Body.Close()
			io.Copy(io.Discard, resp.Body)
			var sess string
			for _, ck := range resp.Cookies() {
				if ck.Name == "ovpn_sess" {
					sess = ck.Value
				}
			}
			return resp.StatusCode, sess
		}
		cookieReq := func(method, path, cookie string) (int, []byte) {
			return reqC(method, path, cookie, false, nil)
		}
		if code, _ := login("localuser1", "NopePass1"); code != http.StatusUnauthorized {
			t.Fatalf("错口令应 401: %d", code)
		}
		if code, _ := login("no-such-user", "Passw0rd!"); code != http.StatusUnauthorized {
			t.Fatalf("不存在用户应 401（不泄漏存在性）: %d", code)
		}
		code, sess := login("localuser1", "Passw0rd!")
		if code != http.StatusOK || sess == "" {
			t.Fatalf("本地登录应 200+cookie: %d", code)
		}
		if code, b := cookieReq(http.MethodGet, "/api/me", sess); code != http.StatusOK ||
			!strings.Contains(string(b), `"has_password":true`) {
			t.Fatalf("cookie 访问 /api/me 应 200+has_password: %d %s", code, b)
		}

		// 管理员重置口令：过短 422；成功后旧口令与旧会话都失效
		if code, _ := req(http.MethodPatch, srv.URL+"/api/admin/users/"+newUserID, ladmin, true,
			map[string]any{"password": "abc"}); code != http.StatusUnprocessableEntity {
			t.Fatalf("重置口令过短应 422: %d", code)
		}
		if code, b := req(http.MethodPatch, srv.URL+"/api/admin/users/"+newUserID, ladmin, true,
			map[string]any{"password": "ResetPass7"}); code != http.StatusOK {
			t.Fatalf("重置口令应 200: %d %s", code, b)
		}
		if code, _ := cookieReq(http.MethodGet, "/api/me", sess); code != http.StatusUnauthorized {
			t.Fatalf("重置后旧会话应失效: %d", code)
		}
		if code, _ := login("localuser1", "Passw0rd!"); code != http.StatusUnauthorized {
			t.Fatalf("重置后旧口令应 401: %d", code)
		}
		code, sess2 := login("localuser1", "ResetPass7")
		if code != http.StatusOK {
			t.Fatalf("重置后新口令应可登录: %d", code)
		}

		// 自助改密：原口令错 401；成功
		chp := func(cookie string, body any) (int, []byte) {
			return reqC(http.MethodPost, "/api/account/password", cookie, true, body)
		}
		if code, _ := chp(sess2, map[string]any{"old_password": "x", "new_password": "FinalPass9"}); code != http.StatusUnauthorized {
			t.Fatalf("自助改密原口令错应 401: %d", code)
		}
		if code, b := chp(sess2, map[string]any{"old_password": "ResetPass7", "new_password": "FinalPass9"}); code != http.StatusOK {
			t.Fatalf("自助改密应 200: %d %s", code, b)
		}
		if code, _ := login("localuser1", "FinalPass9"); code != http.StatusOK {
			t.Fatalf("改密后新口令应可登录: %d", code)
		}
		// 未登录改密 401
		if code, b := reqC(http.MethodPost, "/api/account/password", "", true,
			map[string]any{"old_password": "a", "new_password": "Passw0rd!"}); code != http.StatusUnauthorized {
			t.Fatalf("未登录改密应 401: %d %s", code, b)
		}
		// 建一个有会话的无口令用户：用 X-Test-Sub 无法带 cookie，改密需 cookie——直接验证 Upsert 用户
		// （plain-user 无口令，用 admin 会话试改）
		if code, b := chp(sess2, map[string]any{"old_password": "FinalPass9", "new_password": "a"}); code != http.StatusUnprocessableEntity {
			t.Fatalf("改密新口令过短应 422: %d %s", code, b)
		}
		// 用 UpsertLogin 建的用户没有口令：其会话（此处用 admin cookie 覆盖场景）——直接建号后不登录，走 SQL 造会话
		pu := mkUser("nopw-user", "无口令", false)
		{
			tok := makeToken()
			_, err := store.Pool.Exec(ctx,
				`insert into sessions(token_hash,user_id,expires_at) values($1,$2,now()+interval '1 hour')`,
				hashToken(tok), pu.ID)
			must(err)
			if code, b := chp(tok, map[string]any{"old_password": "x", "new_password": "Passw0rd!"}); code != http.StatusBadRequest ||
				!strings.Contains(string(b), "no_local_password") {
				t.Fatalf("无口令用户改密应 400 no_local_password: %d %s", code, b)
			}
		}

		// 停用后本地登录 403
		if code, _ := req(http.MethodPatch, srv.URL+"/api/admin/users/"+newUserID, ladmin, true,
			map[string]any{"disabled": true}); code != http.StatusOK {
			t.Fatalf("停用应 200: %d", code)
		}
		if code, b := login("localuser1", "FinalPass9"); code != http.StatusForbidden {
			t.Fatalf("停用后登录应 403: %d %s", code, b)
		}
		// 审计含 user.create / user.password
		var nCreate, nPwd int
		must(store.Pool.QueryRow(ctx,
			`select count(*) from audit_logs where action='user.create'`).Scan(&nCreate))
		must(store.Pool.QueryRow(ctx,
			`select count(*) from audit_logs where action='user.password'`).Scan(&nPwd))
		if nCreate == 0 || nPwd < 2 {
			t.Fatalf("建号/口令审计缺失: create=%d password=%d", nCreate, nPwd)
		}
	})

	// 全局审计汇总独立成子用例：-run 定向跑部分用例时不被它绊倒
	t.Run("审计汇总", func(t *testing.T) {
		var nAudit int
		must(store.Pool.QueryRow(ctx,
			`select count(*) from audit_logs where action in
			('device.issue','device.renew','device.revoke','device.download','device.delete')`).Scan(&nAudit))
		if nAudit < 12 {
			t.Fatalf("审计条目过少: %d", nAudit)
		}
		var logins int
		must(store.Pool.QueryRow(ctx, `select count(*) from audit_logs where action='user.login'`).Scan(&logins))
		if logins == 0 {
			t.Fatal("登录审计缺失")
		}
	})
}

// ---------- helpers ----------

func must(vs ...any) {
	if vs[len(vs)-1] != nil {
		panic(vs[len(vs)-1])
	}
}

// forceDue 把未到期退避任务置为立即可跑（模拟定时器到期）
func forceDue(ctx context.Context, s *Store) {
	must(s.Pool.Exec(ctx, `update sync_jobs set next_try=now() where state <> 'done'`))
}

func randSuffix() string {
	b := make([]byte, 3)
	rand.Read(b)
	return fmt.Sprintf("%x", b)
}

// waitFile 等待文件出现（hook 进入阻塞的握手信号）
func waitFile(path string, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	panic("等待文件超时: " + path)
}

func statModTime(path string) time.Time {
	fi, err := os.Stat(path)
	must(err)
	return fi.ModTime()
}

func testCA(t *testing.T, dir string) *pki.CA {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	must(err)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(99), Subject: pkix.Name{CommonName: "it-ca"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(72 * time.Hour),
		IsCA: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	must(err)
	os.WriteFile(dir+"/ca.crt", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644)
	os.WriteFile(dir+"/ca.key", pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(key)}), 0o600)
	ca, err := pki.LoadCA(dir+"/ca.crt", dir+"/ca.key")
	must(err)
	return ca
}

func readFile(p string) string {
	b, _ := os.ReadFile(p)
	return string(b)
}

func mustBytes(p *Store, ctx context.Context, q string, args ...any) []byte {
	var s string
	must(p.Pool.QueryRow(ctx, q, args...).Scan(&s))
	return []byte(s)
}

func readCRL(t *testing.T, path string) *x509.RevocationList {
	t.Helper()
	b, err := os.ReadFile(path)
	must(err)
	lst, err := pki.ParseCRLPEM(string(b))
	must(err)
	return lst
}

func crlHas(lst *x509.RevocationList, serialHex string) bool {
	n, ok := new(big.Int).SetString(serialHex, 16)
	if !ok {
		return false
	}
	for _, e := range lst.RevokedCertificateEntries {
		if e.SerialNumber.Cmp(n) == 0 {
			return true
		}
	}
	return false
}

// injectUser 测试用：按 X-Test-Sub 注入登录上下文（替代 OIDC 中间件）。
func injectUser(store *Store, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sub := r.Header.Get("X-Test-Sub")
		if sub != "" {
			u, err := store.UserBySub(r.Context(), sub)
			if err == nil {
				g, err := store.Group(r.Context(), u.GroupID)
				if err == nil {
					r = r.WithContext(ctxWithUser(r.Context(), u, g))
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

func req(method, url, sub string, csrf bool, body any) (int, []byte) {
	var rdr io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rdr = bytes.NewReader(b)
	}
	httpReq, _ := http.NewRequest(method, url, rdr)
	if sub != "" {
		httpReq.Header.Set("X-Test-Sub", sub)
	}
	if csrf {
		httpReq.Header.Set("X-CSRF", "1")
	}
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(httpReq)
	must(err)
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func getUser(t *testing.T, srv *httptest.Server, sub, path string) []map[string]any {
	t.Helper()
	code, body := req(http.MethodGet, srv.URL+path, sub, false, nil)
	if code != 200 {
		t.Fatalf("GET %s (%s) -> %d: %s", path, sub, code, body)
	}
	var out struct {
		Items []map[string]any `json:"items"`
	}
	must(json.Unmarshal(body, &out))
	return out.Items
}
