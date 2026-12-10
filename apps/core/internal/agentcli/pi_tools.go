package agentcli

import (
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
)

// coder 会话的工具预设名（none / read-only / default / full）由看板 env 决定；
// adapter 经 ExpandToolPreset 把预设名展开成显式 toolNames 数组下发，下发的请求体只带
// toolNames —— pi-web 的 resolveToolSelection 拒绝 toolNames+toolPreset 同传，且
// set_tools RPC 分支不认预设名，见 piPresetToolNames 的说明。看板链路必须显式带工具集，
// 避免默认值漂移。
// 预设数组的内容以 pi-web 的 lib/tool-presets.ts 为唯一真源，改动必须同步这里。
//
// 为什么默认 full：看板调度（work-dispatch → evolve_tasks → evolve-driver →
// pi adapter）是无人值守链路，缺 grep/find/ls 等内置工具时 coder 只能用 bash
// 硬凑，实测出现 1000+ 次工具调用、几乎零写文件的只读空转。
//
// 可用 PI_TOOL_PRESET 覆盖（none / read-only / default / full），非法值回落 full。
var piToolPresetNames = map[string]bool{
	"none": true, "read-only": true, "default": true, "full": true,
}

const piDefaultToolPreset = "full"

// piPresetTools 预设名 → 内置工具名数组，逐项对齐 pi-web 的 lib/tool-presets.ts
// （PRESET_NONE / PRESET_READ_ONLY / PRESET_DEFAULT / PRESET_FULL）。
//
// ⚠️ 发给 pi-web 的必须是**展开后的数组**（toolNames），不能把预设名（toolPreset）丢给
// pi-web 展开：pi-web 只在 HTTP 路由层（app/api/agent/[id]/route.ts 的 resolveToolSelection）
// 展开预设，随后把请求体原样透传给 RPC session 的 set_tools 分支——那个分支只认
// command.toolNames。传 toolPreset 时 toolNames 为 undefined，setActiveToolSelection(undefined)
// 会把会话的激活工具集清空（实测 coder 一个工具都调不到、整轮只读空转），而接口照样回
// success:true，调用方完全看不出异常。
//
// 数组顺序按「读 → 写 → 检索」稳定排列（setActiveToolsByName 按名字集合生效，顺序无语义，
// 固定顺序才能让断言/日志可复现）。
var piPresetTools = map[string][]string{
	"none":      {},
	"read-only": {"read", "grep", "find", "ls"},
	"default":   {"read", "bash", "edit", "write"},
	"full":      {"read", "bash", "edit", "write", "grep", "find", "ls"},
}

// piPresetToolNames 预设名 → 工具名数组（书写顺序）。未知预设回落 full（与
// LoadCoderToolPreset 对非法环境变量的回落口径一致）；none 返回空数组 =
// 「显式不带内置工具」，调用方不能用 len==0 判断「未指定」。
func piPresetToolNames(preset string) []string {
	if tools, ok := piPresetTools[strings.ToLower(strings.TrimSpace(preset))]; ok {
		return tools
	}
	return piPresetTools[piDefaultToolPreset]
}

// ExpandToolPreset 预设名 → 显式工具数组（书写顺序，不排序；非法/空值回落 full）。
// full 的顺序为测试契约（pi_tools_test.go）；会话下发路径统一走
// coderSessionToolNames（排序 + 去重后的确定顺序）。
func ExpandToolPreset(preset string) []string {
	return piPresetToolNames(preset)
}

// coderSessionToolNames 预设名 → 下发给 pi-web 的内置工具名数组。
//
// 复制一份返回：调用方（含测试）改写返回值不会污染共享的预设表；排序让「发给服务端的数组
// / 日志里的数组 / 测试断言」用同一个确定顺序（预设表内部的书写顺序不再是对外契约）。
func coderSessionToolNames(preset string) []string {
	src := piPresetToolNames(preset)
	seen := make(map[string]bool, len(src))
	tools := make([]string, 0, len(src))
	for _, name := range src {
		if seen[name] {
			continue
		}
		seen[name] = true
		tools = append(tools, name)
	}
	sort.Strings(tools)
	return tools
}

// LoadCoderToolPreset 返回本次 coder 会话使用的工具预设名（永远非空）。
func LoadCoderToolPreset(logw io.Writer) string {
	raw := strings.ToLower(strings.TrimSpace(os.Getenv("PI_TOOL_PRESET")))
	if raw == "" {
		return piDefaultToolPreset
	}
	if !piToolPresetNames[raw] {
		fmt.Fprintf(logw, "tool-preset: PI_TOOL_PRESET=%q 非法（可选 none/read-only/default/full），回落 %s\n",
			raw, piDefaultToolPreset)
		return piDefaultToolPreset
	}
	return raw
}
