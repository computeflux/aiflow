// Package notify 是统一告警/审批通知接口（no-op 默认实现；S4 接 Matrix；看板事件加接 Telegram）。
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"
)

// telegramAPIBase Telegram Bot API 根地址（测试可覆写）。
const telegramAPIBase = "https://api.telegram.org"

// telegramMaxLen TG 单条消息上限 4096，留余量截断。
const telegramMaxLen = 4000

// telegramCacheTTL 动态收件人（auth_ai_bot_accounts）缓存时长：
// ops/ai-bots UI 增删账号后最迟 60s 生效，不频繁打 DB。
const telegramCacheTTL = 60 * time.Second

// Telegram 是 Telegram 通知器：看板事件（执行错误 / 需要review / 卡片完成等）
// 经同一 bot（computeflux_flow_bot）推到收件人。
//
// 收件人只有一处来源（全部 UI 管理，无 env 静态列表）：
// auth_ai_bot_accounts 里 channel=telegram 且 enabled 的账号（ops/ai-bots 管理，
// platform_user_id 即 TG chat_id——个人用户与群聊 alike，群聊把 -100… 群 id
// 登记为账号即可）；NewTelegram(db) 时启用，60s 缓存。apps/auth 的表、同
// workflow 库，apps/* 不互相 import → 直读表。另读 notify_subscriptions
// （core 自有表）：账号勾选了类别子集 → 只收所选类别（error/review/decision/done）；
// 无记录 / 空子集 / 消息未分类 → 收全部。
//
// token：NOTIFY_TELEGRAM_TOKEN，未设回退 PICOCLAW_CHANNELS_TELEGRAM_TOKEN（与 ai-flow
// 渠道同一 bot——sendMessage 是独立调用，与 ai-flow 的 getUpdates 轮询互不冲突）。
//
// 消息为纯文本（不带 Markdown 解析，避免格式字符触发 TG parse error）。
// 收件人解析失败（DB 抖动等）→ 本次跳过发送并打 WARN。
type Telegram struct {
	token  string
	fetch  func() ([]tgRecipient, error) // 收件人（DB：ai-bot 账号 + 订阅）
	apiURL string
	client *http.Client

	mu       sync.Mutex
	cached   []tgRecipient
	cachedAt time.Time
}

// tgRecipient 是一个动态解析出的收件人：chat + 订阅的消息类别。
type tgRecipient struct {
	chat   string
	cats   map[string]bool // 勾选的类别子集（nil/空 = 全部）
	hasRow bool            // true = notify_subscriptions 有记录（按 cats 过滤）；false = 无记录（收全部）
}

// wants 判断是否接收该类别消息：
// 无订阅记录 / 子集为空 / 消息未分类（category==""，广播语义）→ 收全部（向后兼容）。
func (r tgRecipient) wants(category string) bool {
	if !r.hasRow || len(r.cats) == 0 || category == "" {
		return true
	}
	return r.cats[category]
}

// normalizeChatID 去掉 "telegram:" 前缀（ai-bots 账号两种存法都兼容），
// 用于发送 chat_id 与订阅记录匹配两侧对齐。
func normalizeChatID(s string) string {
	return strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(s), "telegram:"))
}

// NewTelegram 构造 Telegram 通知器：收件人从 auth_ai_bot_accounts 动态解析
// （ops/ai-bots UI 管理，含群聊账号）。token 缺失或 db 为 nil 时返回 nil（不启用）。
func NewTelegram(db *gorm.DB) *Telegram {
	token := strings.TrimSpace(os.Getenv("NOTIFY_TELEGRAM_TOKEN"))
	if token == "" {
		token = strings.TrimSpace(os.Getenv("PICOCLAW_CHANNELS_TELEGRAM_TOKEN"))
	}
	if token == "" {
		return nil
	}
	if db == nil {
		log.Printf("notify: Telegram token 已配置但无 DB 连接（收件人只能从 ops/ai-bots 账号表解析），不启用")
		return nil
	}
	return &Telegram{
		token:  token,
		fetch:  func() ([]tgRecipient, error) { return telegramRecipientsFromDB(db) },
		apiURL: telegramAPIBase,
		client: &http.Client{Timeout: 10 * time.Second},
	}
}

// telegramRecipientsFromDB 读启用的 telegram 账号（auth_ai_bot_accounts，apps/auth 的表、
// 同 workflow 库；只读，写方在 apps/auth）+ 订阅记录（notify_subscriptions，core 自有）。
// platform_user_id 即 chat_id（兼容 "telegram:" 前缀，两侧都 normalize 后匹配）。
//
// 订阅表查询失败（如首次部署表未建）**非致命**：打 WARN 并按「无订阅 = 收全部」处理，
// 不因表结构滞后丢通知；账号表查询失败才返回错误（调用方跳过本次发送）。
func telegramRecipientsFromDB(db *gorm.DB) ([]tgRecipient, error) {
	var ids []string
	tx := db.Table("auth_ai_bot_accounts").
		Where("channel = ? AND enabled = ?", "telegram", true).
		Order("platform_user_id").
		Pluck("platform_user_id", &ids)
	if tx.Error != nil {
		return nil, tx.Error
	}

	subCats := map[string]map[string]bool{}
	var subs []struct {
		PlatformUserID string `gorm:"column:platform_user_id"`
		Categories     string `gorm:"column:categories"`
	}
	if err := db.Table("notify_subscriptions").
		Where("channel = ?", "telegram").
		Find(&subs).Error; err != nil {
		log.Printf("notify: telegram 读 notify_subscriptions 失败（按无订阅=收全部处理）: %v", err)
	} else {
		for _, s := range subs {
			cats := map[string]bool{}
			for _, c := range strings.Split(s.Categories, ",") {
				if c = strings.TrimSpace(c); c != "" {
					cats[c] = true
				}
			}
			subCats[normalizeChatID(s.PlatformUserID)] = cats
		}
	}

	out := make([]tgRecipient, 0, len(ids))
	for _, id := range ids {
		id = normalizeChatID(id)
		if id == "" {
			continue
		}
		cats, has := subCats[id]
		out = append(out, tgRecipient{chat: id, cats: cats, hasRow: has})
	}
	return out, nil
}

// resolveChats 返回该类别消息的收件人：账号按 notify_subscriptions 勾选类别过滤，
// 60s 缓存。DB 失败 → 空列表 + WARN（不猜收件人，避免误发/漏发混在一起）。
func (t *Telegram) resolveChats(category string) []string {
	if t.fetch == nil {
		return nil
	}
	t.mu.Lock()
	if t.cached != nil && time.Since(t.cachedAt) < telegramCacheTTL {
		cached := t.cached
		t.mu.Unlock()
		return filterChats(cached, category)
	}
	t.mu.Unlock()

	recips, err := t.fetch()
	if err != nil {
		log.Printf("notify: telegram 收件人解析失败，本次不发送: %v", err)
		return nil
	}
	t.mu.Lock()
	t.cached, t.cachedAt = recips, time.Now()
	t.mu.Unlock()
	return filterChats(recips, category)
}

// filterChats 按类别过滤收件人。
func filterChats(recips []tgRecipient, category string) []string {
	var out []string
	for _, r := range recips {
		if r.wants(category) {
			out = append(out, r.chat)
		}
	}
	return out
}

// chatIDField TG Bot API 的 chat_id 接受 Integer（数字 id）或 String（@username）；
// 纯数字发 int64，其余原样字符串。
func chatIDField(chat string) any {
	if n, err := strconv.ParseInt(chat, 10, 64); err == nil {
		return n
	}
	return chat
}

// send 向每个收件 chat 发一条纯文本（category 用于订阅过滤，空 = 广播）；
// 单 chat 失败不影响其余，错误聚合返回。
func (t *Telegram) send(ctx context.Context, text, category string) error {
	chats := t.resolveChats(category)
	if len(chats) == 0 {
		return fmt.Errorf("telegram: 无收件人（ops/ai-bots 无启用 telegram 账号、该类别消息无人订阅，或收件人解析失败）")
	}
	if len(text) > telegramMaxLen {
		text = text[:telegramMaxLen] + "…"
	}
	var errs []string
	for _, chat := range chats {
		payload, _ := json.Marshal(map[string]any{
			"chat_id":                  chatIDField(chat),
			"text":                     text,
			"disable_web_page_preview": true,
		})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost,
			t.apiURL+"/bot"+t.token+"/sendMessage", bytes.NewReader(payload))
		if err != nil {
			errs = append(errs, fmt.Sprintf("chat %s: %v", chat, err))
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := t.client.Do(req)
		if err != nil {
			errs = append(errs, fmt.Sprintf("chat %s: %v", chat, err))
			continue
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		resp.Body.Close()
		if resp.StatusCode/100 != 2 || !jsonOk(body) {
			errs = append(errs, fmt.Sprintf("chat %s: HTTP %d %s", chat, resp.StatusCode, truncateBytes(body, 160)))
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("telegram: %s", strings.Join(errs, "; "))
	}
	return nil
}

func (t *Telegram) SendAlert(ctx context.Context, a Alert) error {
	level := strings.ToUpper(strings.TrimSpace(a.Level))
	if level == "" {
		level = "INFO"
	}
	return t.send(ctx, fmt.Sprintf("[%s] %s\n%s", level, a.Title, a.Body), a.Category)
}

func (t *Telegram) SendAgentLog(ctx context.Context, msg string) error {
	return t.send(ctx, msg, "") // Agent 日志未分类 → 广播
}

// SendApproval：TG 侧发人类可读文本（Matrix 的 approval.request JSON 协议只服务
// matrix-bot 交互；TG 无 bot 命令回路，直接展示单号/主题/截止时间）。
// 订阅类别：新建 / 超时失效 → review；决策（approved/rejected）→ decision。
func (t *Telegram) SendApproval(ctx context.Context, n ApprovalNotice) error {
	switch {
	case n.Expired:
		return t.send(ctx, fmt.Sprintf(
			"⚠️ 审批单超时失效 %s（%s）：%s —— 无默认通过，需重新发起",
			n.ApprovalNo, n.Kind, n.Subject), CategoryReview)
	case n.Status == "":
		text := fmt.Sprintf("🔔 需要审批：%s\n单号 %s（%s），发起人 %s\n截止 %s",
			n.Subject, n.ApprovalNo, n.Kind, n.Proposer, n.ExpiresAt.Format(time.RFC3339))
		if n.Summary != "" {
			text += "\n摘要：" + n.Summary
		}
		return t.send(ctx, text, CategoryReview)
	default:
		mark := "⛔"
		if n.Status == "approved" {
			mark = "✅"
		}
		return t.send(ctx, fmt.Sprintf("%s 审批单 %s（%s）%s：%s（approver=%s）",
			mark, n.ApprovalNo, n.Kind, n.Status, n.Subject, n.Approver), CategoryDecision)
	}
}

// jsonOk 解析 Bot API 响应的 ok 字段（HTTP 200 也可能 ok:false）。
func jsonOk(body []byte) bool {
	var v struct {
		OK bool `json:"ok"`
	}
	return json.Unmarshal(body, &v) == nil && v.OK
}

func truncateBytes(b []byte, n int) string {
	s := string(b)
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}
