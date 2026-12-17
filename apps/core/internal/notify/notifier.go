// Package notify 是统一告警 / 审批通知接口（docs/plan/S1-进化闭环.md §3.2）。
//
// S1 提供接口 + no-op 默认实现；S4 接 Matrix（MATRIX_ENABLED=true 时启用，
// 见 docs/plan/evolve-plan.md §3.3 的 MATRIX_* 键）。所有调用方只依赖 Notifier
// 接口，替换实现零改动。
package notify

import (
	"context"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"gorm.io/gorm"
)

// 订阅消息类别（Alert.Category / notify_subscriptions.Categories 共用；UI 在 ops/ai-bots 勾选）。
const (
	CategoryError    = "error"    // 执行错误（进化单失败 / 越界打回 / 灰度回滚停修等）
	CategoryReview   = "review"   // 需要审批（新建审批单 / 超时失效升级）
	CategoryDecision = "decision" // 审批决策（approved / rejected）
	CategoryDone     = "done"     // 卡片完成（手动收口 done / 工作项验收上线）
)

// Alert 是运维 / 系统告警（audit 巡检、灰度回滚、越界打回等）。
//
// Category 是订阅消息类别（见上常量）：Telegram 通知器按 ops/ai-bots 里
// 账号勾选的类别过滤收件人；空 = 未分类 → 广播给所有收件人（含已勾选子集者，
// 向后兼容既有调用点）。
type Alert struct {
	Title    string `json:"title"`
	Body     string `json:"body"`
	Level    string `json:"level"` // info | warning | critical
	Category string `json:"category,omitempty"`
}

// ApprovalNotice 是审批单通知（新建 / 决策 / 过期升级）。
// Status 为空 = 新建（进 #approvals，approval.request 协议，transform-plan §10.2）；
// Status = approved|rejected = 决策通知；Expired = true 走 #ops-alerts 升级。
type ApprovalNotice struct {
	ID         uint      `json:"id"`
	ApprovalNo string    `json:"approval_no"`
	Kind       string    `json:"kind"`
	Subject    string    `json:"subject"`
	Proposer   string    `json:"proposer"`
	ExpiresAt  time.Time `json:"expires_at"`
	Expired    bool      `json:"expired"`            // true = 超时无人处理（升级通知）
	Status     string    `json:"status,omitempty"`   // approved | rejected
	Approver   string    `json:"approver,omitempty"` // 决策人（board 用户 / matrix 用户）
	Summary    string    `json:"summary,omitempty"`  // diff 摘要 / 报告路径（approval.request 的 diff 字段）
}

// Notifier 是通知接口：告警 + 审批通知 + Agent 日志。
type Notifier interface {
	SendAlert(ctx context.Context, a Alert) error
	SendApproval(ctx context.Context, n ApprovalNotice) error
	SendAgentLog(ctx context.Context, msg string) error
}

// Noop 是默认实现：不发送（本地开发 / Matrix 未部署）。
type Noop struct{}

func (Noop) SendAlert(context.Context, Alert) error             { return nil }
func (Noop) SendApproval(context.Context, ApprovalNotice) error { return nil }
func (Noop) SendAgentLog(context.Context, string) error         { return nil }

// Option 定制 New()。
type Option func(*notifierOptions)

type notifierOptions struct {
	db *gorm.DB // Telegram 收件人来源（auth_ai_bot_accounts）；nil = Telegram 不启用
}

// WithDB 提供数据库连接：Telegram 收件人从 auth_ai_bot_accounts 动态解析
// （ops/ai-bots UI 管理的 telegram 账号，platform_user_id 即 chat_id，含群聊账号，
// 60s 缓存）；另读 notify_subscriptions 按勾选类别过滤。无其他 env 收件人来源。
func WithDB(db *gorm.DB) Option { return func(o *notifierOptions) { o.db = db } }

// New 按环境变量返回 Notifier：Matrix（MATRIX_ENABLED=true）与 Telegram
// （token + 收件人可配）可同时启用 → fanout 逐目标发送，单目标失败不影响其它；
// 都未配置 → Noop。
func New(opts ...Option) Notifier {
	var o notifierOptions
	for _, opt := range opts {
		opt(&o)
	}
	var senders []Notifier
	if os.Getenv("MATRIX_ENABLED") == "true" {
		if m := NewMatrix(); m != nil {
			log.Printf("notify: Matrix 通知器已启用（%s）", os.Getenv("MATRIX_HOMESERVER"))
			senders = append(senders, m)
		} else {
			log.Printf("notify: MATRIX_ENABLED=true 但 MATRIX_BOT_TOKEN 未设置，跳过 Matrix")
		}
	}
	if t := NewTelegram(o.db); t != nil {
		log.Printf("notify: Telegram 通知器已启用（收件人：ops/ai-bots telegram 账号，含群聊；按消息订阅过滤）")
		senders = append(senders, t)
	}
	switch len(senders) {
	case 0:
		return Noop{}
	case 1:
		return senders[0]
	default:
		return &fanout{senders: senders}
	}
}

// fanout 复合通知器：逐目标发送，全部尝试后聚合错误（调用方多为 best-effort）。
type fanout struct {
	senders []Notifier
}

func (f *fanout) SendAlert(ctx context.Context, a Alert) error {
	return f.do("alert", func(n Notifier) error { return n.SendAlert(ctx, a) })
}

func (f *fanout) SendApproval(ctx context.Context, notice ApprovalNotice) error {
	return f.do("approval", func(s Notifier) error { return s.SendApproval(ctx, notice) })
}

func (f *fanout) SendAgentLog(ctx context.Context, msg string) error {
	return f.do("agent-log", func(n Notifier) error { return n.SendAgentLog(ctx, msg) })
}

func (f *fanout) do(kind string, fn func(Notifier) error) error {
	var errs []string
	for _, s := range f.senders {
		if err := fn(s); err != nil {
			errs = append(errs, err.Error())
			log.Printf("notify: %s 目标发送失败: %v", kind, err)
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("notify %s: %s", kind, strings.Join(errs, "; "))
	}
	return nil
}
