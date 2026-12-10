package approval

import (
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/wetee/ai-workflow/internal/db"
)

// routes_reviewer_settings.go：reviewer（ocr）运行时参数（reviewer_settings 表，单行 id=1）。
// board ops/Agents 页维护；evolve-driver 每次评审读后经 input JSON 下发给 adapter。
//
// ⚠️ 不走环境变量：reviewer adapter 进程的 env 是 driver 现拼的最小集
// （HOME/PATH + OCR_BIN/PROVIDER/MODEL/EXCLUDE），容器 / compose / .env 注入不进去。

// reviewerSettingsBody PUT 请求体：指针字段 = 只覆盖提供的字段（缺省保留现值）。
type reviewerSettingsBody struct {
	Concurrency         *int    `json:"concurrency"`
	TimeoutSec          *int    `json:"timeout_sec"`
	LLMTimeoutSec       *int    `json:"llm_timeout_sec"`
	Effort              *string `json:"effort"`
	ScaleFilesPerStep   *int    `json:"scale_files_per_step"`
	ScaleMaxConcurrency *int    `json:"scale_max_concurrency"`
	ScaleSecPerFile     *int    `json:"scale_sec_per_file"`
	ScaleSecPerRepo     *int    `json:"scale_sec_per_repo"`
	ScaleMaxTimeoutSec  *int    `json:"scale_max_timeout_sec"`
}

// getReviewerSettings 返回当前参数（无行 → 建默认行再返回：UI 首次打开即有初值）。
func (s *Store) getReviewerSettings(ctx *gin.Context) {
	row, err := s.reviewerSettingsRow(ctx)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"settings": row})
}

// setReviewerSettings 校验并落库（单行 id=1 upsert）。写入挂鉴权（routes.go 传 mws）。
func (s *Store) setReviewerSettings(ctx *gin.Context) {
	var body reviewerSettingsBody
	if err := ctx.ShouldBindJSON(&body); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	row, err := s.reviewerSettingsRow(ctx)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if body.Concurrency != nil {
		row.Concurrency = *body.Concurrency
	}
	if body.TimeoutSec != nil {
		row.TimeoutSec = *body.TimeoutSec
	}
	if body.LLMTimeoutSec != nil {
		row.LLMTimeoutSec = *body.LLMTimeoutSec
	}
	if body.Effort != nil {
		row.Effort = *body.Effort
	}
	if body.ScaleFilesPerStep != nil {
		row.ScaleFilesPerStep = *body.ScaleFilesPerStep
	}
	if body.ScaleMaxConcurrency != nil {
		row.ScaleMaxConcurrency = *body.ScaleMaxConcurrency
	}
	if body.ScaleSecPerFile != nil {
		row.ScaleSecPerFile = *body.ScaleSecPerFile
	}
	if body.ScaleSecPerRepo != nil {
		row.ScaleSecPerRepo = *body.ScaleSecPerRepo
	}
	if body.ScaleMaxTimeoutSec != nil {
		row.ScaleMaxTimeoutSec = *body.ScaleMaxTimeoutSec
	}
	if msg := validateReviewerSettings(row); msg != "" {
		ctx.JSON(http.StatusBadRequest, gin.H{"error": msg})
		return
	}
	row.UpdatedAt = time.Now()
	if err := s.db.WithContext(ctx).Save(&row).Error; err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	s.Log(ctx, actorOf(ctx), "reviewer_settings_set", "reviewer", gin.H{
		"concurrency": row.Concurrency, "timeout_sec": row.TimeoutSec,
		"llm_timeout_sec": row.LLMTimeoutSec, "effort": row.Effort,
		"scale_files_per_step": row.ScaleFilesPerStep, "scale_max_concurrency": row.ScaleMaxConcurrency,
		"scale_sec_per_file": row.ScaleSecPerFile, "scale_sec_per_repo": row.ScaleSecPerRepo,
		"scale_max_timeout_sec": row.ScaleMaxTimeoutSec,
	})
	ctx.JSON(http.StatusOK, gin.H{"ok": true, "settings": row})
}

// reviewerSettingsRow 读 id=1 行；无行 → 落默认行（幂等：GET 也建，UI 首次打开即有初值）。
func (s *Store) reviewerSettingsRow(ctx *gin.Context) (db.ReviewerSettings, error) {
	var row db.ReviewerSettings
	if err := s.db.WithContext(ctx).First(&row, 1).Error; err == nil {
		return row, nil
	}
	row = db.DefaultReviewerSettings()
	row.UpdatedAt = time.Now()
	if err := s.db.WithContext(ctx).Save(&row).Error; err != nil {
		return row, err
	}
	return row, nil
}

// validateReviewerSettings 与 ops/Agents 页的前端校验同口径；返回空串 = 通过。
// 上限口径：并发/预算封顶避免把 LLM 侧打爆或让单轮 reviewer 无限烧钱。
func validateReviewerSettings(s db.ReviewerSettings) string {
	switch {
	case s.Concurrency < 1 || s.Concurrency > 32:
		return "concurrency 需在 1..32"
	case s.TimeoutSec < 60 || s.TimeoutSec > 86400:
		return "timeout_sec 需在 60..86400"
	case s.LLMTimeoutSec < 30 || s.LLMTimeoutSec > 86400:
		return "llm_timeout_sec 需在 30..86400"
	case s.Effort != "" && s.Effort != "low" && s.Effort != "medium" && s.Effort != "high":
		return "effort 仅支持 low|medium|high（空 = ocr 默认）"
	case s.ScaleFilesPerStep < 1:
		return "scale_files_per_step 需 ≥1"
	case s.ScaleMaxConcurrency < 1 || s.ScaleMaxConcurrency > 64:
		return "scale_max_concurrency 需在 1..64"
	case s.ScaleSecPerFile < 0 || s.ScaleSecPerRepo < 0:
		return "scale_sec_per_file / scale_sec_per_repo 需 ≥0"
	case s.ScaleMaxTimeoutSec < s.TimeoutSec || s.ScaleMaxTimeoutSec > 86400:
		return "scale_max_timeout_sec 需 ≥ timeout_sec 且 ≤86400"
	}
	return ""
}
