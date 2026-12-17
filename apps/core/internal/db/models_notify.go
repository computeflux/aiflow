package db

import "time"

// NotifySubscription 通知订阅（ops/ai-bots 渠道账号 → 看板事件消息类别）。
//
// 表归 apps/core 所有：apps/auth 只拥有账号表 auth_ai_bot_accounts，本表仅以
// platform_user_id 数据级引用（同 workflow 库直读，apps/* 不互相 import、不外键）。
//
// 语义：
//   - 无记录 = 接收全部类别（默认，向后兼容）；
//   - Categories 逗号分隔子集（error/review/decision/done）= 只接收所选类别；
//   - 空 Categories = 全部（与无记录等价，API 以删记录表达）。
//
// 写方：workflow-api /notify/subscriptions（admin）；
// 读方：internal/notify Telegram 收件人解析（60s 缓存，UI 改动 ≤60s 生效）。
type NotifySubscription struct {
	ID             uint      `gorm:"primaryKey" json:"id"`
	Channel        string    `gorm:"size:32;not null;default:telegram;uniqueIndex:idx_notify_sub_chan_user" json:"channel"`
	PlatformUserID string    `gorm:"size:128;not null;uniqueIndex:idx_notify_sub_chan_user" json:"platform_user_id"`
	Categories     string    `gorm:"size:255;not null;default:''" json:"categories"`
	UpdatedBy      string    `gorm:"size:64" json:"updated_by"`
	UpdatedAt      time.Time `json:"updated_at"`
}

func (NotifySubscription) TableName() string { return "notify_subscriptions" }
