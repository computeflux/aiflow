// [workflow-fork] 渠道原生 bot 身份解析：telegram / X 等平台发送者
//   平台用户 → POST ${AUTH_URL}/internal/bot-token → workflow Identity
//
// 浏览器 / board 用户的身份由 JWT（apps/auth JWKS 验签）决定；渠道原生
// 发送者没有浏览器会话，因此由 apps/auth 的 bot 账号表（/ops/ai-bots）签发
// 一枚等价 JWT，并携带该账号的 can_view / can_write 权限位：
//
//	{"token":"...","expires_at":"RFC3339","subject":"bot:telegram:123",
//	 "roles":["user"],"can_view":true,"can_write":false}
//
// 未登记 / 已停用账号返回 404（或 403），Resolve 转成
// ErrBotAccountUnregistered，由 runTurn 写入 context（WithIdentityError），
// 工具侧 RequireIdentity 原样返回，避免退化成「no user token」。
//
// 身份链路（权限不放大）：
//
//	channel sender → runTurn botTurnResolver → Resolve → WithIdentity(ctx)
//	   └─ pkg/tools/workflow/* RequireCanView / RequireCanWrite
//	        └─ workflow.Client 带 bot JWT 调 workflow-api
//	             └─ apps/auth 验签（bot 账号权限在签发时已收窄）

package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	// EnvAuthURL is the auth service base URL (root .env / compose env_file).
	EnvAuthURL = "AUTH_URL"
	// EnvAuthBotTokenSecret authenticates ai-flow to the internal
	// bot-token endpoint (header X-Bot-Token-Secret).
	EnvAuthBotTokenSecret = "AUTH_BOT_TOKEN_SECRET"

	// botTokenTimeout bounds one bot-token request.
	botTokenTimeout = 5 * time.Second
	// botTokenCacheSlack keeps a cached token out of its last minute so a
	// tool call never starts with an about-to-expire token.
	botTokenCacheSlack = 60 * time.Second
	// botTokenCacheTTL caps how long a resolved identity is reused, so an
	// admin disabling an account / turning off can_view/can_write takes effect
	// within ~30s instead of waiting for the full access-token TTL.
	botTokenCacheTTL = 30 * time.Second
	// botTokenPath is the auth service internal endpoint.
	botTokenPath = "/internal/bot-token"
	// botTokenBodyLimit caps the auth response body we read.
	botTokenBodyLimit = 64 << 10
)

// botTokenCache is one cached identity plus its local expiry (expires_at - slack).
type botTokenCache struct {
	identity  *Identity
	expiresAt time.Time
}

// BotIdentityResolver exchanges a channel-native platform sender for a
// workflow Identity via the auth service. It is safe for concurrent use; the
// token cache is guarded by mu and keyed by channel + platform user id.
type BotIdentityResolver struct {
	authURL string
	secret  string
	client  *http.Client
	mu      sync.Mutex
	cache   map[string]botTokenCache
}

// NewBotIdentityResolver builds a resolver. Either argument empty (after
// trimming) disables bot identity resolution and returns nil.
func NewBotIdentityResolver(authURL, secret string) *BotIdentityResolver {
	authURL = strings.TrimRight(strings.TrimSpace(authURL), "/")
	secret = strings.TrimSpace(secret)
	if authURL == "" || secret == "" {
		return nil
	}
	return &BotIdentityResolver{
		authURL: authURL,
		secret:  secret,
		client:  &http.Client{Timeout: botTokenTimeout},
		cache:   make(map[string]botTokenCache),
	}
}

// NewBotIdentityResolverFromEnv reads AUTH_URL / AUTH_BOT_TOKEN_SECRET from the
// process environment (pkg/workflow/config.go merges the root .env at startup).
func NewBotIdentityResolverFromEnv() *BotIdentityResolver {
	return NewBotIdentityResolver(os.Getenv(EnvAuthURL), os.Getenv(EnvAuthBotTokenSecret))
}

// botTokenResponse mirrors the auth /internal/bot-token 200 payload.
type botTokenResponse struct {
	Token     string   `json:"token"`
	ExpiresAt string   `json:"expires_at"`
	Subject   string   `json:"subject"`
	Roles     []string `json:"roles"`
	CanView   bool     `json:"can_view"`
	CanWrite  bool     `json:"can_write"`
}

// Resolve turns (channel, platform user id) into a bot Identity. The channel
// is lowercased/trimmed; a leading "<channel>:" prefix on the user id is
// stripped ("telegram:123" → "123").
//
// Errors:
//   - empty inputs → descriptive error;
//   - 404 / 403 → wrapped ErrBotAccountUnregistered with channel/id context;
//   - other non-2xx / transport failures → descriptive error;
//   - 200 with a malformed payload → descriptive error (never a half identity).
func (r *BotIdentityResolver) Resolve(ctx context.Context, channel, platformUserID string) (*Identity, error) {
	if r == nil {
		return nil, fmt.Errorf("workflow bot identity: resolver not configured (set %s and %s)", EnvAuthURL, EnvAuthBotTokenSecret)
	}

	channel = strings.ToLower(strings.TrimSpace(channel))
	platformUserID = strings.TrimSpace(platformUserID)
	if channel == "" || platformUserID == "" {
		return nil, fmt.Errorf("workflow bot identity: empty channel (%q) or platform_user_id (%q)", channel, platformUserID)
	}

	// Normalize "telegram:123" → "123" (case-insensitive prefix).
	prefix := channel + ":"
	if strings.HasPrefix(strings.ToLower(platformUserID), prefix) {
		platformUserID = strings.TrimSpace(platformUserID[len(prefix):])
	}
	if platformUserID == "" {
		return nil, fmt.Errorf("workflow bot identity: empty platform_user_id after stripping %q prefix (channel=%s)", prefix, channel)
	}

	cacheKey := channel + "\x00" + platformUserID
	now := time.Now()

	r.mu.Lock()
	if cached, ok := r.cache[cacheKey]; ok {
		if now.Before(cached.expiresAt) {
			id := cloneIdentity(cached.identity)
			r.mu.Unlock()
			return id, nil
		}
		delete(r.cache, cacheKey)
	}
	r.mu.Unlock()

	body, err := json.Marshal(map[string]string{
		"channel":          channel,
		"platform_user_id": platformUserID,
	})
	if err != nil {
		return nil, fmt.Errorf("workflow bot identity: encode request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.authURL+botTokenPath, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("workflow bot identity: new request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Bot-Token-Secret", r.secret)

	resp, err := r.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("workflow bot identity: auth request failed (channel=%s platform_user_id=%s): %w", channel, platformUserID, err)
	}
	defer resp.Body.Close()

	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, botTokenBodyLimit))
	if readErr != nil {
		return nil, fmt.Errorf("workflow bot identity: read auth response (status=%d): %w", resp.StatusCode, readErr)
	}

	switch {
	case resp.StatusCode == http.StatusOK:
		// handled below
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusForbidden:
		return nil, fmt.Errorf("%w (channel=%s platform_user_id=%s)", ErrBotAccountUnregistered, channel, platformUserID)
	default:
		return nil, fmt.Errorf("workflow bot identity: auth %s returned HTTP %d (channel=%s platform_user_id=%s): %s",
			botTokenPath, resp.StatusCode, channel, platformUserID, snippet(raw))
	}

	var tr botTokenResponse
	if err := json.Unmarshal(raw, &tr); err != nil {
		return nil, fmt.Errorf("workflow bot identity: decode auth response: %w", err)
	}
	if strings.TrimSpace(tr.Token) == "" || strings.TrimSpace(tr.Subject) == "" {
		return nil, fmt.Errorf("workflow bot identity: auth returned invalid payload (empty token/subject; channel=%s platform_user_id=%s)", channel, platformUserID)
	}

	id := &Identity{
		UserID:     strings.TrimSpace(tr.Subject),
		Roles:      append([]string(nil), tr.Roles...),
		JWT:        strings.TrimSpace(tr.Token),
		BotAccount: true,
		CanView:    tr.CanView,
		CanWrite:   tr.CanWrite,
	}

	// Cache until min(expires_at - slack, now + 30s). The short cap keeps
	// permission/disable changes in /ops/ai-bots responsive. An unparsable /
	// already-expiring token is simply not cached (a fresh resolve per call is
	// still correct).
	if expiresAt, perr := time.Parse(time.RFC3339, strings.TrimSpace(tr.ExpiresAt)); perr == nil {
		until := expiresAt.Add(-botTokenCacheSlack)
		if capUntil := now.Add(botTokenCacheTTL); capUntil.Before(until) {
			until = capUntil
		}
		if until.After(now) {
			r.mu.Lock()
			r.cache[cacheKey] = botTokenCache{identity: cloneIdentity(id), expiresAt: until}
			r.mu.Unlock()
		}
	}

	return id, nil
}

// cloneIdentity returns a defensive copy (roles slice included) so cached and
// returned identities never share mutable state.
func cloneIdentity(id *Identity) *Identity {
	if id == nil {
		return nil
	}
	out := *id
	out.Roles = append([]string(nil), id.Roles...)
	return &out
}
