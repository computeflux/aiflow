package agentcli

import (
	"reflect"
	"testing"
)

// TestExpandToolPreset 预设名 → 显式工具数组（pi-web resolveToolSelection 拒绝
// toolNames+toolPreset 同传，adapter 必须下发显式数组；full 顺序为测试契约）。
func TestExpandToolPreset(t *testing.T) {
	full := []string{"read", "bash", "edit", "write", "grep", "find", "ls"}
	cases := []struct {
		name   string
		preset string
		want   []string
	}{
		{"full 七工具（顺序契约）", "full", full},
		{"default", "default", []string{"read", "bash", "edit", "write"}},
		{"read-only", "read-only", []string{"read", "grep", "find", "ls"}},
		{"none 空数组", "none", []string{}},
		{"非法值回落 full", "bogus", full},
		{"空值回落 full", "", full},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ExpandToolPreset(tc.preset)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("ExpandToolPreset(%q) = %v, want %v", tc.preset, got, tc.want)
			}
		})
	}
}
