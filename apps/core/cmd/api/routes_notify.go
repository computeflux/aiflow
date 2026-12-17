package main

import (
	"errors"
	"net/http"
	"sort"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/wetee/ai-workflow/internal/authn"
	"github.com/wetee/ai-workflow/internal/db"
	"github.com/wetee/ai-workflow/internal/notify"
	"gorm.io/gorm"
)

// registerNotifyRoutes 消息订阅管理（ops/ai-bots 渠道账号 → 订阅哪些看板事件消息类别）。
//
// notify_subscriptions 是 core 自有表（internal/db/models_notify.go）：
// 无记录 = 收全部（默认，向后兼容）；记录 categories 为逗号分隔子集
// （error=执行错误 / review=需要审批 / decision=审批决策 / done=卡片完成）。
// 仅 admin 可读写；Telegram 通知器 60s 缓存读取（UI 改动 ≤60s 生效）。
func registerNotifyRoutes(
	r *gin.Engine,
	database *db.DB,
	requireAuth func() gin.HandlerFunc,
	requireRole func(roles ...string) gin.HandlerFunc,
) {
	requireAdmin := requireRole("admin")

	// 订阅列表（前端与 ai-bots 账号 join 展示；无记录的账号 = 收全部）。
	r.GET("/notify/subscriptions", requireAuth(), requireAdmin, func(ctx *gin.Context) {
		var subs []db.NotifySubscription
		if err := database.WithContext(ctx).Order("platform_user_id").Find(&subs).Error; err != nil {
			ctx.JSON(http.StatusInternalServerError, serverError(database, "notify-subscriptions", err))
			return
		}
		ctx.JSON(http.StatusOK, gin.H{"subscriptions": subs})
	})

	// 保存某渠道账号的订阅（upsert）：categories 空数组 = 删记录 = 恢复默认（收全部）。
	r.PUT("/notify/subscriptions/:chat", requireAuth(), requireAdmin, func(ctx *gin.Context) {
		chat := strings.TrimSpace(ctx.Param("chat"))
		if chat == "" || len(chat) > 128 {
			ctx.JSON(http.StatusBadRequest, gin.H{"error": "chat 非法"})
			return
		}
		var body struct {
			Channel    string   `json:"channel"`
			Categories []string `json:"categories"`
		}
		if err := ctx.ShouldBindJSON(&body); err != nil {
			ctx.JSON(http.StatusBadRequest, gin.H{"error": "请求体非法"})
			return
		}
		channel := strings.TrimSpace(body.Channel)
		if channel == "" {
			channel = "telegram"
		}
		// 类别白名单校验（去重 + 排序，存储稳定）。
		seen := map[string]bool{}
		var cats []string
		for _, c := range body.Categories {
			c = strings.TrimSpace(c)
			if c == "" || seen[c] {
				continue
			}
			switch c {
			case notify.CategoryError, notify.CategoryReview, notify.CategoryDecision, notify.CategoryDone:
			default:
				ctx.JSON(http.StatusBadRequest, gin.H{"error": "未知消息类别: " + c})
				return
			}
			seen[c] = true
			cats = append(cats, c)
		}
		sort.Strings(cats)
		actor := authn.ActorOrDefault(ctx, "board")
		tx := database.WithContext(ctx)

		if len(cats) == 0 {
			// 空订阅 = 恢复默认（收全部）：删记录。
			if err := tx.Where("channel = ? AND platform_user_id = ?", channel, chat).
				Delete(&db.NotifySubscription{}).Error; err != nil {
				ctx.JSON(http.StatusInternalServerError, serverError(database, "notify-subscriptions", err))
				return
			}
			ctx.JSON(http.StatusOK, gin.H{"ok": true, "deleted": true})
			return
		}

		var sub db.NotifySubscription
		err := tx.Where("channel = ? AND platform_user_id = ?", channel, chat).First(&sub).Error
		switch {
		case errors.Is(err, gorm.ErrRecordNotFound):
			sub = db.NotifySubscription{Channel: channel, PlatformUserID: chat}
		case err != nil:
			ctx.JSON(http.StatusInternalServerError, serverError(database, "notify-subscriptions", err))
			return
		}
		sub.Categories = strings.Join(cats, ",")
		sub.UpdatedBy = actor
		if err := tx.Save(&sub).Error; err != nil {
			ctx.JSON(http.StatusInternalServerError, serverError(database, "notify-subscriptions", err))
			return
		}
		ctx.JSON(http.StatusOK, gin.H{"ok": true, "subscription": sub})
	})
}
