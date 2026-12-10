package approval

import (
	"testing"

	"github.com/wetee/ai-workflow/internal/db"
)

// TestValidateReviewerSettings 锁定 reviewer 参数的校验口径（与 ops/Agents 页前端同口径）：
// 代码默认通过；越界 / 非法 effort / 预算上限小于基线 → 拦截；sec_per_repo=0 是有意值应通过。
func TestValidateReviewerSettings(t *testing.T) {
	if msg := validateReviewerSettings(db.DefaultReviewerSettings()); msg != "" {
		t.Fatalf("默认参数应通过校验: %s", msg)
	}
	cases := []struct {
		mut  func(*db.ReviewerSettings)
		name string
	}{
		{func(s *db.ReviewerSettings) { s.Concurrency = 0 }, "concurrency 下界"},
		{func(s *db.ReviewerSettings) { s.Concurrency = 33 }, "concurrency 上界"},
		{func(s *db.ReviewerSettings) { s.TimeoutSec = 30 }, "timeout_sec 下界"},
		{func(s *db.ReviewerSettings) { s.LLMTimeoutSec = 0 }, "llm_timeout_sec 下界"},
		{func(s *db.ReviewerSettings) { s.Effort = "xhigh" }, "effort 枚举（ocr 只有 low|medium|high）"},
		{func(s *db.ReviewerSettings) { s.ScaleFilesPerStep = 0 }, "scale_files_per_step 下界"},
		{func(s *db.ReviewerSettings) { s.ScaleMaxConcurrency = 65 }, "scale_max_concurrency 上界"},
		{func(s *db.ReviewerSettings) { s.ScaleSecPerFile = -1 }, "sec_per_file 负值"},
		{func(s *db.ReviewerSettings) { s.ScaleMaxTimeoutSec = s.TimeoutSec - 1 }, "预算上限小于基线"},
	}
	for _, c := range cases {
		s := db.DefaultReviewerSettings()
		c.mut(&s)
		if msg := validateReviewerSettings(s); msg == "" {
			t.Errorf("%s 应被拦截", c.name)
		}
	}
	s := db.DefaultReviewerSettings()
	s.ScaleSecPerRepo = 0
	if msg := validateReviewerSettings(s); msg != "" {
		t.Fatalf("scale_sec_per_repo=0 应通过: %s", msg)
	}
}
