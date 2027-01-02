// Package scnet 实现 SCNet（超算互联网）客户端服务端接口的逆向复刻。
//
// 桌面端「计算服务」是 Electron + 本地 agent 架构，模型能力来自两个面：
//
//	平台面（会话鉴权，Cookie: Token=… + token: <JWT>）
//	  POST https://www.scnet.cn/ac/api/auth/loginDesktopClientByToken.action
//	  GET  https://www.scnet.cn/acx/user/users/current-user-info
//	  GET  https://www.scnet.cn/acx/user/users/cluster-user-detail
//	  GET  https://www.scnet.cn/acx/llm/account/config/status
//	  POST https://www.scnet.cn/acx/llm/account/config/authorize
//	  GET  https://www.scnet.cn/acx/llm/api/console/model          （模型目录）
//	  POST https://www.scnet.cn/acx/llm/api-key/createActivityApiKey
//	  POST https://www.scnet.cn/acx/llm/api-key/create
//	  GET  https://www.scnet.cn/acx/llm/api-key/detail
//	  POST https://www.scnet.cn/acx/llm/api-key/query
//	  POST https://www.scnet.cn/acx/llm/api-key/mcp/create         （联网搜索 Key）
//
//	模型面（API Key 鉴权，Authorization: Bearer sk-…）
//	  POST https://api.scnet.cn/api/llm/v1/chat/completions
//	  POST https://api.scnet.cn/api/llm/v1/responses
//	  POST https://api.scnet.cn/api/llm/anthropic/v1/messages
//	  GET  https://api.scnet.cn/api/llm/v1/models
//	  POST https://api.scnet.cn/api/llm/web-search
//
// 本包只负责协议与网络，不做号池调度与持久化。
package scnet

import (
	"strconv"
	"strings"
	"time"
)

// BeijingTZ 固定为东八区（UTC+8），用于签到自然日与活动/额度到期判定，
// 不依赖宿主或精简容器的操作系统 tzdata。
var BeijingTZ = time.FixedZone("CST", 8*3600)

// BeijingDay 返回指定时刻对应的北京时间自然日（YYYY-MM-DD）。
func BeijingDay(t time.Time) string {
	return t.In(BeijingTZ).Format("2006-01-02")
}

// 协议常量。
const (
	// WebOrigin 是平台网关（会话鉴权、acx 接口）。
	WebOrigin = "https://www.scnet.cn"
	// APIOrigin 是模型网关前缀（API Key 鉴权）。
	APIOrigin = "https://api.scnet.cn/api"
	// LLMBase 是 OpenAI 兼容推理基地址（账号可能下发不同的 baseUrl）。
	LLMBase = APIOrigin + "/llm/v1"
	// AnthropicBase 是 Anthropic Messages 兼容基地址。
	AnthropicBase = APIOrigin + "/llm/anthropic"
	// WebSearchPath 是联网搜索接口（相对 APIOrigin）。
	WebSearchPath = "/llm/web-search"

	// DefaultModel 是目录不可用 / 未指定时的兜底模型。
	DefaultModel = "SCNet-Max"

	// SDKName 是上游可能用于统计的客户端标识（留空即不伪装）。
	// 桌面端请求头包含 source=Electron 与 version，平台面必须保持一致。
	HeaderSource  = "source"
	HeaderVersion = "version"
	HeaderToken   = "token"
	HeaderCookie  = "Cookie"

	// SessionTTL 是会话 JWT 的保守生命周期。
	// 上游 X-Jwt-Access-Token 的有效期为 30 分钟；提前 5 分钟刷新。
	SessionTTL = 20 * time.Minute

	// maxJSONBytes 限制平台面 JSON 响应体大小。
	maxJSONBytes = 16 << 20
)

// Model 是模型目录中的一个条目。
type Model struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Brand         string   `json:"brand,omitempty"`
	Description   string   `json:"description,omitempty"`
	ContextWindow int      `json:"contextWindow,omitempty"`
	MaxTokens     int      `json:"maxTokens,omitempty"`
	Input         []string `json:"input,omitempty"`
	Protocols     []string `json:"protocols,omitempty"`
	Tags          []string `json:"tags,omitempty"`
	PriceLabel    string   `json:"priceLabel,omitempty"`
	Reasoning     bool     `json:"reasoning,omitempty"`
	Free          bool     `json:"free,omitempty"`
	UpdatedAt     int64    `json:"updatedAt,omitempty"`
}

// Supports 报告模型是否支持某个协议（OPENAI_CHAT / OPENAI_RESPONSES / ANTHROPIC）。
func (m Model) Supports(protocol string) bool {
	for _, p := range m.Protocols {
		if strings.EqualFold(p, protocol) {
			return true
		}
	}
	return false
}

// SupportsImage 报告模型是否接受图片输入。
func (m Model) SupportsImage() bool {
	for _, in := range m.Input {
		if strings.EqualFold(in, "image") {
			return true
		}
	}
	return false
}

// ModelCost 返回上游用于展示的价格标签（free / none / special）。
func (m Model) ModelCost() string { return strings.ToLower(strings.TrimSpace(m.PriceLabel)) }

// IsFree 报告模型是否无需余额即可调用。
//
// 上游 priceLabel=free 的模型（目前只有 SCNet-Max）在余额为 0 时仍可用；
// 其余模型会返回 402 Insufficient Balance。
func (m Model) IsFree() bool {
	if m.Free {
		return true
	}
	return m.ModelCost() == "free"
}

// Credential 是平台下发 / 客户端创建的模型服务凭据。
type Credential struct {
	APIKey           string `json:"apiKey"`
	BaseURL          string `json:"baseUrl"`
	AnthropicBaseURL string `json:"anthropicBaseUrl"`
	DefaultModel     string `json:"model,omitempty"`
	KeyID            string `json:"keyId,omitempty"`
	KeyName          string `json:"keyName,omitempty"`
	Source           string `json:"source,omitempty"` // activity / created / existing
}

// Credential.Clone 返回副本。
func (c *Credential) Clone() *Credential {
	if c == nil {
		return nil
	}
	cp := *c
	return &cp
}

// Session 是平台会话（Cookie + JWT），由 desktopToken 换取。
type Session struct {
	DesktopToken string `json:"desktopToken,omitempty"`
	Cookie       string `json:"cookie"`
	AccessJWT    string `json:"accessJwt,omitempty"`
	RefreshJWT   string `json:"refreshJwt,omitempty"`
	// LongToken 是登录响应里可能附带的长效令牌（可当 desktopToken 复用）。
	LongToken   string `json:"longToken,omitempty"`
	UserID      string `json:"userId,omitempty"`
	UserName    string `json:"userName,omitempty"`
	FullName    string `json:"fullName,omitempty"`
	IssuedAt    int64  `json:"issuedAt,omitempty"`
	RefreshedAt int64  `json:"refreshedAt,omitempty"`
}

// Valid 报告会话是否仍在保守有效期内。
func (s *Session) Valid(now time.Time) bool {
	if s == nil || s.Cookie == "" || s.AccessJWT == "" {
		return false
	}
	if s.IssuedAt <= 0 {
		return false
	}
	return now.Sub(time.Unix(s.IssuedAt, 0)) < SessionTTL
}

// Stale 报告会话是否应当提前刷新。
func (s *Session) Stale(now time.Time) bool { return !s.Valid(now) }

// Clone 返回会话副本。
func (s *Session) Clone() *Session {
	if s == nil {
		return nil
	}
	cp := *s
	return &cp
}

// ModelQuotaGrant 是单个模型的一条免费 Token 额度记录。
type ModelQuotaGrant struct {
	ID         string `json:"id,omitempty"`
	Model      string `json:"model"`
	Total      int64  `json:"total"`
	Remain     int64  `json:"remain"`
	Unit       string `json:"unit,omitempty"`
	ValidTime  string `json:"valid_time,omitempty"`
	ExpireTime string `json:"expire_time,omitempty"`
	Status     string `json:"status,omitempty"`
	OnlyFree   *bool  `json:"only_free,omitempty"`
	Exhausted  bool   `json:"exhausted,omitempty"`
}

// Clone 返回副本。
func (g ModelQuotaGrant) Clone() ModelQuotaGrant {
	cp := g
	if g.OnlyFree != nil {
		v := *g.OnlyFree
		cp.OnlyFree = &v
	}
	return cp
}

// Active 报告该额度记录在 now 时刻是否处于生效期。
func (g ModelQuotaGrant) Active(now time.Time) bool {
	if s := strings.ToLower(strings.TrimSpace(g.Status)); s != "" && s != "enable" && s != "enabled" && s != "normal" {
		return false
	}
	if exp, ok := parseBeijingTime(g.ExpireTime, true); ok && now.After(exp) {
		return false
	}
	if val, ok := parseBeijingTime(g.ValidTime, false); ok && now.Before(val) {
		return false
	}
	return true
}

// FreeQuotaSummary 是账号级免费 Token 额度汇总。
type FreeQuotaSummary struct {
	AccountID     string            `json:"account_id,omitempty"`
	TotalRemain   int64             `json:"total_remain"`
	TotalPurchase int64             `json:"total_purchase"`
	TotalUsed     int64             `json:"total_used"`
	Models        []ModelQuotaGrant `json:"models,omitempty"`
	CheckedAt     int64             `json:"checked_at,omitempty"`
}

// Clone 返回深拷贝。
func (f *FreeQuotaSummary) Clone() *FreeQuotaSummary {
	if f == nil {
		return nil
	}
	cp := *f
	if len(f.Models) > 0 {
		cp.Models = make([]ModelQuotaGrant, len(f.Models))
		for i, m := range f.Models {
			cp.Models[i] = m.Clone()
		}
	}
	return &cp
}

// ModelState 返回指定模型在 now 时刻的有效免费余量、是否出现过该模型记录、是否明确耗尽、以及“仅用免费额度”开关。
func (f *FreeQuotaSummary) ModelState(modelID string, now time.Time) (remain int64, known bool, exhausted bool, onlyFree bool) {
	modelID = strings.TrimSpace(modelID)
	if f == nil || modelID == "" {
		return 0, false, false, false
	}
	var sawActive bool
	var explicitExhausted bool
	for _, g := range f.Models {
		if !strings.EqualFold(strings.TrimSpace(g.Model), modelID) {
			continue
		}
		known = true
		if g.OnlyFree != nil && *g.OnlyFree {
			onlyFree = true
		}
		if g.Exhausted {
			explicitExhausted = true
		}
		if g.Active(now) {
			sawActive = true
			if g.Remain > 0 {
				remain += g.Remain
			}
		}
	}
	if !known {
		return 0, false, false, false
	}
	if explicitExhausted || !sawActive || remain <= 0 {
		return 0, true, true, onlyFree
	}
	return remain, true, false, onlyFree
}

// ActivityClaimItem 是单个客户端福利活动的检查 / 领取结果。
type ActivityClaimItem struct {
	ActivityCode string `json:"activity_code"`
	ActivityName string `json:"activity_name,omitempty"`
	Daily        bool   `json:"daily,omitempty"`
	Kind         string `json:"kind,omitempty"` // daily / periodic / once / unknown / ineligible
	Reason       string `json:"reason,omitempty"`
	RedeemState  string `json:"redeem_state,omitempty"` // claimed / unclaimed；最近一次有效观测
	ObservedDay  string `json:"observed_day,omitempty"`
	ChangeDay    string `json:"change_day,omitempty"` // 跨日观察到已领变未领，不等于每日可领
	Status       string `json:"status"`               // claimed / already / skipped / failed / ineligible
	Message      string `json:"message,omitempty"`
	EndTime      string `json:"end_time,omitempty"`
}

// CheckinStatus 是账号每日福利签到的最近状态。
type CheckinStatus struct {
	Day          string              `json:"day"`
	SuccessDay   string              `json:"success_day,omitempty"`
	Status       string              `json:"status"` // ok / partial / no_activity / review / error
	ClaimedCount int                 `json:"claimed_count"`
	AlreadyCount int                 `json:"already_count"`
	CheckedAt    int64               `json:"checked_at"`
	Message      string              `json:"message,omitempty"`
	Items        []ActivityClaimItem `json:"items,omitempty"`
}

// Clone 返回深拷贝。
func (c *CheckinStatus) Clone() *CheckinStatus {
	if c == nil {
		return nil
	}
	cp := *c
	if len(c.Items) > 0 {
		cp.Items = append([]ActivityClaimItem(nil), c.Items...)
	}
	return &cp
}

// parseBeijingTime 解析平台时间字符串（支持 RFC3339、YYYY-MM-DD HH:MM:SS、YYYY-MM-DDTHH:MM:SS、YYYY-MM-DD）。
func parseBeijingTime(raw string, endOfDay bool) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false
	}
	if isDigits(s) {
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			if len(s) == 10 {
				return time.Unix(n, 0).In(BeijingTZ), true
			}
			if len(s) == 13 {
				return time.UnixMilli(n).In(BeijingTZ), true
			}
		}
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05.999999999Z07:00"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.In(BeijingTZ), true
		}
	}
	for _, layout := range []string{"2006-01-02 15:04:05", "2006-01-02T15:04:05", "2006-01-02 15:04", "2006-01-02T15:04"} {
		if t, err := time.ParseInLocation(layout, s, BeijingTZ); err == nil {
			return t, true
		}
	}
	if t, err := time.ParseInLocation("2006-01-02", s, BeijingTZ); err == nil {
		if endOfDay {
			return t.Add(24*time.Hour - time.Nanosecond), true
		}
		return t, true
	}
	return time.Time{}, false
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// Balance 是平台余额 / 额度视图。
type Balance struct {
	Balance     string `json:"balance,omitempty"`  // 账户可用余额（元）
	Currency    string `json:"currency,omitempty"` // 固定 CNY
	Unpaid      bool   `json:"unpaid"`
	Inactive    bool   `json:"inactive"`
	ModelReady  bool   `json:"model_service_enabled"`
	QuotaRPM    int    `json:"rpm,omitempty"`
	AccountID   string `json:"accountId,omitempty"`
	GroupID     string `json:"groupId,omitempty"`
	GroupName   string `json:"groupName,omitempty"`
	ClusterName string `json:"clusterName,omitempty"`
	MemberType  string `json:"memberType,omitempty"`
	Status      string `json:"status,omitempty"`
	CheckedAt   int64  `json:"checked_at,omitempty"`
	Note        string `json:"note,omitempty"`
}

// Clone 返回余额副本。
func (b *Balance) Clone() *Balance {
	if b == nil {
		return nil
	}
	cp := *b
	return &cp
}

// UserInfo 是平台账号信息（用于展示，不含凭据）。
type UserInfo struct {
	ID       string `json:"id,omitempty"`
	UserName string `json:"userName,omitempty"`
	FullName string `json:"fullName,omitempty"`
	Mobile   string `json:"mobilephoneNum,omitempty"`
	Email    string `json:"email,omitempty"`
	Status   string `json:"status,omitempty"`
	Role     string `json:"roleType,omitempty"`
	Created  string `json:"createTime,omitempty"`
	Login    string `json:"lastLoginTime,omitempty"`
}

// Account 是一个 SCNet 上游账号（= 一个桌面端登录态 + 一个模型 API Key）。
type Account struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Source  string `json:"source"` // desktop / manual / token
	Group   string `json:"group,omitempty"`
	Proxy   string `json:"proxy,omitempty"`
	Enabled bool   `json:"enabled"`
	Status  string `json:"status"` // ok / error / unknown
	Note    string `json:"note,omitempty"`

	// DesktopToken 是桌面端的长效登录令牌；Username / Password 是账号密码
	// 登录方式（密码随状态文件加密保存，用于 token 过期后的自动重登）。
	DesktopToken string   `json:"desktop_token,omitempty"`
	Username     string   `json:"username,omitempty"`
	Password     string   `json:"password,omitempty"`
	Session      *Session `json:"session,omitempty"`

	UserID     string `json:"user_id,omitempty"`
	UserName   string `json:"user_name,omitempty"`
	FullName   string `json:"full_name,omitempty"`
	AccountID  string `json:"account_id,omitempty"`
	GroupID    string `json:"group_id,omitempty"`
	CreateUser string `json:"create_user,omitempty"`

	APIKey      *Credential `json:"credential,omitempty"`
	SearchKey   string      `json:"search_key,omitempty"`
	SearchKeyAt int64       `json:"search_key_at,omitempty"`

	Balance        *Balance          `json:"balance,omitempty"`
	FreeQuota      *FreeQuotaSummary `json:"free_quota,omitempty"`
	Checkin        *CheckinStatus    `json:"checkin,omitempty"`
	FreeAttemptDay string            `json:"free_attempt_day,omitempty"`
	FreeAttempts   []string          `json:"free_attempts,omitempty"`
	User           *UserInfo         `json:"user,omitempty"`

	LastUsed int64  `json:"last_used"`
	LastErr  string `json:"last_err"`
	Failures int    `json:"failures"`
	ProbedAt int64  `json:"probed_at,omitempty"`

	// SessionFail 记录会话刷新连续失败次数，用于指数退避。
	SessionFail int `json:"session_fail,omitempty"`
}

// GroupName 返回规范化分组名。
func (a *Account) GroupName() string {
	if a == nil {
		return "default"
	}
	if g := strings.TrimSpace(a.Group); g != "" {
		return g
	}
	return "default"
}

// KeyID 返回 API Key 的稳定短标识（不泄露明文）。
func (a *Account) KeyID() string {
	if a == nil || a.APIKey == nil || a.APIKey.APIKey == "" {
		return ""
	}
	return KeyFingerprint(a.APIKey.APIKey)
}

// Clone 返回账号深拷贝。
func (a *Account) Clone() *Account {
	if a == nil {
		return nil
	}
	cp := *a
	cp.Session = a.Session.Clone()
	cp.APIKey = a.APIKey.Clone()
	cp.Balance = a.Balance.Clone()
	cp.FreeQuota = a.FreeQuota.Clone()
	cp.Checkin = a.Checkin.Clone()
	cp.FreeAttempts = append([]string(nil), a.FreeAttempts...)
	if a.User != nil {
		u := *a.User
		cp.User = &u
	}
	return &cp
}

// MergeFrom 把已有账号 ex 的运行态并入 a。
//
// 重新导入同一个账号时：运行态（失败计数 / 配额 / 会话 / Key）以 ex 为准，
// 身份字段（名称 / 分组 / 代理）只在 a 为空时回落，避免一次导入抹掉
// 已经赚到的会话与凭据。
func (a *Account) MergeFrom(ex *Account) {
	if a == nil || ex == nil {
		return
	}
	a.ID = ex.ID
	a.Enabled = ex.Enabled
	a.Failures = ex.Failures
	a.LastUsed = ex.LastUsed
	a.LastErr = ex.LastErr
	a.Status = ex.Status
	a.ProbedAt = ex.ProbedAt
	a.SessionFail = ex.SessionFail
	if a.Session == nil {
		a.Session = ex.Session.Clone()
	}
	if a.APIKey == nil {
		a.APIKey = ex.APIKey.Clone()
	}
	if a.Balance == nil {
		a.Balance = ex.Balance.Clone()
	}
	if a.FreeQuota == nil {
		a.FreeQuota = ex.FreeQuota.Clone()
	}
	a.FreeAttemptDay = ex.FreeAttemptDay
	a.FreeAttempts = append([]string(nil), ex.FreeAttempts...)
	if a.Checkin == nil {
		a.Checkin = ex.Checkin.Clone()
	}
	if a.User == nil && ex.User != nil {
		u := *ex.User
		a.User = &u
	}
	if a.SearchKey == "" {
		a.SearchKey = ex.SearchKey
	}
	if a.SearchKeyAt == 0 {
		a.SearchKeyAt = ex.SearchKeyAt
	}
	fill := []struct {
		dst *string
		src string
	}{
		{&a.Name, ex.Name},
		{&a.Group, ex.Group},
		{&a.Proxy, ex.Proxy},
		{&a.DesktopToken, ex.DesktopToken},
		{&a.Username, ex.Username},
		{&a.Password, ex.Password},
		{&a.UserID, ex.UserID},
		{&a.UserName, ex.UserName},
		{&a.FullName, ex.FullName},
		{&a.AccountID, ex.AccountID},
		{&a.GroupID, ex.GroupID},
		{&a.CreateUser, ex.CreateUser},
	}
	for _, f := range fill {
		if *f.dst == "" {
			*f.dst = f.src
		}
	}
}

// DefaultModelEntry 是目录不可用时的内置兜底条目。
func DefaultModelEntry() Model {
	return Model{
		ID:            DefaultModel,
		Name:          DefaultModel,
		Brand:         "SCNetAI",
		ContextWindow: OfficialSCNetMaxContext,
		MaxTokens:     OfficialMaxTokens,
		Input:         []string{"text", "image"},
		Protocols:     []string{"OPENAI_CHAT", "OPENAI_RESPONSES", "ANTHROPIC"},
		PriceLabel:    "free",
		Free:          true,
	}
}
