// SCNet2API 把本机 SCNet（超算互联网）客户端「计算服务」的模型能力，
// 逆向复刻成一个 OpenAI / Anthropic 双协议兼容的 Go 网关。
//
// 复用桌面端已登录的会话（accessToken）自动换取模型 API Key，无需另申请密钥；
// 纯 Go 标准库实现，零外部依赖。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"scnet2api/internal/envfile"
	"scnet2api/internal/scnet"
	"scnet2api/internal/server"
	"scnet2api/internal/store"
)

// version 由构建时注入：-ldflags "-X main.version=1.0.0"
var version = "dev"

func main() {
	// 必须先于任何环境变量读取：flag 默认值直读进程环境。
	envfile.Load()

	var (
		host       = flag.String("host", envOr("SCNET2API_HOST", "127.0.0.1"), "监听地址")
		port       = flag.Int("port", envInt("SCNET2API_PORT", 10088), "监听端口")
		dataPath   = flag.String("data", envOr("SCNET2API_DATA_PATH", ""), "状态文件路径（默认在用户配置目录）")
		clientDir  = flag.String("client-dir", envOr("SCNET2API_CLIENT_DIR", ""), "桌面端数据目录（留空自动探测）")
		importOnly = flag.Bool("import", false, "仅执行一次桌面端登录态导入并完成取 Key 后退出")
		noImport   = flag.Bool("no-import", false, "启动时不自动导入桌面端登录态")
		adminPw    = flag.String("admin-password", envOr("SCNET2API_ADMIN_PASSWORD", ""), "管理密码（非空时覆盖状态文件中的设置）")
		allowOpen  = flag.Bool("allow-insecure", envBool("SCNET2API_ALLOW_INSECURE", false), "允许非回环监听但不设管理密码（不安全）")
		seal       = flag.Bool("seal", false, "把状态文件立即重写为密文后退出（需 "+store.EnvMasterKey+"）")
		sealYes    = flag.Bool("yes", false, "配合 -seal：确认执行不可逆的封存")
		healthchk  = flag.Bool("healthcheck", false, "探测本机 /healthz 存活后退出（供 Docker HEALTHCHECK 使用）")
		showVer    = flag.Bool("version", false, "打印版本后退出")
	)
	flag.Parse()

	if *showVer {
		fmt.Println("sc-max-api", version)
		return
	}
	// 健康检查必须在 store.Open 与自动导入之前退出，避免探测子进程触碰状态文件。
	if *healthchk {
		os.Exit(runHealthcheck(*port))
	}

	if *dataPath == "" {
		*dataPath = store.DefaultDataPath()
	}

	st, err := store.Open(*dataPath)
	if err != nil {
		fatal("打开状态文件失败: %v", err)
	}
	log.Printf("状态文件: %s", st.Path())
	if st.MasterKeySet() {
		log.Printf("状态文件加密: 已启用（AES-256-GCM，密钥指纹 %s，来自 %s）", st.MasterKeyFingerprint(), store.EnvMasterKey)
		if !st.Encrypted() {
			log.Printf("  磁盘上仍是明文：首次保存会自动重写；也可执行 -seal 立即封存。")
		}
	} else {
		log.Printf("⚠ 状态文件未加密：上游会话 / API Key 以明文落盘。")
		log.Printf("  把 %s=$(openssl rand -hex 32) 写进 .env 后重启即可。", store.EnvMasterKey)
	}

	if *seal {
		runSeal(st, *sealYes)
		return
	}

	// 命令行 / 环境变量优先级高于状态文件；设置后立即落盘。
	if *adminPw != "" {
		st.UpdateSettings(func(s *store.Settings) { s.AdminPassword = *adminPw })
		if err := st.Save(); err != nil {
			log.Printf("保存管理密码失败: %v", err)
		} else {
			log.Printf("已启用管理密码（来自命令行 / SCNET2API_ADMIN_PASSWORD）")
		}
	}

	srv := server.New(st)
	srv.Version = version
	srv.ClientDir = *clientDir
	loopback := isLoopbackHost(*host)
	srv.LoopbackOnly = loopback
	srv.AllowInsecure = *allowOpen

	if disableAuto := strings.TrimSpace(os.Getenv("SCNET_AUTO_CHECKIN")); disableAuto != "" {
		enabled := envBool("SCNET_AUTO_CHECKIN", true)
		st.UpdateSettings(func(s *store.Settings) { s.DisableAutoCheckin = !enabled })
		_ = st.Save()
	}
	if strings.TrimSpace(os.Getenv("SCNET_ENFORCE_ONLY_FREE")) != "" {
		enforce := envBool("SCNET_ENFORCE_ONLY_FREE", false)
		st.UpdateSettings(func(s *store.Settings) { s.EnforceOnlyFree = enforce })
		_ = st.Save()
	}

	if !*noImport {
		autoImport(srv, *clientDir)
	}
	if token := strings.TrimSpace(os.Getenv("SCNET_DESKTOP_TOKEN")); token != "" {
		acct := &scnet.Account{
			ID: scnet.NewID("acct"), Name: "env-" + scnet.ShortHash(token), Source: "env",
			DesktopToken: token, Enabled: true, Status: "unknown",
		}
		isNew := st.UpsertAccount(acct)
		_ = st.Save()
		if isNew {
			log.Printf("已从 SCNET_DESKTOP_TOKEN 添加账号 %s", acct.Name)
		}
	}
	if user := strings.TrimSpace(os.Getenv("SCNET_USERNAME")); user != "" {
		if pw := strings.TrimSpace(os.Getenv("SCNET_PASSWORD")); pw != "" {
			acct := &scnet.Account{
				ID: scnet.NewID("acct"), Name: "env-" + user, Source: "env",
				Username: user, Password: pw, Enabled: true, Status: "unknown",
			}
			isNew := st.UpsertAccount(acct)
			_ = st.Save()
			if isNew {
				log.Printf("已从 SCNET_USERNAME / SCNET_PASSWORD 添加账号 %s", acct.Name)
			}
		}
	}
	if seed := strings.TrimSpace(os.Getenv("SCNET2API_API_KEY")); seed != "" {
		if st.ImportKey(seed, "env") {
			_ = st.Save()
			log.Printf("已从 SCNET2API_API_KEY 导入网关密钥")
		}
	}

	warnPasswordStorage(st)

	if *importOnly {
		// 一次性导入模式：同步跑完即退，保持原行为。
		ensureAccounts(context.Background(), srv)
		runImport(srv)
		return
	}

	// 非回环监听意味着网关已接入局域网 / 容器网络：管理面必须有密码。
	// 若此时尚未创建任何网关密钥，仍允许容器完成冷启动以便管理员进入控制台配号和签发密钥；
	// 数据面 /v1/* 在 LoopbackOnly=false 且无有效密钥时由 withAuth 对所有来源严格返回 503 setup_required。
	if !loopback {
		if !*allowOpen {
			if st.Settings().AdminPassword == "" {
				fatal("拒绝在 %s 上无管理密码启动：请设置 SCNET2API_ADMIN_PASSWORD 或 -admin-password，或显式 -allow-insecure", *host)
			}
			if !st.HasKeys() {
				log.Printf("ℹ 当前尚未签发网关 API 密钥：/v1/* 数据面已锁定（返回 503 setup_required），请登录控制台签发密钥或配置 SCNET2API_API_KEY")
			}
		} else {
			log.Printf("⚠ -allow-insecure：管理面 / 数据面可能无鉴权暴露在 %s", *host)
		}
	}

	addr := net.JoinHostPort(*host, fmt.Sprint(*port))
	httpSrv := &http.Server{
		Addr:              addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 20 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	// 先完成端口绑定再宣告启动：否则端口被占用时会先打印“已启动”，
	// 紧接着崩溃退出，双击启动时窗口一闪而过，用户看不到任何原因。
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		hint := ""
		if c, derr := net.DialTimeout("tcp", addr, 500*time.Millisecond); derr == nil {
			_ = c.Close()
			hint = fmt.Sprintf("\n%s 上已有服务在监听：很可能已经启动过一个实例，直接打开 http://%s/ 即可。", addr, addr)
		}
		fatal("监听 %s 失败: %v%s\n若该端口被别的程序占用，可用 -port 换一个端口。", addr, err, hint)
	}
	log.Printf("sc-max-api %s 已启动: http://%s/", version, addr)

	bgCtx, bgCancel := context.WithCancel(context.Background())
	var bgWG sync.WaitGroup

	// 账号准备、每日福利签到与模型目录刷新放到端口绑定之后异步执行。
	bgWG.Add(1)
	go func() {
		defer bgWG.Done()
		ensureAccounts(bgCtx, srv)
		autoCheckinAll(bgCtx, srv)
		refreshModels(bgCtx, srv)
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)

	bgWG.Add(1)
	go func() {
		defer bgWG.Done()
		background(bgCtx, srv, st)
	}()
	go func() {
		if err := httpSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			fatal("HTTP 服务失败: %v", err)
		}
	}()

	<-stop
	log.Printf("正在关闭…")
	bgCancel()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(ctx)

	waitDone := make(chan struct{})
	go func() {
		bgWG.Wait()
		close(waitDone)
	}()
	select {
	case <-waitDone:
	case <-time.After(5 * time.Second):
		log.Printf("等待后台任务收尾超时，继续保存退出")
	}
	if err := st.Save(); err != nil {
		log.Printf("退出保存状态文件失败: %v", err)
	}
	log.Printf("已退出")
}

// runHealthcheck 以短超时探测本机 /healthz，供容器 HEALTHCHECK 使用（零外部 curl/wget 依赖）。
func runHealthcheck(port int) int {
	client := &http.Client{Timeout: 3 * time.Second}
	u := fmt.Sprintf("http://127.0.0.1:%d/healthz", port)
	resp, err := client.Get(u)
	if err != nil {
		fmt.Fprintf(os.Stderr, "healthcheck failed: %v\n", err)
		return 1
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintf(os.Stderr, "healthcheck unexpected status: %d\n", resp.StatusCode)
		return 1
	}
	return 0
}

// autoImport 从桌面端 config.json 导入登录态。
func autoImport(srv *server.Server, dir string) {
	added, err := srv.ImportDesktop(dir)
	if err != nil {
		log.Printf("未导入桌面端登录态: %v", err)
		return
	}
	if len(added) == 0 {
		return
	}
	log.Printf("已导入桌面端账号 %d 个", len(added))
}

// ensureAccounts 在启动时补齐会话与模型 Key（并发受限）。
func ensureAccounts(parent context.Context, srv *server.Server) {
	accounts := srv.Store.Accounts()
	if len(accounts) == 0 {
		log.Printf("⚠ 当前没有账号：请在控制台「添加账号」登录，或通过 SCNET_USERNAME / SCNET_PASSWORD 注入")
		return
	}
	sem := make(chan struct{}, 2)
	var wg sync.WaitGroup
	for _, a := range accounts {
		if !a.Enabled || parent.Err() != nil {
			continue
		}
		sem <- struct{}{}
		wg.Add(1)
		hasCred := a.APIKey != nil && a.APIKey.APIKey != ""
		canRenew := strings.TrimSpace(a.DesktopToken) != "" ||
			(strings.TrimSpace(a.Username) != "" && a.Password != "")
		go func(id, name string, hasCred, canRenew bool) {
			defer wg.Done()
			defer func() { <-sem }()
			ctx, cancel := context.WithTimeout(parent, 90*time.Second)
			defer cancel()
			if hasCred {
				if canRenew {
					if _, err := srv.EnsureSession(ctx, id, false); err != nil && parent.Err() == nil {
						log.Printf("账号 %s 会话续期失败: %v", name, err)
					}
				}
				srv.ProbeAccountAsync(id)
				return
			}
			if err := srv.PrepareAccount(ctx, id); err != nil {
				if parent.Err() == nil {
					log.Printf("账号 %s 准备失败: %v", name, err)
				}
				return
			}
			log.Printf("账号 %s 已就绪", name)
		}(a.ID, firstNonEmpty(a.Name, a.UserName, a.ID), hasCred, canRenew)
	}
	wg.Wait()
}

// autoCheckinAll 为所有启用且当日尚未完成签到的账号自动领取每日 3000 万 Token 福利。
func autoCheckinAll(parent context.Context, srv *server.Server) {
	if srv.Store.Settings().DisableAutoCheckin || parent.Err() != nil {
		return
	}
	now := time.Now()
	for _, a := range srv.Store.Accounts() {
		if parent.Err() != nil {
			return
		}
		if !server.NeedsAutoCheckin(a, now) {
			continue
		}
		ctx, cancel := context.WithTimeout(parent, 60*time.Second)
		st, err := srv.CheckinAccount(ctx, a.ID, false)
		cancel()
		name := firstNonEmpty(a.Name, a.UserName, a.ID)
		if err != nil {
			if parent.Err() == nil {
				log.Printf("账号 %s 自动签到失败（将在下一周期重试）: %v", name, err)
			}
			continue
		}
		if st != nil && st.ClaimedCount > 0 {
			log.Printf("账号 %s 每日福利签到成功: %s", name, st.Message)
		}
	}
}

// warnPasswordStorage 提醒：保存了账号密码但状态文件未加密。
func warnPasswordStorage(st *store.Store) {
	n := 0
	for _, a := range st.Accounts() {
		if a.Password != "" {
			n++
		}
	}
	if n > 0 && !st.MasterKeySet() {
		log.Printf("⚠ %d 个账号保存了登录密码，但状态文件未加密（明文落盘）", n)
		log.Printf("  建议设置 %s 后执行 -seal -yes；否则请改用 desktopToken 登录。", store.EnvMasterKey)
	}
}

// runImport 完成一次导入 + 取 Key，然后退出（-import）。
func runImport(srv *server.Server) {
	accounts := srv.Store.Accounts()
	if len(accounts) == 0 {
		fatal("没有可导入的账号：请先在桌面端登录，或用 -client-dir 指定数据目录")
	}
	ok := 0
	for _, a := range accounts {
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		err := srv.PrepareAccount(ctx, a.ID)
		cancel()
		if err != nil {
			log.Printf("账号 %s: %v", a.Name, err)
			continue
		}
		ok++
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if models, err := srv.RefreshModels(ctx); err != nil {
		log.Printf("模型目录刷新失败: %v", err)
	} else {
		log.Printf("模型目录已更新：%d 个模型，默认 %s", len(models), srv.Store.DefaultModel())
	}
	log.Printf("导入完成：%d/%d 个账号可用", ok, len(accounts))
}

// refreshModels 从上游拉取模型目录（失败时保留缓存）。
func refreshModels(parent context.Context, srv *server.Server) {
	if parent.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(parent, 45*time.Second)
	defer cancel()
	models, err := srv.RefreshModels(ctx)
	if err != nil {
		if parent.Err() == nil {
			log.Printf("模型目录刷新失败（沿用缓存 %d 个）: %v", len(srv.Store.Models()), err)
		}
		return
	}
	log.Printf("模型目录已更新：%d 个模型，默认 %s", len(models), srv.Store.DefaultModel())
}

// background 启动会话保活、每日福利补签、余额/免费额度探测与周期落盘。
func background(parent context.Context, srv *server.Server, st *store.Store) {
	sessionTick := time.NewTicker(10 * time.Minute)
	defer sessionTick.Stop()

	probeMinutes := st.Settings().ProbeMinutes
	probeTick := time.NewTicker(time.Duration(maxInt(probeMinutes, 60)) * time.Minute)
	defer probeTick.Stop()

	for {
		select {
		case <-parent.Done():
			return
		case <-sessionTick.C:
			settings := st.Settings()
			if settings.SessionMinutes > 0 {
				// 周期不超过 15 分钟，兼顾 JWT 30 分钟有效期与跨日自动签到响应速度。
				interval := settings.SessionMinutes
				if interval > 15 && !settings.DisableAutoCheckin {
					interval = 15
				}
				sessionTick.Reset(time.Duration(interval) * time.Minute)
			}
			ctx, cancel := context.WithTimeout(parent, 5*time.Minute)
			for _, a := range st.Accounts() {
				if parent.Err() != nil {
					break
				}
				canRenew := strings.TrimSpace(a.DesktopToken) != "" ||
					(strings.TrimSpace(a.Username) != "" && a.Password != "")
				if !a.Enabled || !canRenew {
					continue
				}
				if _, err := srv.EnsureSession(ctx, a.ID, false); err != nil && parent.Err() == nil {
					log.Printf("会话续期失败 %s: %v", a.Name, err)
				}
			}
			autoCheckinAll(ctx, srv)
			cancel()
			if err := st.Save(); err != nil {
				log.Printf("后台保存状态失败: %v", err)
			}
		case <-probeTick.C:
			settings := st.Settings()
			if settings.ProbeMinutes > 0 {
				probeTick.Reset(time.Duration(settings.ProbeMinutes) * time.Minute)
				for _, a := range st.Accounts() {
					if a.Enabled {
						srv.ProbeAccountAsync(a.ID)
					}
				}
			}
		}
	}
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// runSeal 把状态文件立即重写为密文。
func runSeal(st *store.Store, yes bool) {
	if !st.MasterKeySet() {
		fatal("未设置 %s：请先生成 32 字节主密钥", store.EnvMasterKey)
	}
	if !yes {
		fatal("-seal 会不可逆地加密状态文件；确认后加 -yes 执行")
	}
	if err := st.Seal(); err != nil {
		fatal("封存失败: %v", err)
	}
	log.Printf("已封存为密文：%s（密钥指纹 %s）", st.Path(), st.MasterKeyFingerprint())
}

// --- 小工具 ---

// fatal 输出启动期致命错误后退出。
//
// 双击 exe 时 Windows 会新建一个只有本进程的控制台，进程一退出窗口就消失，
// 错误根本看不清；所以这种情况先停住等回车，而从终端启动时（控制台里还有别的进程）
// 不阻塞，脚本与 CI 照旧直接失败退出。
func fatal(format string, args ...any) {
	log.Printf(format, args...)
	holdConsole()
	os.Exit(1)
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envInt(key string, fallback int) int {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	var n int
	if _, err := fmt.Sscanf(raw, "%d", &n); err != nil {
		return fallback
	}
	return n
}

func envBool(key string, fallback bool) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	}
	return fallback
}

func isLoopbackHost(host string) bool {
	host = strings.TrimSpace(host)
	if host == "" || host == "localhost" {
		return true
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// defaultDataPath 保持与 store.DefaultDataPath 一致（便于 -h 展示）。
var _ = filepath.Join
