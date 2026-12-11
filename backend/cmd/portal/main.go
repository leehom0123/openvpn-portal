package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata" // 容器内无系统 zoneinfo 时仍可解析 IANA 时区名（统计时区设置）

	"github.com/leehom0123/openvpn-portal/backend"
	"github.com/leehom0123/openvpn-portal/backend/internal/app"
	"github.com/leehom0123/openvpn-portal/backend/internal/pki"
	"github.com/leehom0123/openvpn-portal/backend/internal/status"
	"github.com/leehom0123/openvpn-portal/backend/web"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "import-crl" {
		runImportCRL(os.Args[2:])
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "export-revoked" {
		runExportRevoked()
		return
	}
	logger := log.New(log.Writer(), "[ovpn-portal] ", log.LstdFlags|log.Lmsgprefix)
	cfg, err := app.LoadConfig()
	if err != nil {
		logger.Fatalf("配置错误: %v", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	store, err := app.NewStore(ctx, cfg.DBURL)
	if err != nil {
		logger.Fatalf("连接数据库失败: %v", err)
	}
	defer store.Pool.Close()
	if err := store.Migrate(ctx, mustSubFS(logger, backend.MigrationsFS, "migrations")); err != nil {
		logger.Fatalf("迁移失败: %v", err)
	}
	ca, err := pki.LoadCA(cfg.CAFile, cfg.CAKey)
	if err != nil {
		logger.Fatalf("加载 CA 失败: %v", err)
	}
	auth := app.NewAuth(cfg)
	st := status.NewReader(cfg.StatusFile, 30*time.Second)
	st.Refresh()
	ap, err := app.NewApp(cfg, store, ca, auth, st, logger)
	if err != nil {
		logger.Fatalf("初始化失败: %v", err)
	}
	if err := ap.LoadSettings(ctx); err != nil {
		logger.Fatalf("加载设置失败: %v", err)
	}
	if err := ap.RebuildCRL(ctx); err != nil {
		logger.Fatalf("初始 CRL 生成失败: %v", err)
	}
	if err := ap.ResyncAll(ctx); err != nil {
		logger.Printf("启动同步对账失败（稍后由定时器重试）: %v", err)
	}
	staticFS := mustSubFS(logger, web.DistFS, "dist")

	go loop(ctx, 10*time.Second, func(ctx context.Context) {
		st.Refresh()
		ap.ObserveTraffic(ctx) // 相邻快照差值 → 分钟增量（内部自行去重/容错）
	})
	go func() {
		// 启动 5 分钟后先清一次（覆盖频繁重启导致 ticker 永不触发的场景），此后每 24h
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Minute):
		}
		for {
			if err := ap.PruneTraffic(ctx); err != nil {
				logger.Printf("流量历史清理失败: %v", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(24 * time.Hour):
			}
		}
	}()
	go loop(ctx, 30*time.Second, func(ctx context.Context) { ap.RunSyncOnce(ctx) })
	go loop(ctx, 30*time.Minute, func(ctx context.Context) {
		if err := ap.RebuildCRL(ctx); err != nil {
			logger.Printf("CRL 定时重建失败: %v", err)
		}
	})
	go loop(ctx, 10*time.Minute, func(ctx context.Context) {
		n, err := ap.SweepExpired(ctx)
		if err != nil {
			logger.Printf("过期状态清扫失败: %v", err)
		} else if n > 0 {
			logger.Printf("已标记 %d 台设备为过期", n)
		}
	})
	go loop(ctx, time.Hour, func(ctx context.Context) {
		_, _ = store.Pool.Exec(ctx, `delete from sessions where expires_at < now()`)
	})
	go loop(ctx, time.Minute, func(ctx context.Context) {
		_, _ = store.Pool.Exec(ctx,
			`delete from download_tokens where used_at is not null or expires_at < now()`)
	})

	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           ap.Routes(staticFS),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		logger.Printf("监听 %s，公开地址 %s", cfg.Listen, cfg.PublicURL)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Fatalf("HTTP 服务退出: %v", err)
		}
	}()
	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
}

// runExportRevoked 子命令：输出门户产生的吊销记录（index.txt R 行格式，stdout）。
// 用于回滚：crl-verify 指回 EasyRSA 前把切换后新增的吊销并回 index.txt 再 gencrl。
func runExportRevoked() {
	logger := log.New(log.Writer(), "[ovpn-portal export-revoked] ", log.LstdFlags|log.Lmsgprefix)
	cfg, err := app.LoadConfig()
	if err != nil {
		logger.Fatalf("配置错误: %v", err)
	}
	ctx := context.Background()
	store, err := app.NewStore(ctx, cfg.DBURL)
	if err != nil {
		logger.Fatalf("连接数据库失败: %v", err)
	}
	defer store.Pool.Close()
	if err := store.Migrate(ctx, mustSubFS(logger, backend.MigrationsFS, "migrations")); err != nil {
		logger.Fatalf("迁移失败: %v", err)
	}
	ca, err := pki.LoadCA(cfg.CAFile, cfg.CAKey)
	if err != nil {
		logger.Fatalf("加载 CA 失败: %v", err)
	}
	ap, err := app.NewApp(cfg, store, ca, nil, status.NewReader(cfg.StatusFile, 30*time.Second), logger)
	if err != nil {
		logger.Fatalf("初始化失败: %v", err)
	}
	out, err := ap.ExportRevokedIndex(ctx)
	if err != nil {
		logger.Fatalf("导出失败: %v", err)
	}
	os.Stdout.WriteString(out)
}

func mustSubFS(logger *log.Logger, fsys fs.FS, dir string) fs.FS {
	sub, err := fs.Sub(fsys, dir)
	if err != nil {
		logger.Fatalf("内嵌目录 %s 缺失: %v", dir, err)
	}
	return sub
}

func loop(ctx context.Context, every time.Duration, fn func(context.Context)) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			fn(ctx)
		}
	}
}

// runImportCRL 子命令：把既有 EasyRSA/openssl ca 的 CRL 并入门户序列库。
// 用法：ovpn-portal import-crl --crl /path/crl.pem [--index /path/index.txt] [--cn-out /path/cn-list.txt]
// 只写门户自己的 CRL 输出（PKI_CRL），不触碰服务端现有 crl-verify 指向；切换属运维动作。
func runImportCRL(args []string) {
	fs := flag.NewFlagSet("import-crl", flag.ExitOnError)
	crlPath := fs.String("crl", "", "既有 CRL PEM 文件（必填）")
	indexPath := fs.String("index", "", "可选：openssl ca index.txt，补齐到期时间与导出有效 CN")
	cnOut := fs.String("cn-out", "", "可选：把 index.txt 中仍有效的通用名写入该文件")
	_ = fs.Parse(args)
	if *crlPath == "" {
		log.Fatal("缺少 --crl")
	}
	logger := log.New(log.Writer(), "[ovpn-portal import-crl] ", log.LstdFlags|log.Lmsgprefix)
	cfg, err := app.LoadConfig()
	if err != nil {
		logger.Fatalf("配置错误: %v", err)
	}
	ctx := context.Background()
	store, err := app.NewStore(ctx, cfg.DBURL)
	if err != nil {
		logger.Fatalf("连接数据库失败: %v", err)
	}
	defer store.Pool.Close()
	if err := store.Migrate(ctx, mustSubFS(logger, backend.MigrationsFS, "migrations")); err != nil {
		logger.Fatalf("迁移失败: %v", err)
	}
	ca, err := pki.LoadCA(cfg.CAFile, cfg.CAKey)
	if err != nil {
		logger.Fatalf("加载 CA 失败: %v", err)
	}
	st := status.NewReader(cfg.StatusFile, 30*time.Second)
	ap, err := app.NewApp(cfg, store, ca, nil, st, logger)
	if err != nil {
		logger.Fatalf("初始化失败: %v", err)
	}
	crlPEM, err := os.ReadFile(*crlPath)
	if err != nil {
		logger.Fatalf("读 CRL: %v", err)
	}
	indexTxt := ""
	if *indexPath != "" {
		b, err := os.ReadFile(*indexPath)
		if err != nil {
			logger.Fatalf("读 index.txt: %v", err)
		}
		indexTxt = string(b)
	}
	sum, err := ap.ImportCRL(ctx, string(crlPEM), indexTxt, "cli")
	if err != nil {
		logger.Fatalf("导入失败: %v", err)
	}
	b, _ := json.Marshal(sum)
	fmt.Println(string(b))
	if *cnOut != "" {
		cns, err := app.LegacyCNList(indexTxt)
		if err != nil {
			logger.Fatalf("生成 CN 名单: %v", err)
		}
		if err := os.WriteFile(*cnOut, []byte(strings.Join(cns, "\n")+"\n"), 0o644); err != nil {
			logger.Fatalf("写 %s: %v", *cnOut, err)
		}
		fmt.Printf("有效存量通用名 %d 条已写入 %s\n", len(cns), *cnOut)
	}
}
