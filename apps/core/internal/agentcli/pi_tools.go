package agentcli

import (
	"fmt"
	"io"
	"os"
	"strings"
)

// coder 会话的工具预设：PI_TOOL_PRESET 选预设名（none/read-only/default/full），
// adapter 经 ExpandToolPreset 展开成显式 toolNames 数组下发（集合与 pi-web
// lib/tool-presets.ts 的 PRESET_* 一致；pi-web resolveToolSelection 拒绝
// toolNames+toolPreset 同传，看板链路必须显式带工具集，避免默认值漂移）。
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

// piToolNamesByPreset 各预设对应的显式工具数组（集合与 pi-web lib/tool-presets.ts
// 的 PRESET_* 一致；full 顺序为测试契约固定）。pi-web resolveToolSelection 拒绝
// toolNames+toolPreset 同传，故 adapter 只下发 toolNames。
var piToolNamesByPreset = map[string][]string{
	"none":      {},
	"read-only": {"read", "grep", "find", "ls"},
	"default":   {"read", "bash", "edit", "write"},
	"full":      {"read", "bash", "edit", "write", "grep", "find", "ls"},
}

// ExpandToolPreset 预设名 → 显式工具数组（非法/空值回落 full）。
func ExpandToolPreset(preset string) []string {
	names, ok := piToolNamesByPreset[preset]
	if !ok {
		return piToolNamesByPreset[piDefaultToolPreset]
	}
	return names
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
