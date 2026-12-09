package workitem

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/wetee/ai-workflow/internal/db"
)

// 「结束任务」收口结果（看板手动收口三种 outcome）。
const (
	FinishOutcomeDone   = "done"   // 验收完成 → shipped（红线：代码必须已合入 main）
	FinishOutcomeReject = "reject" // 终止 → rejected（卡回 Backlog，可重新 hand-off）
	FinishOutcomeReview = "review" // 完成执行 → in_review（停任务，人工看 diff）
)

// ErrInvalidFinishOutcome 表示 outcome 非法（HTTP 层据此回 400；其余规则拒绝都是 409）。
var ErrInvalidFinishOutcome = errors.New("outcome must be done|reject|review")

// IsValidFinishOutcome 判断 outcome 是否为合法的「结束任务」结果。
func IsValidFinishOutcome(outcome string) bool {
	switch outcome {
	case FinishOutcomeDone, FinishOutcomeReject, FinishOutcomeReview:
		return true
	}
	return false
}

// PlanFinish 人工收口工作项的**纯决策**（不写库）：给定工作项当前状态与关联进化单
// （nil = 无进化单/已清理），判断「结束任务」是否允许，并返回目标工作项状态、看板卡状态、看板列名。
// 规则自 routes_board_lifecycle 的 finish handler 收口而来（2026-10-28 / 2026-11-03）：
//
//  1. 终结态（shipped/rejected）不可再收口；例外：outcome=review 可把**已执行过**的
//     rejected 任务拉回 in_review —— 人工有理由直接看改动，而不必被迫重跑一遍；
//  2. outcome=reject 不能终止已 released（已放行/合入）的任务 → 需收口请选「验收完成」；
//  3. 红线：outcome=done 必须有进化单且 merge_commit 非空 —— 代码没合入 main 不能进 Done
//     （否则看板显示「已完成」而主干上没有代码，下游卡还会误放行）。
//
// 合法阶梯（逐级补齐经过哪些状态）由 finishPath 计算；本函数只决定「是否允许 + 落到哪」。
func PlanFinish(outcome, itemStatus string, task *db.EvolveTask) (target, cardStatus, column string, err error) {
	switch outcome {
	case FinishOutcomeDone:
		target, cardStatus, column = StatusShipped, "done", "Done"
	case FinishOutcomeReject:
		target, cardStatus, column = StatusRejected, "todo", "Backlog"
	case FinishOutcomeReview:
		target, cardStatus, column = StatusInReview, "in_review", "Review"
	default:
		return "", "", "", ErrInvalidFinishOutcome
	}
	if IsTerminal(itemStatus) && !(outcome == FinishOutcomeReview && itemStatus == StatusRejected) {
		return "", "", "", fmt.Errorf("工作项已终结（%s），无法继续", itemStatus)
	}
	if outcome == FinishOutcomeReject && task != nil && task.Status == db.EvolveTaskReleased {
		return "", "", "", errors.New("任务已合入 main，无法终止；如需收口请选择「验收完成」")
	}
	if outcome == FinishOutcomeDone && (task == nil || strings.TrimSpace(task.MergeCommit) == "") {
		return "", "", "", errors.New("代码还没合并到 main，不能进 Done。请先把改动合入主分支（等 driver 合入，或人工合并后重新执行），卡会继续停在 Review")
	}
	return target, cardStatus, column, nil
}

// finishPath 返回把工作项从 from 推到目标终态需要依次经过的状态（纯函数）。
//
//   - shipped：必须逐级补齐 in_progress → in_review → approved → shipped（不得跳级）
//   - rejected：一步直达（in_progress / in_review / approved → rejected）
//   - in_review：仅从 in_progress 往前推一步（看板「完成执行」：任务停住，人去看 diff）
//
// 已处于目标态 → 返回空（幂等）；其它起点（queued/open/expired/未知）→ error。
// 红线：看板「结束任务」也必须走合法迁移，不能绕过状态机。
func finishPath(from, target string) ([]string, error) {
	if from == target {
		return nil, nil
	}
	if target == StatusRejected {
		if !IsValidTransition(from, StatusRejected) {
			return nil, fmt.Errorf("工作项当前状态 %s 无法终止", from)
		}
		return []string{StatusRejected}, nil
	}
	if target == StatusInReview {
		// 「完成执行」：只要任务执行过（有 diff/审查记录），就允许拉到 Review 看改动。
		// 包括已驳回（rejected）的任务 —— 此时是「复活」到 in_review，不重新跑执行链。
		switch from {
		case StatusInProgress, StatusRejected:
			return []string{StatusInReview}, nil
		}
		return nil, fmt.Errorf("工作项当前状态 %s 无法推到 in_review（仅 in_progress / rejected 可以）", from)
	}
	if target != StatusShipped {
		return nil, fmt.Errorf("不支持的结束目标 %q", target)
	}
	start := 0
	for i, stage := range releasedLadder {
		if stage == from {
			start = i + 1
			break
		}
	}
	if start == 0 && from != StatusInProgress {
		return nil, fmt.Errorf("工作项当前状态 %s 无法验收完成", from)
	}
	path := make([]string, 0, len(releasedLadder)-start)
	cur := from
	for _, to := range releasedLadder[start:] {
		if !IsValidTransition(cur, to) {
			return path, fmt.Errorf("非法状态迁移 %s -> %s", cur, to)
		}
		path = append(path, to)
		cur = to
	}
	return path, nil
}

// FinishTo 人工结束工作项（看板「结束任务」）：按合法阶梯推到目标终态并落库。
// 返回实际经过的状态序列（调用方写 audit）；已处于目标态返回空。
//
// 调用方负责先停掉关联进化单（cancelled）——否则流水线会继续把工作项往前推。
func FinishTo(ctx context.Context, store *Store, no, target string) ([]string, error) {
	item, err := store.ByNo(ctx, no)
	if err != nil {
		return nil, fmt.Errorf("get work item %s: %w", no, err)
	}
	path, err := finishPath(item.Status, target)
	if err != nil {
		return nil, err
	}
	for _, to := range path {
		if err := store.UpdateStatus(ctx, no, to); err != nil {
			return path, err
		}
	}
	return path, nil
}
