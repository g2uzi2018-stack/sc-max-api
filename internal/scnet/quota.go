package scnet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// FetchFreeQuota 分页拉取指定计费账户下的免费 Token 额度统计与各模型“仅使用免费额度”开关状态。
//
// 上游接口：
//  1. POST /acx/charge/account/llmapi/resource/list/statistics（分页汇总免费 Token 资源包）
//  2. POST /acx/llm/account/model/free-quota/query（各模型仅用免费额度策略与耗尽标记）
func (c *Client) FetchFreeQuota(ctx context.Context, sess *Session, accountID string) (*FreeQuotaSummary, error) {
	accountID = strings.TrimSpace(accountID)
	if accountID == "" {
		return nil, errors.New("accountId 不能为空")
	}

	out := &FreeQuotaSummary{
		AccountID: accountID,
		CheckedAt: time.Now().Unix(),
	}
	headers := Header("hideWarning", "true")

	seenIDs := map[string]bool{}
	modelSet := map[string]bool{DefaultModel: true}

	for page := 1; page <= 20; page++ {
		raw, err := c.ACXHeaders(ctx, sess, http.MethodPost, "/charge/account/llmapi/resource/list/statistics", nil, map[string]any{
			"accountId": accountID,
			"page":      page,
			"size":      100,
		}, headers)
		if err != nil {
			return nil, fmt.Errorf("查询免费额度统计失败: %w", err)
		}
		var resp struct {
			TotalBalance       any              `json:"totalBalance"`
			TotalPurchaseCount any              `json:"totalPurchaseCount"`
			TotalUsed          any              `json:"totalUsed"`
			Pages              any              `json:"pages"`
			Records            []map[string]any `json:"records"`
			List               []map[string]any `json:"list"`
		}
		if err := DecodeJSON(raw, &resp); err != nil {
			return nil, fmt.Errorf("解析免费额度统计失败: %w", err)
		}
		if page == 1 {
			out.TotalRemain = int64Value(resp.TotalBalance)
			out.TotalPurchase = int64Value(resp.TotalPurchaseCount)
			out.TotalUsed = int64Value(resp.TotalUsed)
		}
		rows := resp.Records
		if len(rows) == 0 {
			rows = resp.List
		}
		for _, r := range rows {
			id := str(r["id"])
			if id != "" {
				if seenIDs[id] {
					continue
				}
				seenIDs[id] = true
			}
			model := firstNonEmpty(str(r["resourceId"]), str(r["model"]))
			if model == "" {
				continue
			}
			modelSet[model] = true
			out.Models = append(out.Models, ModelQuotaGrant{
				ID:         id,
				Model:      model,
				Total:      int64Value(firstAny(r["purchaseCount"], r["total"])),
				Remain:     int64Value(firstAny(r["balance"], r["remain"])),
				Unit:       firstNonEmpty(str(r["unit"]), "TOKENS"),
				ValidTime:  str(r["validTime"]),
				ExpireTime: str(r["expireTime"]),
				Status:     firstNonEmpty(str(r["status"]), "enable"),
			})
		}
		pages := intValue(resp.Pages, 1)
		if page >= pages || len(rows) == 0 {
			break
		}
	}

	// 若上游未给顶层汇总，按生效中的记录累加。
	if out.TotalRemain == 0 && out.TotalPurchase == 0 && len(out.Models) > 0 {
		now := time.Now()
		for _, g := range out.Models {
			if g.Active(now) {
				out.TotalRemain += g.Remain
				out.TotalPurchase += g.Total
			}
		}
		if out.TotalPurchase > out.TotalRemain {
			out.TotalUsed = out.TotalPurchase - out.TotalRemain
		}
	}

	// 补充查询各模型的“仅用免费额度”开关与 exhausted 状态（失败不阻断额度主数据）。
	var modelNames []string
	for m := range modelSet {
		if strings.TrimSpace(m) != "" {
			modelNames = append(modelNames, m)
		}
	}
	if policies, err := c.QueryFreeQuotaPolicies(ctx, sess, accountID, modelNames); err == nil && len(policies) > 0 {
		byModel := make(map[string]FreeQuotaPolicy, len(policies))
		for _, p := range policies {
			byModel[strings.ToLower(strings.TrimSpace(p.ModelName))] = p
		}
		matched := map[string]bool{}
		for i := range out.Models {
			key := strings.ToLower(strings.TrimSpace(out.Models[i].Model))
			if p, ok := byModel[key]; ok {
				en := p.Enabled
				out.Models[i].OnlyFree = &en
				out.Models[i].Exhausted = p.Exhausted
				matched[key] = true
			}
		}
		for _, p := range policies {
			key := strings.ToLower(strings.TrimSpace(p.ModelName))
			if !matched[key] && p.ModelName != "" {
				en := p.Enabled
				out.Models = append(out.Models, ModelQuotaGrant{
					Model:     p.ModelName,
					OnlyFree:  &en,
					Exhausted: p.Exhausted,
					Status:    "enable",
				})
			}
		}
	}

	return out, nil
}

// FreeQuotaPolicy 是单个模型的“仅使用免费额度”策略状态。
type FreeQuotaPolicy struct {
	ModelName string `json:"modelName"`
	Enabled   bool   `json:"enabled"`
	Exhausted bool   `json:"exhausted"`
}

// QueryFreeQuotaPolicies 查询各模型的“仅使用免费额度”开关及耗尽标记。
func (c *Client) QueryFreeQuotaPolicies(ctx context.Context, sess *Session, accountID string, modelNames []string) ([]FreeQuotaPolicy, error) {
	accountID = strings.TrimSpace(accountID)
	if accountID == "" || len(modelNames) == 0 {
		return nil, nil
	}
	raw, err := c.ACXHeaders(ctx, sess, http.MethodPost, "/llm/account/model/free-quota/query", nil, map[string]any{
		"accountId":  accountID,
		"modelNames": modelNames,
	}, Header("hideWarning", "true"))
	if err != nil {
		return nil, err
	}
	var out []FreeQuotaPolicy
	if err := DecodeJSON(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// SetOnlyFreePolicy 批量设置指定模型是否开启“仅使用免费额度”（免费额度用尽后由上游直接拦截并返回 434，不扣现金余额）。
func (c *Client) SetOnlyFreePolicy(ctx context.Context, sess *Session, accountID string, modelNames []string, enabled bool) error {
	accountID = strings.TrimSpace(accountID)
	if accountID == "" {
		return errors.New("accountId 不能为空")
	}
	var cleaned []string
	seen := map[string]bool{}
	for _, m := range modelNames {
		m = strings.TrimSpace(m)
		if m == "" {
			continue
		}
		k := strings.ToLower(m)
		if !seen[k] {
			seen[k] = true
			cleaned = append(cleaned, m)
		}
	}
	if len(cleaned) == 0 {
		return errors.New("modelNames 不能为空")
	}
	_, err := c.ACXHeaders(ctx, sess, http.MethodPut, "/llm/account/model/free-quota/batch", nil, map[string]any{
		"accountId":  accountID,
		"modelNames": cleaned,
		"enabled":    enabled,
	}, Header("hideWarning", "true"))
	return err
}

// FetchWalletBalance 查询当前用户的钱包现金余额（/charge/flow/current-user-balance）。
func (c *Client) FetchWalletBalance(ctx context.Context, sess *Session) (string, error) {
	raw, err := c.ACX(ctx, sess, http.MethodPost, "/charge/flow/current-user-balance", map[string]any{})
	if err != nil {
		return "", err
	}
	var resp struct {
		Balance       any `json:"balance"`
		WalletBalance any `json:"walletBalance"`
	}
	if err := DecodeJSON(raw, &resp); err != nil {
		return "", err
	}
	if b := strings.TrimSpace(str(resp.Balance)); b != "" {
		return b, nil
	}
	return strings.TrimSpace(str(resp.WalletBalance)), nil
}

func firstAny(values ...any) any {
	for _, v := range values {
		if v != nil {
			return v
		}
	}
	return nil
}

func int64Value(v any) int64 {
	switch t := v.(type) {
	case int64:
		return t
	case int:
		return int64(t)
	case float64:
		return int64(t)
	case json.Number:
		if n, err := t.Int64(); err == nil {
			return n
		}
		if f, err := t.Float64(); err == nil {
			return int64(f)
		}
	case string:
		s := strings.TrimSpace(t)
		if s == "" {
			return 0
		}
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			return n
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return int64(f)
		}
	}
	return 0
}
