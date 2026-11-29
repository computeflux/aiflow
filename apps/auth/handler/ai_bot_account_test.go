package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/computeflux/auth/config"
	"github.com/gin-gonic/gin"
)

// botTokenRouter 只挂 bot token 端点，用于测试密钥校验分支（无需 DB）。
func botTokenRouter(h *Handler) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/internal/bot-token", h.BotToken)
	return r
}

func doBotTokenRequest(t *testing.T, r *gin.Engine, secret string) *httptest.ResponseRecorder {
	t.Helper()
	body := strings.NewReader(`{"channel":"telegram","platform_user_id":"123"}`)
	req := httptest.NewRequest(http.MethodPost, "/internal/bot-token", body)
	req.Header.Set("Content-Type", "application/json")
	if secret != "" {
		req.Header.Set("X-Bot-Token-Secret", secret)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// TestBotTokenDisabledWhenSecretUnset AUTH_BOT_TOKEN_SECRET 为空 -> 503。
func TestBotTokenDisabledWhenSecretUnset(t *testing.T) {
	h := &Handler{Cfg: &config.Config{}}
	r := botTokenRouter(h)
	w := doBotTokenRequest(t, r, "anything")
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want %d; body=%s", w.Code, http.StatusServiceUnavailable, w.Body.String())
	}
}

// TestBotTokenWrongSecret 密钥不匹配 -> 401。
func TestBotTokenWrongSecret(t *testing.T) {
	h := &Handler{Cfg: &config.Config{AuthBotTokenSecret: "s3cret"}}
	r := botTokenRouter(h)
	w := doBotTokenRequest(t, r, "wrong")
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d; body=%s", w.Code, http.StatusUnauthorized, w.Body.String())
	}
}
