package notify

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"
)

// tgCapture 线程安全捕获 sendMessage 请求（handler 在独立 goroutine）。
type tgCapture struct {
	mu   sync.Mutex
	list []tgCaptured
}

type tgCaptured struct {
	path   string
	chatID any
	text   string
}

func (c *tgCapture) add(x tgCaptured) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.list = append(c.list, x)
}

func (c *tgCapture) all() []tgCaptured {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]tgCaptured, len(c.list))
	copy(out, c.list)
	return out
}

// tgTestServer 模拟 Telegram Bot API：ok=false 时返回 400 ok:false。
func tgTestServer(t *testing.T, ok bool, cap *tgCapture) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ChatID any    `json:"chat_id"`
			Text   string `json:"text"`
		}
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &body)
		cap.add(tgCaptured{path: r.URL.Path, chatID: body.ChatID, text: body.Text})
		w.Header().Set("Content-Type", "application/json")
		if ok {
			_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":1}}`))
		} else {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"ok":false,"description":"Bad Request: chat not found"}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// newTelegram 构造测试用 Telegram（apiURL 指向 httptest；同包直接建结构体）。
// 收件人由 fetch 提供（模拟 DB 解析结果）。
func newTelegram(token string, apiURL string) *Telegram {
	return &Telegram{
		token:  token,
		apiURL: apiURL,
		client: &http.Client{Timeout: 5 * time.Second},
	}
}

func TestTelegramSendAlertToAllRecipients(t *testing.T) {
	var cap tgCapture
	srv := tgTestServer(t, true, &cap)
	tg := newTelegram("tok", srv.URL)
	tg.fetch = func() ([]tgRecipient, error) {
		return []tgRecipient{{chat: "6089322981"}, {chat: "@mychannel"}}, nil
	}

	err := tg.SendAlert(context.Background(), Alert{Title: "卡片完成：X", Body: "工作项 wi-1 已上线", Level: "info"})
	if err != nil {
		t.Fatalf("SendAlert: %v", err)
	}
	got := cap.all()
	if len(got) != 2 {
		t.Fatalf("expected 2 sends (2 recipients), got %d: %+v", len(got), got)
	}
	// JSON 解码后数字 → float64；@username 原样
	if got[0].chatID != float64(6089322981) {
		t.Errorf("chat_id[0] = %#v, want number 6089322981", got[0].chatID)
	}
	if got[1].chatID != "@mychannel" {
		t.Errorf("chat_id[1] = %#v, want @mychannel", got[1].chatID)
	}
	if !strings.Contains(got[0].text, "[INFO] 卡片完成：X") || !strings.Contains(got[0].text, "工作项 wi-1 已上线") {
		t.Errorf("alert text = %q", got[0].text)
	}
	if !strings.HasPrefix(got[0].path, "/bottok/sendMessage") {
		t.Errorf("path = %q", got[0].path)
	}
}

func TestTelegramSendAggregatesFailures(t *testing.T) {
	var cap tgCapture
	srv := tgTestServer(t, false, &cap) // 一律 ok:false
	tg := newTelegram("tok", srv.URL)
	tg.fetch = func() ([]tgRecipient, error) {
		return []tgRecipient{{chat: "111"}, {chat: "222"}}, nil
	}
	err := tg.SendAlert(context.Background(), Alert{Title: "t", Body: "b", Level: "critical"})
	if err == nil || !strings.Contains(err.Error(), "chat not found") {
		t.Fatalf("expected aggregated failure, got %v", err)
	}
	if len(cap.all()) != 2 {
		t.Errorf("both chats should be attempted, got %d", len(cap.all()))
	}
}

func TestTelegramApprovalFormats(t *testing.T) {
	var cap tgCapture
	srv := tgTestServer(t, true, &cap)
	tg := newTelegram("tok", srv.URL)
	tg.fetch = func() ([]tgRecipient, error) { return []tgRecipient{{chat: "1"}}, nil }
	ctx := context.Background()

	exp := time.Date(2026, 12, 16, 15, 0, 0, 0, time.UTC)
	if err := tg.SendApproval(ctx, ApprovalNotice{ApprovalNo: "APR-1", Kind: "skill_release", Subject: "上线 X", Proposer: "evolve-driver", ExpiresAt: exp, Summary: "diff 摘要"}); err != nil {
		t.Fatal(err)
	}
	if err := tg.SendApproval(ctx, ApprovalNotice{ApprovalNo: "APR-1", Kind: "skill_release", Subject: "上线 X", Status: "approved", Approver: "wetee"}); err != nil {
		t.Fatal(err)
	}
	if err := tg.SendApproval(ctx, ApprovalNotice{ApprovalNo: "APR-2", Kind: "skill_release", Subject: "Y", Expired: true}); err != nil {
		t.Fatal(err)
	}
	got := cap.all()
	if len(got) != 3 {
		t.Fatalf("expected 3 sends, got %d", len(got))
	}
	if !strings.Contains(got[0].text, "🔔 需要审批：上线 X") || !strings.Contains(got[0].text, "APR-1") || !strings.Contains(got[0].text, "diff 摘要") {
		t.Errorf("new approval text = %q", got[0].text)
	}
	if !strings.Contains(got[1].text, "✅ 审批单 APR-1") || !strings.Contains(got[1].text, "approved") {
		t.Errorf("decision text = %q", got[1].text)
	}
	if !strings.Contains(got[2].text, "⚠️ 审批单超时失效 APR-2") {
		t.Errorf("expired text = %q", got[2].text)
	}
}

func TestTelegramTruncatesLongText(t *testing.T) {
	var cap tgCapture
	srv := tgTestServer(t, true, &cap)
	tg := newTelegram("tok", srv.URL)
	tg.fetch = func() ([]tgRecipient, error) { return []tgRecipient{{chat: "1"}}, nil }
	if err := tg.SendAgentLog(context.Background(), strings.Repeat("长", telegramMaxLen+100)); err != nil {
		t.Fatal(err)
	}
	if n := len([]rune(cap.all()[0].text)); n > telegramMaxLen+1 {
		t.Errorf("text not truncated: %d runes", n)
	}
}

func TestNewTelegramConfigFallback(t *testing.T) {
	// 无 token → nil
	t.Setenv("NOTIFY_TELEGRAM_TOKEN", "")
	t.Setenv("PICOCLAW_CHANNELS_TELEGRAM_TOKEN", "")
	if got := NewTelegram(nil); got != nil {
		t.Errorf("no token should yield nil, got %+v", got)
	}
	// 有 token（回退 ai-flow）但无 DB → nil（收件人只能从账号表解析）
	t.Setenv("PICOCLAW_CHANNELS_TELEGRAM_TOKEN", "flow-token")
	if got := NewTelegram(nil); got != nil {
		t.Errorf("nil db should yield nil, got %+v", got)
	}
	// token + DB → 非 nil，token 回退生效，fetch 已接
	got := NewTelegram(&gorm.DB{})
	if got == nil {
		t.Fatal("token + db should yield Telegram notifier")
	}
	if got.token != "flow-token" {
		t.Errorf("token fallback failed: %q", got.token)
	}
	if got.fetch == nil {
		t.Error("fetch should be set when db provided")
	}
}

// fakeNotifier 记录调用；fail=true 时返回错误。
type fakeNotifier struct {
	fail  bool
	calls int
}

func (f *fakeNotifier) SendAlert(context.Context, Alert) error {
	f.calls++
	if f.fail {
		return errors.New("boom")
	}
	return nil
}
func (f *fakeNotifier) SendApproval(context.Context, ApprovalNotice) error {
	f.calls++
	if f.fail {
		return errors.New("boom")
	}
	return nil
}
func (f *fakeNotifier) SendAgentLog(context.Context, string) error {
	f.calls++
	if f.fail {
		return errors.New("boom")
	}
	return nil
}

func TestFanoutTriesAllAndAggregates(t *testing.T) {
	a, b := &fakeNotifier{}, &fakeNotifier{fail: true}
	f := &fanout{senders: []Notifier{a, b}}
	err := f.SendApproval(context.Background(), ApprovalNotice{ApprovalNo: "X"})
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("expected aggregated error, got %v", err)
	}
	if a.calls != 1 || b.calls != 1 {
		t.Errorf("both targets should be attempted: a=%d b=%d", a.calls, b.calls)
	}
	if err := f.SendAlert(context.Background(), Alert{}); err == nil {
		t.Error("expected error from failing target")
	}
	if err := f.SendAgentLog(context.Background(), "m"); err == nil {
		t.Error("expected error from failing target")
	}
}

func TestTelegramRecipientsCache(t *testing.T) {
	var cap tgCapture
	srv := tgTestServer(t, true, &cap)
	tg := newTelegram("tok", srv.URL)
	calls := 0
	tg.fetch = func() ([]tgRecipient, error) {
		calls++
		return []tgRecipient{{chat: "111"}, {chat: "999"}}, nil // 无记录 = 收全部
	}
	ctx := context.Background()
	if err := tg.SendAlert(ctx, Alert{Title: "a", Body: "b", Level: "info"}); err != nil {
		t.Fatal(err)
	}
	if err := tg.SendAlert(ctx, Alert{Title: "c", Body: "d", Level: "info"}); err != nil {
		t.Fatal(err)
	}
	got := cap.all()
	if len(got) != 4 { // 2 收件人 × 2 次发送
		t.Fatalf("expected 4 sends, got %d: %+v", len(got), got)
	}
	if got[0].chatID != float64(111) || got[1].chatID != float64(999) {
		t.Errorf("recipients = %v, %v (want 111 then 999)", got[0].chatID, got[1].chatID)
	}
	if calls != 1 {
		t.Errorf("fetch should be cached within TTL: calls=%d", calls)
	}
}

// 收件人解析失败（DB 抖动）→ 不发送、返回错误（无静态兜底，避免误发）。
func TestTelegramFetchErrorSkipsSend(t *testing.T) {
	var cap tgCapture
	srv := tgTestServer(t, true, &cap)
	tg := newTelegram("tok", srv.URL)
	tg.fetch = func() ([]tgRecipient, error) { return nil, errors.New("db down") }
	if err := tg.SendAlert(context.Background(), Alert{Title: "t", Body: "b", Level: "warning"}); err == nil {
		t.Error("expected error when recipient resolution fails")
	}
	if len(cap.all()) != 0 {
		t.Errorf("no sends expected, got %+v", cap.all())
	}
}

func TestTelegramNoRecipients(t *testing.T) {
	var cap tgCapture
	srv := tgTestServer(t, true, &cap)
	tg := newTelegram("tok", srv.URL)
	tg.fetch = func() ([]tgRecipient, error) { return nil, nil } // 账号表为空
	if err := tg.SendAlert(context.Background(), Alert{Title: "t", Body: "b"}); err == nil {
		t.Error("expected error when no recipients")
	}
	if len(cap.all()) != 0 {
		t.Errorf("no sends expected, got %d", len(cap.all()))
	}
}

// 订阅类别过滤：有记录按勾选子集收；无记录 / 空子集 / 未分类消息 → 收全部。
func TestTelegramCategoryFiltering(t *testing.T) {
	var cap tgCapture
	srv := tgTestServer(t, true, &cap)
	tg := newTelegram("tok", srv.URL)
	tg.fetch = func() ([]tgRecipient, error) {
		return []tgRecipient{
			{chat: "900"}, // 无记录（如群聊账号）→ 收全部
			{chat: "111", hasRow: true, cats: map[string]bool{"error": true}},
			{chat: "222", hasRow: true, cats: map[string]bool{"done": true}},
			{chat: "333", hasRow: true}, // 有记录但子集空 → 收全部
			{chat: "444"},               // 无记录 → 收全部
		}, nil
	}
	ctx := context.Background()

	// error 类 → 111 + 333 + 444 + 900
	if err := tg.SendAlert(ctx, Alert{Title: "e", Body: "b", Level: "critical", Category: CategoryError}); err != nil {
		t.Fatal(err)
	}
	// done 类 → 222 + 333 + 444 + 900
	if err := tg.SendAlert(ctx, Alert{Title: "d", Body: "b", Level: "info", Category: CategoryDone}); err != nil {
		t.Fatal(err)
	}
	// 未分类（Agent 日志）→ 全部
	if err := tg.SendAgentLog(ctx, "log line"); err != nil {
		t.Fatal(err)
	}

	// 期望顺序：按 fetch 解析顺序（900 无记录排首位）
	order := map[string][]float64{
		"error": {900, 111, 333, 444},
		"done":  {900, 222, 333, 444},
		"":      {900, 111, 222, 333, 444},
	}
	got := cap.all()
	if len(got) != 4+4+5 {
		t.Fatalf("expected 13 sends, got %d: %+v", len(got), got)
	}
	for i, wc := range order["error"] {
		if got[i].chatID != wc {
			t.Errorf("error alert send[%d] = %v, want %v", i, got[i].chatID, wc)
		}
	}
	for i, wc := range order["done"] {
		if got[4+i].chatID != wc {
			t.Errorf("done alert send[%d] = %v, want %v", i, got[4+i].chatID, wc)
		}
	}
	for i, wc := range order[""] {
		if got[8+i].chatID != wc {
			t.Errorf("uncategorized send[%d] = %v, want %v", i, got[8+i].chatID, wc)
		}
	}
}

// 审批通知类别：新建/过期 → review；决策 → decision。
func TestTelegramApprovalCategories(t *testing.T) {
	var cap tgCapture
	srv := tgTestServer(t, true, &cap)
	tg := newTelegram("tok", srv.URL)
	tg.fetch = func() ([]tgRecipient, error) {
		return []tgRecipient{
			{chat: "r1", hasRow: true, cats: map[string]bool{CategoryReview: true}},
			{chat: "d1", hasRow: true, cats: map[string]bool{CategoryDecision: true}},
		}, nil
	}
	ctx := context.Background()
	exp := time.Date(2026, 12, 16, 15, 0, 0, 0, time.UTC)

	if err := tg.SendApproval(ctx, ApprovalNotice{ApprovalNo: "APR-1", Kind: "k", Subject: "s", Proposer: "p", ExpiresAt: exp}); err != nil {
		t.Fatal(err)
	}
	if err := tg.SendApproval(ctx, ApprovalNotice{ApprovalNo: "APR-1", Kind: "k", Subject: "s", Status: "approved", Approver: "a"}); err != nil {
		t.Fatal(err)
	}
	if err := tg.SendApproval(ctx, ApprovalNotice{ApprovalNo: "APR-2", Kind: "k", Subject: "s", Expired: true}); err != nil {
		t.Fatal(err)
	}
	got := cap.all()
	if len(got) != 3 {
		t.Fatalf("expected 3 sends, got %d", len(got))
	}
	// 新建 → 只有 r1；决策 → 只有 d1；过期 → 只有 r1（chat 非数字 → 字符串原样）
	if s, _ := got[0].chatID.(string); s != "r1" {
		t.Errorf("new approval should go to review subscriber r1, got %v", got[0].chatID)
	}
	if s, _ := got[1].chatID.(string); s != "d1" {
		t.Errorf("decision should go to decision subscriber d1, got %v", got[1].chatID)
	}
	if s, _ := got[2].chatID.(string); s != "r1" {
		t.Errorf("expired should go to review subscriber r1, got %v", got[2].chatID)
	}
}
