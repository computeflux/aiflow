// [workflow-fork] 渠道原生 bot 身份解析单元测试（httptest 模拟 auth
// /internal/bot-token）。

package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestNewBotIdentityResolverDisabled(t *testing.T) {
	if r := NewBotIdentityResolver("", "secret"); r != nil {
		t.Fatal("empty auth url must disable the resolver")
	}
	if r := NewBotIdentityResolver("http://auth", "  "); r != nil {
		t.Fatal("empty secret must disable the resolver")
	}
	var nilResolver *BotIdentityResolver
	if _, err := nilResolver.Resolve(context.Background(), "telegram", "123"); err == nil {
		t.Fatal("nil resolver must return an error")
	}
}

func TestBotIdentityResolveSuccess(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		if r.Method != http.MethodPost || r.URL.Path != "/internal/bot-token" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("X-Bot-Token-Secret"); got != "bot-secret" {
			t.Errorf("X-Bot-Token-Secret = %q", got)
		}
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		if body["channel"] != "telegram" || body["platform_user_id"] != "123" {
			t.Errorf("request body = %#v", body)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"token":"bot-jwt",
			"expires_at":"` + time.Now().Add(time.Hour).UTC().Format(time.RFC3339) + `",
			"subject":"bot:telegram:123",
			"roles":["user"],
			"can_view":true,
			"can_write":false
		}`))
	}))
	defer srv.Close()

	r := NewBotIdentityResolver(srv.URL+"/", " bot-secret ")
	if r == nil {
		t.Fatal("resolver should be enabled")
	}

	id, err := r.Resolve(context.Background(), " TELEGRAM ", " telegram:123 ")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if id.UserID != "bot:telegram:123" || id.JWT != "bot-jwt" {
		t.Fatalf("identity = %+v", id)
	}
	if !id.BotAccount || !id.CanView || id.CanWrite {
		t.Fatalf("permission bits = %+v", id)
	}
	if len(id.Roles) != 1 || id.Roles[0] != "user" {
		t.Fatalf("roles = %#v", id.Roles)
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("auth calls = %d, want 1", got)
	}

	// Second resolve must hit the in-memory cache (no extra HTTP).
	id2, err := r.Resolve(context.Background(), "telegram", "123")
	if err != nil {
		t.Fatalf("cached Resolve: %v", err)
	}
	if id2.UserID != id.UserID || !id2.BotAccount || !id2.CanView {
		t.Fatalf("cached identity = %+v", id2)
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("cache miss: auth calls = %d, want 1", got)
	}
	// Cached identities are defensive copies.
	id2.Roles[0] = "mutated"
	if id.Roles[0] != "user" {
		t.Fatal("cache must return a copy of the roles slice")
	}
}

func TestBotIdentityResolveUnregistered(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusForbidden} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"error":"bot account not registered or disabled","code":"bot_account_unregistered"}`))
		}))

		r := NewBotIdentityResolver(srv.URL, "secret")
		_, err := r.Resolve(context.Background(), "telegram", "123")
		if !errors.Is(err, ErrBotAccountUnregistered) {
			t.Errorf("status %d: expected ErrBotAccountUnregistered, got %v", status, err)
		}
		if err != nil && (!strings.Contains(err.Error(), "telegram") || !strings.Contains(err.Error(), "123")) {
			t.Errorf("status %d: error must carry channel/id context: %v", status, err)
		}
		srv.Close()
	}
}

func TestBotIdentityResolveServerError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"boom"}`))
	}))
	defer srv.Close()

	r := NewBotIdentityResolver(srv.URL, "secret")
	_, err := r.Resolve(context.Background(), "telegram", "123")
	if err == nil {
		t.Fatal("expected error for HTTP 500")
	}
	if errors.Is(err, ErrBotAccountUnregistered) {
		t.Fatalf("HTTP 500 must not map to unregistered: %v", err)
	}
	if !strings.Contains(err.Error(), "500") || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("error must include status and body snippet: %v", err)
	}
}

func TestBotIdentityResolveEmptyInputs(t *testing.T) {
	r := NewBotIdentityResolver("http://auth.invalid", "secret")
	for _, tc := range [][2]string{{"", "123"}, {"telegram", ""}, {"telegram", "telegram:"}} {
		if _, err := r.Resolve(context.Background(), tc[0], tc[1]); err == nil {
			t.Fatalf("channel=%q id=%q: expected error", tc[0], tc[1])
		}
	}
}

func TestBotIdentityResolveInvalidPayload(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"token":"","subject":""}`))
	}))
	defer srv.Close()

	r := NewBotIdentityResolver(srv.URL, "secret")
	if _, err := r.Resolve(context.Background(), "telegram", "123"); err == nil {
		t.Fatal("empty token/subject must be rejected")
	}
}

func TestBotIdentityResolveNotCachedWhenExpiringSoon(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		_, _ = w.Write([]byte(`{
			"token":"bot-jwt",
			"expires_at":"` + time.Now().Add(10*time.Second).UTC().Format(time.RFC3339) + `",
			"subject":"bot:telegram:123",
			"can_view":true
		}`))
	}))
	defer srv.Close()

	r := NewBotIdentityResolver(srv.URL, "secret")
	for i := 0; i < 2; i++ {
		if _, err := r.Resolve(context.Background(), "telegram", "123"); err != nil {
			t.Fatalf("Resolve: %v", err)
		}
	}
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Fatalf("a token inside the 60s slack must not be cached; calls = %d", got)
	}
}
