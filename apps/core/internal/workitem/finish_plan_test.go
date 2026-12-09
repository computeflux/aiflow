package workitem

import (
	"errors"
	"strings"
	"testing"

	"github.com/wetee/ai-workflow/internal/db"
)

func TestIsValidFinishOutcome(t *testing.T) {
	for _, ok := range []string{FinishOutcomeDone, FinishOutcomeReject, FinishOutcomeReview} {
		if !IsValidFinishOutcome(ok) {
			t.Errorf("%q 应为合法 outcome", ok)
		}
	}
	for _, bad := range []string{"", "DONE", "merge", "ship"} {
		if IsValidFinishOutcome(bad) {
			t.Errorf("%q 不应为合法 outcome", bad)
		}
	}
}

// TestPlanFinish 覆盖看板「结束任务」的全部收口规则（自 routes_board_lifecycle 收口而来）：
// 合法阶梯落点 / 终结态保护（含 review 拉回 rejected 的例外）/ released 不可终止 / Done 红线（必须已合入 main）。
func TestPlanFinish(t *testing.T) {
	mergedTask := &db.EvolveTask{TaskNo: "WI-1", Status: db.EvolveTaskReleased, MergeCommit: "abc123def456"}
	unmergedTask := &db.EvolveTask{TaskNo: "WI-2", Status: db.EvolveTaskReleased, MergeCommit: "   "}
	codingTask := &db.EvolveTask{TaskNo: "WI-3", Status: db.EvolveTaskCoding}
	failedTask := &db.EvolveTask{TaskNo: "WI-4", Status: db.EvolveTaskFailed}

	cases := []struct {
		name       string
		outcome    string
		itemStatus string
		task       *db.EvolveTask
		wantTarget string
		wantCard   string
		wantColumn string
		wantErrSub string // 期望错误子串；"" = 不报错
	}{
		// ---- 合法收口 ----
		{"done+已合入→shipped", FinishOutcomeDone, StatusInProgress, mergedTask, StatusShipped, "done", "Done", ""},
		{"done+approved+已合入→shipped", FinishOutcomeDone, StatusApproved, mergedTask, StatusShipped, "done", "Done", ""},
		{"reject+执行中→rejected", FinishOutcomeReject, StatusInProgress, codingTask, StatusRejected, "todo", "Backlog", ""},
		{"reject+失败→rejected", FinishOutcomeReject, StatusInProgress, failedTask, StatusRejected, "todo", "Backlog", ""},
		{"reject+无进化单→rejected", FinishOutcomeReject, StatusInProgress, nil, StatusRejected, "todo", "Backlog", ""},
		{"review+执行中→in_review", FinishOutcomeReview, StatusInProgress, codingTask, StatusInReview, "in_review", "Review", ""},
		{"review+失败→in_review", FinishOutcomeReview, StatusInProgress, failedTask, StatusInReview, "in_review", "Review", ""},
		{"review 拉回已驳回（例外：执行过就看 diff）", FinishOutcomeReview, StatusRejected, codingTask, StatusInReview, "in_review", "Review", ""},

		// ---- 红线：代码没合入 main 不能进 Done ----
		{"done+released未合入→拒绝", FinishOutcomeDone, StatusInProgress, unmergedTask, "", "", "", "还没合并到 main"},
		{"done+无进化单→拒绝", FinishOutcomeDone, StatusInProgress, nil, "", "", "", "还没合并到 main"},

		// ---- 已合入（released）的任务不能终止，只能验收 ----
		{"reject+released→拒绝", FinishOutcomeReject, StatusInProgress, mergedTask, "", "", "", "无法终止"},
		{"review+released→允许（人工看 diff）", FinishOutcomeReview, StatusInProgress, mergedTask, StatusInReview, "in_review", "Review", ""},

		// ---- 终结态保护 ----
		{"done+shipped→拒绝", FinishOutcomeDone, StatusShipped, mergedTask, "", "", "", "已终结"},
		{"reject+shipped→拒绝", FinishOutcomeReject, StatusShipped, mergedTask, "", "", "", "已终结"},
		{"review+shipped→拒绝", FinishOutcomeReview, StatusShipped, mergedTask, "", "", "", "已终结"},
		{"reject+rejected→拒绝", FinishOutcomeReject, StatusRejected, nil, "", "", "", "已终结"},
		{"done+rejected→拒绝", FinishOutcomeDone, StatusRejected, mergedTask, "", "", "", "已终结"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			target, cardStatus, column, err := PlanFinish(c.outcome, c.itemStatus, c.task)
			if c.wantErrSub == "" {
				if err != nil {
					t.Fatalf("不应报错，得到 %v", err)
				}
				if target != c.wantTarget || cardStatus != c.wantCard || column != c.wantColumn {
					t.Errorf("落点 = (%s, %s, %s)，期望 (%s, %s, %s)", target, cardStatus, column, c.wantTarget, c.wantCard, c.wantColumn)
				}
				return
			}
			if err == nil {
				t.Fatalf("应报错（含 %q），却成功返回 (%s, %s, %s)", c.wantErrSub, target, cardStatus, column)
			}
			if !strings.Contains(err.Error(), c.wantErrSub) {
				t.Errorf("错误 = %q，期望包含 %q", err.Error(), c.wantErrSub)
			}
		})
	}
}

// TestPlanFinishInvalidOutcome 非法 outcome → 哨兵错误（HTTP 层据此回 400 而非 409）。
func TestPlanFinishInvalidOutcome(t *testing.T) {
	_, _, _, err := PlanFinish("whatever", StatusInProgress, nil)
	if !errors.Is(err, ErrInvalidFinishOutcome) {
		t.Fatalf("期望 ErrInvalidFinishOutcome，得到 %v", err)
	}
}
