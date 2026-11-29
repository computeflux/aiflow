package handler

import (
	"crypto/subtle"
	"errors"
	"net/http"
	"time"

	"github.com/computeflux/auth/service"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// ListAIBots GET /ai-bots（?channel= 精确过滤，?q= 模糊匹配）
func (h *Handler) ListAIBots(c *gin.Context) {
	items, err := h.Bots.List(c.Query("channel"), c.Query("q"))
	if err != nil {
		respondErr(c, err)
		return
	}
	views := make([]service.BotAccountView, 0, len(items))
	for i := range items {
		views = append(views, service.View(&items[i]))
	}
	c.JSON(http.StatusOK, gin.H{"items": views})
}

// CreateAIBot POST /ai-bots
func (h *Handler) CreateAIBot(c *gin.Context) {
	var in service.CreateAIBotInput
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
		return
	}
	acc, err := h.Bots.Create(in)
	if err != nil {
		respondBotErr(c, err)
		return
	}
	c.JSON(http.StatusCreated, service.View(acc))
}

// UpdateAIBot PUT /ai-bots/:id（partial update）
func (h *Handler) UpdateAIBot(c *gin.Context) {
	var in service.UpdateAIBotInput
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
		return
	}
	acc, err := h.Bots.Update(c.Param("id"), in)
	if err != nil {
		respondBotErr(c, err)
		return
	}
	c.JSON(http.StatusOK, service.View(acc))
}

// DeleteAIBot DELETE /ai-bots/:id
func (h *Handler) DeleteAIBot(c *gin.Context) {
	if err := h.Bots.Delete(c.Param("id")); err != nil {
		respondBotErr(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

type botTokenRequest struct {
	Channel        string `json:"channel"`
	PlatformUserID string `json:"platform_user_id"`
}

// BotToken POST /internal/bot-token（内部端点，不挂在 RequireAdmin 下）。
// 用共享密钥校验后为已登记的 bot 渠道路由账号签发 access token。
func (h *Handler) BotToken(c *gin.Context) {
	if h.Cfg == nil || h.Cfg.AuthBotTokenSecret == "" {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "bot token endpoint disabled (AUTH_BOT_TOKEN_SECRET unset)"})
		return
	}
	if subtle.ConstantTimeCompare(
		[]byte(c.GetHeader("X-Bot-Token-Secret")),
		[]byte(h.Cfg.AuthBotTokenSecret),
	) != 1 {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "invalid bot token secret"})
		return
	}
	var req botTokenRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
		return
	}
	acc, err := h.Bots.Resolve(req.Channel, req.PlatformUserID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.JSON(http.StatusNotFound, gin.H{
				"error": "bot account not registered or disabled",
				"code":  "bot_account_unregistered",
			})
			return
		}
		respondErr(c, err)
		return
	}
	roles := service.ParseRoles(acc.RolesCSV)
	token, _, expiresAt, err := h.Signer.Issue(acc.Subject, roles, "", "")
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"token":      token,
		"expires_at": expiresAt.UTC().Format(time.RFC3339),
		"subject":    acc.Subject,
		"roles":      roles,
		"can_view":   acc.CanView,
		"can_write":  acc.CanWrite,
	})
}

// respondBotErr 统一 bot 账号错误：缺记录 404，其余交给 respondErr。
func respondBotErr(c *gin.Context, err error) {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		c.JSON(http.StatusNotFound, gin.H{"error": "bot account not found"})
		return
	}
	respondErr(c, err)
}
