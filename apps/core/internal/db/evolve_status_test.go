package db

import "testing"

// TestEvolveTaskStatusSets 钉住进化单状态集合的语义（driver 恢复/回收、看板收口、
// worktree 保护名单都依赖它们）：集合内容变化必须是有意的，并同步改这里。
func TestEvolveTaskStatusSets(t *testing.T) {
	eq := func(name string, got []string, want ...string) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("%s = %v，期望 %v", name, got, want)
		}
		for i := range got {
			if got[i] != want[i] {
				t.Fatalf("%s = %v，期望 %v", name, got, want)
			}
		}
	}
	eq("Running", EvolveTaskRunningStatuses,
		EvolveTaskCoding, EvolveTaskReviewing, EvolveTaskSandboxing, EvolveTaskTesting)
	eq("Active", EvolveTaskActiveStatuses,
		EvolveTaskOpen, EvolveTaskCoding, EvolveTaskReviewing, EvolveTaskSandboxing, EvolveTaskTesting, EvolveTaskApproving)
	eq("Finished", EvolveTaskFinishedStatuses,
		EvolveTaskReleased, EvolveTaskStopped, EvolveTaskCancelled, EvolveTaskFailed, EvolveTaskRolledBack, EvolveTaskExpired)

	// IsEvolveTaskFinished 与集合一致
	for _, s := range EvolveTaskFinishedStatuses {
		if !IsEvolveTaskFinished(s) {
			t.Errorf("IsEvolveTaskFinished(%q) = false，应为 true", s)
		}
	}
	for _, s := range []string{EvolveTaskOpen, EvolveTaskCoding, EvolveTaskReviewing, EvolveTaskSandboxing, EvolveTaskTesting, EvolveTaskApproving, "", "unknown"} {
		if IsEvolveTaskFinished(s) {
			t.Errorf("IsEvolveTaskFinished(%q) = true，应为 false", s)
		}
	}

	// Active ⊇ Running ⊇ 执行四态，且 Active 不含任何终结态
	inSet := func(set []string, s string) bool {
		for _, x := range set {
			if x == s {
				return true
			}
		}
		return false
	}
	for _, s := range EvolveTaskRunningStatuses {
		if !inSet(EvolveTaskActiveStatuses, s) {
			t.Errorf("运行态 %q 必须属于 Active 集合", s)
		}
	}
	for _, s := range EvolveTaskActiveStatuses {
		if inSet(EvolveTaskFinishedStatuses, s) {
			t.Errorf("Active 集合不应包含终结态 %q", s)
		}
	}
}

// TestEvolveTaskStatusValuesUnique 常量值不得重复/为空（状态机取值即数据库存储值，
// 与 evolve_tasks.status 列及历史数据逐字一致，改名 = 数据迁移，必须显式进行）。
func TestEvolveTaskStatusValuesUnique(t *testing.T) {
	all := map[string]string{
		EvolveTaskOpen: "open", EvolveTaskCoding: "coding", EvolveTaskReviewing: "reviewing",
		EvolveTaskSandboxing: "sandboxing", EvolveTaskTesting: "testing", EvolveTaskApproving: "approving",
		EvolveTaskReleased: "released", EvolveTaskCancelled: "cancelled", EvolveTaskStopped: "stopped",
		EvolveTaskFailed: "failed", EvolveTaskRolledBack: "rolled_back", EvolveTaskExpired: "expired",
	}
	if len(all) != 12 {
		t.Fatalf("状态常量应恰好 12 个且互不重复，得到 %d", len(all))
	}
}
