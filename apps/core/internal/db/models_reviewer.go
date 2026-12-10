package db

import "time"

// ReviewerSettings 是 reviewer（ocr）的运行时参数：board ops/Agents 页维护（单行表，id=1），
// evolve-driver 每次评审读出来经 input JSON 下发给 adapter。
//
// ⚠️ 不走环境变量：reviewer adapter 进程的 env 是 driver 现拼的最小集（HOME/PATH +
// OCR_BIN/PROVIDER/MODEL/EXCLUDE，见 cmd/evolve-driver/driver_agent.go hostAgentEnv），
// 容器 / compose / .env 里设 OCR_CONCURRENCY 之类根本注入不进去。
//
// 零值语义：整行缺失（无 id=1 行）= adapter 用代码默认；行内某字段为 0 且该字段允许 0
// （scale_sec_per_file / scale_sec_per_repo）= 有意设 0。其余字段 0 视为非法（API 校验拦截）。
type ReviewerSettings struct {
	ID                  int       `gorm:"primaryKey" json:"id"`
	Concurrency         int       `json:"concurrency"`           // 单仓库基线 LLM 并发
	TimeoutSec          int       `json:"timeout_sec"`           // 跨仓库共享总预算基线（秒）
	LLMTimeoutSec       int       `json:"llm_timeout_sec"`       // 单请求 LLM 超时（秒）
	Effort              string    `gorm:"size:16" json:"effort"` // ocr effort（空 = ocr 默认 medium）
	ScaleFilesPerStep   int       `json:"scale_files_per_step"`  // 每 N 个改动文件 +1 并发
	ScaleMaxConcurrency int       `json:"scale_max_concurrency"` // 并发上限
	ScaleSecPerFile     int       `json:"scale_sec_per_file"`    // 每个改动文件追加的预算（秒）
	ScaleSecPerRepo     int       `json:"scale_sec_per_repo"`    // 每个额外仓库的固定开销（秒）
	ScaleMaxTimeoutSec  int       `json:"scale_max_timeout_sec"` // 总预算上限（秒）
	UpdatedAt           time.Time `json:"updated_at"`
}

func (ReviewerSettings) TableName() string { return "reviewer_settings" }

// DefaultReviewerSettings 返回代码默认参数：无行时的兜底 + UI 首次打开的初值。
// 与 internal/agentcli 的包级默认 var 同口径（那边是 adapter 在「完全无配置」时的最后兜底）。
func DefaultReviewerSettings() ReviewerSettings {
	return ReviewerSettings{
		ID: 1, Concurrency: 2, TimeoutSec: 3600, LLMTimeoutSec: 1800, Effort: "",
		ScaleFilesPerStep: 10, ScaleMaxConcurrency: 8, ScaleSecPerFile: 90,
		ScaleSecPerRepo: 300, ScaleMaxTimeoutSec: 4 * 3600,
	}
}
