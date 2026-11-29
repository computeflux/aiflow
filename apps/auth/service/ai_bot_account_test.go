package service

import (
	"reflect"
	"testing"
)

// TestNormalizePlatformUserID 剥离渠道前缀：telegram:123 -> 123。
func TestNormalizePlatformUserID(t *testing.T) {
	cases := []struct {
		channel string
		input   string
		want    string
	}{
		{"telegram", "telegram:123", "123"},
		{"telegram", "  telegram:456  ", "456"},
		{"telegram", "123", "123"},
		{"telegram", "123:456", "123:456"}, // 非渠道前缀不动
		{"", "telegram:123", "telegram:123"},
	}
	for _, c := range cases {
		if got := normalizePlatformUserID(c.channel, c.input); got != c.want {
			t.Errorf("normalizePlatformUserID(%q, %q) = %q, want %q", c.channel, c.input, got, c.want)
		}
	}
}

// TestNormalizeChannel 渠道名去空格 + 小写。
func TestNormalizeChannel(t *testing.T) {
	if got := normalizeChannel(" Telegram "); got != "telegram" {
		t.Fatalf("normalizeChannel = %q, want telegram", got)
	}
}

// TestParseRoles 逗号分隔解析：去空格、去重、丢弃空项。
func TestParseRoles(t *testing.T) {
	got := ParseRoles(" admin, bot , bot ,,user ")
	want := []string{"admin", "bot", "user"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ParseRoles = %v, want %v", got, want)
	}
	if len(ParseRoles("")) != 0 {
		t.Fatal("ParseRoles empty should return empty slice")
	}
}

// TestJoinRoles 拼接：去空格、去重、丢弃空项。
func TestJoinRoles(t *testing.T) {
	got := JoinRoles([]string{" admin", "bot", "bot", "", "user "})
	if got != "admin,bot,user" {
		t.Fatalf("JoinRoles = %q, want admin,bot,user", got)
	}
	if got := JoinRoles(nil); got != "" {
		t.Fatalf("JoinRoles(nil) = %q, want empty", got)
	}
}

// TestDefaultBotSubject 默认 subject 形如 bot:<channel>:<platform_user_id>。
func TestDefaultBotSubject(t *testing.T) {
	if got := defaultBotSubject("telegram", "123"); got != "bot:telegram:123" {
		t.Fatalf("defaultBotSubject = %q", got)
	}
}
