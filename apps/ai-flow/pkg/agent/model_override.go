package agent

import (
	"context"
	"strings"

	"github.com/computeflux/ai-flow/pkg/config"
)

// model_override.go：轮级（窗口级）模型覆盖的请求上下文键。
//
// board 聊天等渠道在发布 inbound **之前**把用户在本窗口选择的模型注入请求上下文
// （WithModelOverride），agent loop 经 PublishInbound 的 ValueCtx → runTurn 的
// mergeContextValues 把它带进 SetupTurn 的执行上下文（与 P3-1 的 turn/身份透传同一条链）。
// SetupTurn 据此让本轮优先用覆盖模型（解析见 pipeline_setup.go），空 = agent 默认。
//
// 为什么走 ctx 而不是消息字段/实例状态：
//   - 覆盖是**请求级**的：同一 agent 实例下多个窗口（session）并发用不同模型互不影响；
//   - 实例级状态（AgentInstance.Model / SwitchModel 命令）是全局的，会串窗口；
//   - ctx 值天然随请求生命周期，无持久化/清理负担；总线类型（InboundMessage）保持通用。
type modelOverrideKey struct{}

// WithModelOverride 返回携带轮级模型覆盖的 context（model 为空时原样返回）。
// model 传 model_list 目录内的 model_name（与前端下拉同一目录；目录外的名字
// 由 resolveWindowOverride 拒用 → fail-open 回退默认）。
func WithModelOverride(ctx context.Context, model string) context.Context {
	model = strings.TrimSpace(model)
	if model == "" {
		return ctx
	}
	return context.WithValue(ctx, modelOverrideKey{}, model)
}

// ModelOverrideFromContext 从 context 读轮级模型覆盖（"" = 无覆盖，用 agent 默认）。
func ModelOverrideFromContext(ctx context.Context) string {
	v, _ := ctx.Value(modelOverrideKey{}).(string)
	return strings.TrimSpace(v)
}

// resolveWindowOverride 校验窗口级覆盖：只允许 model_list 目录内的模型
// （与前端下拉同一目录，S8 模型管理管控面）。目录外的名字（含手写请求的裸引用、
// agent 兕底模型）一律拒用 → 调用方 fail-open 回退默认 + 告警日志，
// 避免穿透到 provider API 层报难看的错，也不把兕底 provider 暴露给任意请求。
// 等价引用（与目录项同配置的其他写法）由 lookupModelConfigByRef 归一。
func resolveWindowOverride(cfg *config.Config, override string) (string, bool) {
	override = strings.TrimSpace(override)
	if override == "" || cfg == nil {
		return "", false
	}
	if lookupModelConfigByRef(cfg, override, cfg.Agents.Defaults.Provider) == nil {
		return "", false
	}
	return override, true
}
