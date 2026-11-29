// [workflow-fork] P2-2 unit tests for identity passthrough & role narrowing.

package workflow

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestWithIdentityAndFromContext(t *testing.T) {
	id := &Identity{UserID: "u-1", Roles: []string{"user", "board_approver"}, JWT: "jwt-token"}
	ctx := WithIdentity(context.Background(), id)

	got, err := IdentityFromContext(ctx)
	if err != nil {
		t.Fatalf("IdentityFromContext: %v", err)
	}
	if got != id {
		t.Fatalf("IdentityFromContext returned %v, want the injected identity", got)
	}
	if got.UserID != "u-1" || got.JWT != "jwt-token" || len(got.Roles) != 2 {
		t.Fatalf("identity fields mismatch: %+v", got)
	}
}

func TestFromContextMissing(t *testing.T) {
	// No identity injected → ErrNoIdentity (the explicit 未登录/缺 JWT path).
	got, err := IdentityFromContext(context.Background())
	if got != nil {
		t.Fatalf("expected nil identity, got %+v", got)
	}
	if !errors.Is(err, ErrNoIdentity) {
		t.Fatalf("expected ErrNoIdentity, got %v", err)
	}
	if !strings.Contains(err.Error(), "未登录/缺 JWT") {
		t.Fatalf("ErrNoIdentity message must explain 未登录/缺 JWT: %q", err)
	}

	// nil ctx must not panic.
	if _, err := IdentityFromContext(nil); !errors.Is(err, ErrNoIdentity) { //nolint:staticcheck
		t.Fatalf("nil ctx: expected ErrNoIdentity, got %v", err)
	}
}

func TestWithIdentityNilIsNoop(t *testing.T) {
	ctx := WithIdentity(context.Background(), nil)
	if _, err := IdentityFromContext(ctx); !errors.Is(err, ErrNoIdentity) {
		t.Fatalf("nil identity injection must yield ErrNoIdentity, got %v", err)
	}
}

func TestIdentityFromContextMissingJWT(t *testing.T) {
	ctx := WithIdentity(context.Background(), &Identity{UserID: "u-1", Roles: []string{"admin"}})
	got, err := IdentityFromContext(ctx)
	if got == nil {
		t.Fatal("expected identity to be returned alongside ErrNoJWT")
	}
	if !errors.Is(err, ErrNoJWT) {
		t.Fatalf("expected ErrNoJWT, got %v", err)
	}
	if !strings.Contains(err.Error(), "未登录/缺 JWT") {
		t.Fatalf("ErrNoJWT message must explain 未登录/缺 JWT: %q", err)
	}
}

func TestRequireIdentity(t *testing.T) {
	ctx := WithIdentity(context.Background(), &Identity{UserID: "u-1", JWT: "jwt"})
	id, err := RequireIdentity(ctx)
	if err != nil || id.UserID != "u-1" {
		t.Fatalf("RequireIdentity: %v %+v", err, id)
	}

	// Missing identity → explicit error, no panic.
	if _, err := RequireIdentity(context.Background()); !errors.Is(err, ErrNoIdentity) {
		t.Fatalf("expected ErrNoIdentity, got %v", err)
	}

	// Identity without user_id → explicit error mentioning 未登录/缺 JWT.
	ctx = WithIdentity(context.Background(), &Identity{JWT: "jwt"})
	if _, err := RequireIdentity(ctx); err == nil || !strings.Contains(err.Error(), "未登录/缺 JWT") {
		t.Fatalf("expected missing user_id error, got %v", err)
	}
}

func TestRequireRoleGranted(t *testing.T) {
	id := &Identity{UserID: "u-1", Roles: []string{"user", " admin ", "board_approver"}, JWT: "jwt"}
	if err := RequireRole(id, "admin"); err != nil {
		t.Fatalf("RequireRole(admin): %v", err)
	}
	if err := RequireRole(id, "board_approver"); err != nil {
		t.Fatalf("RequireRole(board_approver): %v", err)
	}
}

func TestRequireRoleDenied(t *testing.T) {
	id := &Identity{UserID: "u-1", Roles: []string{"user"}, JWT: "jwt"}
	err := RequireRole(id, "board_approver")
	if err == nil {
		t.Fatal("expected role denial")
	}
	msg := err.Error()
	for _, want := range []string{"越权", "board_approver"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("denial message must mention %q: %q", want, msg)
		}
	}
}

func TestRequireRoleNilIdentity(t *testing.T) {
	// nil identity → the explicit 未登录/缺 JWT sentinel, never a panic.
	err := RequireRole(nil, "admin")
	if !errors.Is(err, ErrNoIdentity) {
		t.Fatalf("expected ErrNoIdentity, got %v", err)
	}
	if !strings.Contains(err.Error(), "未登录/缺 JWT") {
		t.Fatalf("message must explain 未登录/缺 JWT: %q", err)
	}
}

func TestRequireRoleMissingJWT(t *testing.T) {
	id := &Identity{UserID: "u-1", Roles: []string{"admin"}}
	err := RequireRole(id, "admin")
	if !errors.Is(err, ErrNoJWT) {
		t.Fatalf("expected ErrNoJWT, got %v", err)
	}
}

func TestHasRole(t *testing.T) {
	id := &Identity{Roles: []string{"user", "admin"}}
	if !id.HasRole("admin") || id.HasRole("board_approver") {
		t.Fatal("HasRole mismatch")
	}
	var nilID *Identity
	if nilID.HasRole("admin") {
		t.Fatal("nil identity must not have any role")
	}
}

func TestRoleList(t *testing.T) {
	if got := strings.Join(roleList(nil), ","); got != "无" {
		t.Fatalf("empty roles should render 无, got %q", got)
	}
	if got := strings.Join(roleList([]string{" a ", "", "b"}), ","); got != "a,b" {
		t.Fatalf("roleList trim/filter failed: %q", got)
	}
}

// [workflow-fork] channel-native bot permission bits.
func TestRequireCanViewWrite(t *testing.T) {
	if err := RequireCanView(nil); !errors.Is(err, ErrNoIdentity) {
		t.Fatalf("nil identity: expected ErrNoIdentity, got %v", err)
	}
	if err := RequireCanWrite(nil); !errors.Is(err, ErrNoIdentity) {
		t.Fatalf("nil identity: expected ErrNoIdentity, got %v", err)
	}

	// Board / browser users (BotAccount=false) are unaffected.
	board := &Identity{UserID: "u-1", JWT: "jwt"}
	if err := RequireCanView(board); err != nil {
		t.Fatalf("board view: %v", err)
	}
	if err := RequireCanWrite(board); err != nil {
		t.Fatalf("board write: %v", err)
	}

	// Bot accounts are gated by their per-account bits.
	botView := &Identity{UserID: "bot:telegram:123", JWT: "jwt", BotAccount: true, CanView: true, CanWrite: false}
	if err := RequireCanView(botView); err != nil {
		t.Fatalf("bot view: %v", err)
	}
	werr := RequireCanWrite(botView)
	if werr == nil || !strings.Contains(werr.Error(), "can_write=false") {
		t.Fatalf("bot write denial must mention can_write=false: %v", werr)
	}

	botNoView := &Identity{UserID: "bot:telegram:123", JWT: "jwt", BotAccount: true, CanView: false, CanWrite: true}
	verr := RequireCanView(botNoView)
	if verr == nil || !strings.Contains(verr.Error(), "can_view=false") {
		t.Fatalf("bot view denial must mention can_view=false: %v", verr)
	}
	if err := RequireCanWrite(botNoView); err != nil {
		t.Fatalf("bot write with can_write=true: %v", err)
	}
}

func TestIdentityErrorContext(t *testing.T) {
	if err := IdentityErrorFromContext(context.Background()); err != nil {
		t.Fatalf("empty ctx: %v", err)
	}
	if ctx := WithIdentityError(context.Background(), nil); IdentityErrorFromContext(ctx) != nil {
		t.Fatal("nil error must not be stored")
	}

	ctx := WithIdentityError(context.Background(), ErrBotAccountUnregistered)
	if _, err := RequireIdentity(ctx); !errors.Is(err, ErrBotAccountUnregistered) {
		t.Fatalf("RequireIdentity must surface the resolver error, got %v", err)
	}

	// A real identity must not hide a resolver error: the error wins so the
	// user is told to register the account instead of hitting an opaque 401.
	ctx = WithIdentityError(ctx, ErrBotAccountUnregistered)
	ctx = WithIdentity(ctx, &Identity{UserID: "u-1", JWT: "jwt"})
	if _, err := RequireIdentity(ctx); !errors.Is(err, ErrBotAccountUnregistered) {
		t.Fatalf("resolver error must win over injected identity, got %v", err)
	}
}
