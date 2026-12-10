package agent

import (
	"context"
	"testing"
	"time"

	"github.com/computeflux/ai-flow/pkg/config"
	"github.com/computeflux/ai-flow/pkg/providers"
)

func TestModelOverrideContextRoundTrip(t *testing.T) {
	ctx := context.Background()
	if got := ModelOverrideFromContext(ctx); got != "" {
		t.Fatalf("empty ctx → %q, want \"\"", got)
	}
	ctx2 := WithModelOverride(ctx, "  win-model  ")
	if got := ModelOverrideFromContext(ctx2); got != "win-model" {
		t.Fatalf("got %q, want %q", got, "win-model")
	}
	// 空/全空白 → 不写入键（读出来仍是 ""，SetupTurn 走 agent 默认）
	if got := ModelOverrideFromContext(WithModelOverride(ctx, "   ")); got != "" {
		t.Fatalf("blank override → %q, want \"\"", got)
	}
}

// TestResolveWindowOverrideCatalogGate 窗口级覆盖只认 model_list 目录内的模型：
// 目录外名字（手写裸引用/未知名）一律拒用 → SetupTurn fail-open 回退默认。
func TestResolveWindowOverrideCatalogGate(t *testing.T) {
	cfg := &config.Config{
		Agents: config.AgentsConfig{Defaults: config.AgentDefaults{Provider: "openai"}},
		ModelList: []*config.ModelConfig{{
			ModelName: "known-model",
			Provider:  "openai",
			Model:     "gpt-4o",
			APIKeys:   config.SimpleSecureStrings("sk-x"),
		}},
	}
	if got, ok := resolveWindowOverride(cfg, "known-model"); !ok || got != "known-model" {
		t.Fatalf("目录内模型 → (%q, %v)，want (known-model, true)", got, ok)
	}
	// 等价引用（protocol/model 写法命中目录项）由 lookupModelConfigByRef 归一，放行
	if _, ok := resolveWindowOverride(cfg, "openai/gpt-4o"); !ok {
		t.Fatal("openai/gpt-4o 等价引用目录项，应放行")
	}
	for _, bad := range []string{"", "   ", "unknown-model", "anthropic/claude-x"} {
		if got, ok := resolveWindowOverride(cfg, bad); ok {
			t.Fatalf("%q 应被拒用，得到 (%q, true)", bad, got)
		}
	}
	if _, ok := resolveWindowOverride(nil, "known-model"); ok {
		t.Fatal("nil cfg 应拒用")
	}
}

// TestModelOverrideSurvivesPublishCancelChain 复刻生产链路：handler 用
// context.WithTimeout 包出 pubCtx → PublishInbound 返回后立即 cancel →
// agent loop 用 mergeContextValues(ctx, msg.ValueCtx) 合并 → SetupTurn 读值。
// 取消不影响「值」的读取（与 Turn 身份透传是同一契约，P3-1）。
func TestModelOverrideSurvivesPublishCancelChain(t *testing.T) {
	pubCtx, cancel := context.WithTimeout(WithModelOverride(context.Background(), "win-model"), 5*time.Second)
	cancel() // handler 在发布完成后立即 pubCancel()

	merged := mergeContextValues(context.Background(), pubCtx)
	if got := ModelOverrideFromContext(merged); got != "win-model" {
		t.Fatalf("got %q after cancel+merge, want %q", got, "win-model")
	}
}

// TestApplyBeforeLLMModelRewriteFailOpenKeepsExec 钉住 SetupTurn 覆盖路径依赖的
// fail-open 契约：解析失败时 applyBeforeLLMModelRewrite 不得改动 exec 的任何字段
// （否则回退 agent 默认时会留下「默认模型名 + 半截新 provider」的混态）。
func TestApplyBeforeLLMModelRewriteFailOpenKeepsExec(t *testing.T) {
	cfg := &config.Config{
		Agents: config.AgentsConfig{Defaults: config.AgentDefaults{Provider: "openai"}},
		ModelList: []*config.ModelConfig{{
			ModelName: "known",
			Provider:  "openai",
			Model:     "gpt-4o",
			APIKeys:   config.SimpleSecureStrings("sk-x"),
		}},
	}
	orig := &mockProvider{}
	instance := &AgentInstance{
		Workspace:          t.TempDir(),
		CandidateProviders: map[string]providers.LLMProvider{},
	}
	exec := &turnExecution{
		// 裸引用：不在 model_list 且跨协议（active 候选是 openai）→ 必然解析失败
		llmModel:       "anthropic/claude-unknown",
		activeProvider: orig,
		activeModel:    "gpt-4o-default",
		activeCandidates: []providers.FallbackCandidate{
			{Provider: "openai", Model: "gpt-4o-default"},
		},
	}
	pipeline := &Pipeline{Cfg: cfg}

	if err := pipeline.applyBeforeLLMModelRewrite(&turnState{agent: instance}, exec); err == nil {
		t.Fatal("跨协议裸引用应解析失败")
	}
	if exec.activeProvider != orig || exec.activeModel != "gpt-4o-default" || exec.llmModel != "anthropic/claude-unknown" {
		t.Fatalf("失败时 exec 被改动：provider=%T model=%q llmModel=%q",
			exec.activeProvider, exec.activeModel, exec.llmModel)
	}
}
