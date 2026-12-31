// Command probe 是 SCNet 4.5.1 上游的离线诊断工具。
//
// 用法：
//
//	go run ./cmd/probe -usage                 # 登录 + 免费额度 + 余额 + 模型目录
//	go run ./cmd/probe -checkin               # 执行一次每日福利签到并打印免费额度
//	go run ./cmd/probe -prompt "hello"        # 真实调用一次
//	go run ./cmd/probe -prompt "hi" -stream   # 流式调用
//	go run ./cmd/probe -user <u> -pass <p>    # 用账号密码直接验证无头登录
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"scnet2api/internal/scnet"
)

func main() {
	var (
		dir     = flag.String("dir", "", "scnet-client 数据目录（默认自动探测，支持 4.5.1 local: 密文）")
		token   = flag.String("token", "", "desktopToken（覆盖 config.json）")
		user    = flag.String("user", "", "SCNet 登录账号（配合 -pass 测试无头密码登录）")
		pass    = flag.String("pass", "", "SCNet 登录密码")
		key     = flag.String("key", "", "模型 API Key（跳过登录与创建）")
		checkin = flag.Bool("checkin", false, "执行一次每日 3000w Token 福利签到检测")
		prompt  = flag.String("prompt", "", "发送一条真实对话（留空只做只读诊断）")
		model   = flag.String("model", scnet.DefaultModel, "模型 ID")
		proto   = flag.String("proto", "chat", "协议：chat / responses / anthropic")
		stream  = flag.Bool("stream", false, "流式输出")
		search  = flag.String("search", "", "调用一次联网搜索")
		usage   = flag.Bool("usage", false, "只读诊断：登录 + 免费额度 + 余额 + 模型目录（默认行为）")
	)
	_ = *usage
	flag.Parse()

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	client := scnet.NewClient()

	cred := &scnet.Credential{
		APIKey:           strings.TrimSpace(*key),
		BaseURL:          scnet.LLMBase,
		AnthropicBaseURL: scnet.AnthropicBase,
	}
	var sess *scnet.Session

	if cred.APIKey == "" {
		var err error
		switch {
		case strings.TrimSpace(*user) != "" && *pass != "":
			sess, err = client.LoginPassword(ctx, *user, *pass)
			if err != nil {
				fatalf("账号密码登录失败: %v", err)
			}
		case strings.TrimSpace(*token) != "":
			sess, err = client.LoginToken(ctx, *token)
			if err != nil {
				fatalf("desktopToken 登录失败: %v", err)
			}
		default:
			acct, path, lerr := loadDesktopAccount(*dir)
			if lerr != nil {
				fatalf("读取桌面端登录态失败: %v", lerr)
			}
			fmt.Printf("桌面端配置: %s\n账号: %s (%s)\n", path, acct.UserName, acct.UserID)
			if acct.DesktopToken != "" {
				sess, err = client.LoginToken(ctx, acct.DesktopToken)
			} else {
				sess, err = client.LoginPassword(ctx, acct.AutoUsername, acct.AutoPassword)
			}
			if err != nil {
				fatalf("登录失败: %v", err)
			}
		}
		fmt.Printf("登录成功: %s (%s)\n", sess.UserName, sess.UserID)

		if *checkin {
			st, cerr := client.ClaimActivities(ctx, sess, false)
			if cerr != nil {
				fmt.Printf("每日签到失败: %v\n", cerr)
			} else {
				fmt.Printf("每日签到 [%s]: %s（新领 %d，已领 %d）\n", st.Status, st.Message, st.ClaimedCount, st.AlreadyCount)
			}
		}

		probe, err := client.ProbeAccount(ctx, sess)
		if err != nil {
			fmt.Printf("账号探测失败: %v\n", err)
		} else {
			printProbe(probe)
		}
		cred2, err := client.EnsureCredential(ctx, sess)
		if err != nil {
			fatalf("获取模型 Key 失败: %v", err)
		}
		cred = cred2
	}
	fmt.Printf("模型 Key: %s（来源 %s）\n", scnet.Mask(cred.APIKey), cred.Source)
	fmt.Printf("BaseURL: %s\nAnthropic: %s\n", cred.BaseURL, cred.AnthropicBaseURL)

	models, err := client.ListRemoteModels(ctx, cred)
	if err != nil {
		fmt.Printf("模型网关验活失败: %v\n", err)
	} else {
		fmt.Printf("模型网关可用：%d 个模型\n", len(models))
	}

	if *search != "" {
		searchKey, err := client.EnsureSearchKey(ctx, sess, "")
		if err != nil {
			fatalf("获取联网搜索 Key 失败: %v", err)
		}
		res, err := client.Search(ctx, searchKey, scnet.SearchRequest{Query: *search, Count: 5, Summary: true})
		if err != nil {
			fatalf("联网搜索失败: %v", err)
		}
		fmt.Printf("联网搜索：%d 条结果\n", len(res.Items))
		for _, it := range res.Items {
			fmt.Printf("- %s\n  %s\n", it.Title, it.URL)
		}
	}

	if *prompt == "" {
		return
	}

	body := map[string]any{"model": *model, "stream": *stream}
	switch strings.ToLower(*proto) {
	case "anthropic":
		body["max_tokens"] = 512
		body["messages"] = []map[string]any{{"role": "user", "content": *prompt}}
	case "responses":
		body["input"] = *prompt
	default:
		body["messages"] = []map[string]any{{"role": "user", "content": *prompt}}
	}
	raw, _ := json.Marshal(body)

	var resp *io.ReadCloser
	switch strings.ToLower(*proto) {
	case "anthropic":
		r, err := client.Messages(ctx, cred, raw, nil)
		if err != nil {
			fatalf("调用失败: %v", err)
		}
		resp = &r.Body
	case "responses":
		r, err := client.Responses(ctx, cred, raw, nil)
		if err != nil {
			fatalf("调用失败: %v", err)
		}
		resp = &r.Body
	default:
		r, err := client.Chat(ctx, cred, raw, nil)
		if err != nil {
			fatalf("调用失败: %v", err)
		}
		resp = &r.Body
	}
	defer (*resp).Close()

	if *stream {
		sc := bufio.NewScanner(*resp)
		sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
		for sc.Scan() {
			fmt.Println(sc.Text())
		}
		if err := sc.Err(); err != nil {
			fatalf("读取流失败: %v", err)
		}
		return
	}
	out, _ := io.ReadAll(io.LimitReader(*resp, 8<<20))
	fmt.Printf("\n响应:\n%s\n", string(out))
}

func loadDesktopAccount(dir string) (scnet.DesktopAccount, string, error) {
	var candidates []string
	if strings.TrimSpace(dir) != "" {
		candidates = append(candidates, dir)
	}
	if envDir := strings.TrimSpace(os.Getenv("SCNET2API_CLIENT_DIR")); envDir != "" {
		candidates = append(candidates, envDir)
	}
	if appData := os.Getenv("APPDATA"); appData != "" {
		candidates = append(candidates, filepath.Join(appData, "scnet-client"))
	}
	if home, err := os.UserHomeDir(); err == nil {
		candidates = append(candidates,
			filepath.Join(home, "AppData", "Roaming", "scnet-client"),
			filepath.Join(home, ".config", "scnet-client"),
			filepath.Join(home, "Library", "Application Support", "scnet-client"),
		)
	}
	var lastErr error
	for _, c := range candidates {
		accts, err := scnet.ReadDesktopAccounts(c, true)
		if err != nil {
			lastErr = err
			continue
		}
		if len(accts) > 0 {
			return accts[0], c, nil
		}
	}
	if lastErr != nil {
		return scnet.DesktopAccount{}, "", lastErr
	}
	return scnet.DesktopAccount{}, "", fmt.Errorf("未找到 scnet-client 的 config.json")
}

func printProbe(p *scnet.Probe) {
	if p.User != nil {
		fmt.Printf("用户: %s (%s)\n", p.User.UserName, p.User.ID)
	}
	if p.Balance != nil {
		fmt.Printf("钱包余额: %s %s · 欠费=%v · 模型服务=%v\n",
			p.Balance.Balance, p.Balance.Currency, p.Balance.Unpaid, p.Balance.ModelReady)
		if p.Balance.AccountID != "" {
			fmt.Printf("计费账户: %s / %s (%s)\n", p.Balance.AccountID, p.Balance.GroupName, p.Balance.MemberType)
		}
	}
	if p.FreeQuota != nil {
		fmt.Printf("免费 Token 额度: 剩余 %d / 总额 %d（已用 %d）\n",
			p.FreeQuota.TotalRemain, p.FreeQuota.TotalPurchase, p.FreeQuota.TotalUsed)
		for _, g := range p.FreeQuota.Models {
			onlyFree := "未知"
			if g.OnlyFree != nil {
				onlyFree = fmt.Sprintf("%v", *g.OnlyFree)
			}
			fmt.Printf("  - %s: 剩余 %d / %d · 仅免费=%s · 耗尽=%v · 到期=%s\n",
				g.Model, g.Remain, g.Total, onlyFree, g.Exhausted, g.ExpireTime)
		}
	}
}

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}
