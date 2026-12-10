package agentcli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/wetee/ai-workflow/internal/config"
	"github.com/wetee/ai-workflow/internal/db"
)

// OCREnv reviewer adapter 运行环境（driver 经 env 注入 + 容器 env 兜底）。
type OCREnv struct {
	Bin         string // OCR_BIN（默认 $HOME/.npm-global/bin/ocr，再兜底 PATH）
	Provider    string // OCR_PROVIDER（必填：确定性运行，缺省快速失败而非交互式提示）
	Model       string // OCR_MODEL（可选）
	Concurrency int    // OCR_CONCURRENCY（默认 2；实际按改动文件量放大，见 scaleOCRForVolume）
	Effort      string // OCR_EFFORT（low|medium|high，空 = ocr 默认 medium）
	TimeoutSec  int    // OCR_TIMEOUT_SEC（默认 3600：跨仓库共享总预算；实际按改动文件量放大，见 scaleOCRForVolume）
	LLMTimeout  int    // OCR_LLM_TIMEOUT（默认 1800：单请求 LLM 超时，秒）
}

// LoadOCREnv 从环境变量组装配置。
func LoadOCREnv() OCREnv {
	bin := strings.TrimSpace(os.Getenv("OCR_BIN"))
	if bin == "" {
		if home, err := os.UserHomeDir(); err == nil {
			p := filepath.Join(home, ".npm-global", "bin", "ocr")
			if st, err := os.Stat(p); err == nil && !st.IsDir() {
				bin = p
			}
		}
	}
	if bin == "" {
		if p, err := exec.LookPath("ocr"); err == nil {
			bin = p
		}
	}
	return OCREnv{
		Bin:         bin,
		Provider:    strings.TrimSpace(os.Getenv("OCR_PROVIDER")),
		Model:       strings.TrimSpace(os.Getenv("OCR_MODEL")),
		Concurrency: envInt("OCR_CONCURRENCY", 2),
		Effort:      strings.TrimSpace(os.Getenv("OCR_EFFORT")),
		TimeoutSec:  envInt("OCR_TIMEOUT_SEC", 3600),
		LLMTimeout:  envInt("OCR_LLM_TIMEOUT", 1800),
	}
}

// RunOCR reviewer adapter（op=review）：跑 ocr CLI 评审 workdir 的 git 变更，
// 把输出映射为协议评论（error|warning|info）。
func RunOCR(in io.Reader, stdout, stderr io.Writer) error {
	p := &protoIO{stdout: stdout, stderr: stderr}

	var input ReviewInput
	if err := p.readInput(in, &input); err != nil {
		return err
	}
	if input.Op != "review" {
		return p.fail("unsupported op: %s", input.Op)
	}
	if input.Workdir == "" {
		return p.fail("missing workdir")
	}
	if st, err := os.Stat(input.Workdir); err != nil || !st.IsDir() {
		return p.fail("workdir not found: %s", input.Workdir)
	}

	env := LoadOCREnv()
	if env.Bin == "" {
		return p.fail("ocr CLI not found (npm i -g @alibaba-group/open-code-review)")
	}
	if env.Provider == "" {
		// 必须显式提供 provider：ocr 无配置时会在 /dev/tty 交互式提示而挂起
		return p.fail("reviewer provider not configured: set OCR_PROVIDER env or run 'ocr config provider'")
	}
	normalizeOCRProvider(p.stderr)
	env.Provider = strings.TrimSpace(os.Getenv("OCR_PROVIDER"))
	env.Model = strings.TrimSpace(os.Getenv("OCR_MODEL"))
	EnsureSafeDirectory(input.Workdir)

	timeout := env.TimeoutSec
	if timeout <= 0 {
		timeout = 3600
	}
	env.TimeoutSec = timeout

	// 主仓库 + 每个子仓库（嵌套 worktree）分别评审：子仓库是独立 git 仓库，主仓库
	// git 看不到其内部改动（gitlink），必须进子仓库 worktree 单独跑 ocr，否则
	// 「no items were selected」→ 0 条评论（2026-10-27 实测：tee-node 子仓库任务）。
	// 子仓库评论的 file 路径加 apps/<name>/ 前缀，与 diff / scope 校验同口径。
	type repoTarget struct {
		dir    string
		prefix string
	}
	targets := []repoTarget{{dir: input.Workdir, prefix: ""}}
	for _, sr := range SubRepoDirs(input.Workdir) {
		targets = append(targets, repoTarget{dir: filepath.Join(input.Workdir, sr), prefix: sr + "/"})
	}

	// 按改动文件量放大并发与总预算。必须在 ctx 创建前：总预算就是 ctx 的寿命，
	// 而 ctx 跨所有仓库共享——旧口径 3600s 平摊到多子仓库大 diff 任务必然烧满失败
	// （2026-12-10 实测：10 子仓库任务 reviewer 反复超时/失败）。
	files := diffFileCount(input.Diff)
	scale := applyOCRSettings(&env, input.Settings)
	timeout = scaleOCRForVolume(&env, files, len(targets), scale)
	p.logf("review volume: files=%d repos=%d → concurrency=%d timeout=%ds",
		files, len(targets), env.Concurrency, timeout)

	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeout)*time.Second)
	defer cancel()

	// 生成产物（锁文件 / 构建输出 / ABI 绑定 / .env 等）不送审：
	// 内置默认表 + apps/<app>/.aiflow 的 review_ignore（路径由 driver 经 OCR_EXCLUDE 传入）。
	// 它们没有可“修”的语义，否则 reviewer 会反复报 error 把任务卡在重修循环（2026-10-28）。
	exclude := ReviewExcludePatterns(SplitExcludePatterns(os.Getenv("OCR_EXCLUDE")))

	var all []Comment
	sessions := map[string]bool{}
	start := time.Now()
	if input.StartUnix > 0 {
		start = time.Unix(input.StartUnix, 0)
	}
	for _, t := range targets {
		EnsureSafeDirectory(t.dir)
		raw, err := runOCRRepo(ctx, env, t.dir, input.Base, timeout, exclude)
		if err != nil {
			return p.fail("%s", err.Error())
		}
		// 本轮 ocr 会话 ID（board 卡片「reviewer 会话」入口据此定位会话文件）：
		// 扫本仓库会话目录里 mtime 不早于本次启动的会话（多轮评审取最新一个）。
		if sid := latestRepoSession(t.dir, start); sid != "" {
			sessions[sid] = true
		}
		comments := parseOCRComments(raw)
		// 兜底过滤：即使 ocr 的 --exclude 未生效（版本差异/规则覆盖），生成产物评论也不进入打回判定
		if len(comments) > 0 {
			kept := make([]Comment, 0, len(comments))
			skipped := 0
			for _, c := range comments {
				if c.File != "" && ReviewExcludedWithPatterns(c.File, exclude) {
					skipped++
					continue
				}
				kept = append(kept, c)
			}
			if skipped > 0 {
				p.logf("review ignore: dropped %d comments on generated files", skipped)
			}
			comments = kept
		}
		if t.prefix != "" {
			for i := range comments {
				if comments[i].File != "" {
					comments[i].File = t.prefix + comments[i].File
				}
			}
		}
		p.logf("ocr repo=%s comments=%d", t.dir, len(comments))
		all = append(all, comments...)
	}
	return p.emit(ReviewOutput{OK: true, Comments: dedupComments(all), Sessions: sessionList(sessions)})
}

// latestRepoSession 返回该仓库（按 ocr 的 repo 目录哈希分目录）在 start 之后启动的最新会话 ID。
// 任何失败返回空串（尽力而为，绝不阻断评审）。
func latestRepoSession(repoDir string, start time.Time) string {
	root := filepath.Join(ocrSessionsRoot(), repoHashName(repoDir))
	entries, err := os.ReadDir(root)
	if err != nil {
		return ""
	}
	best := ""
	var bestTime time.Time
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		st, err := e.Info()
		if err != nil || st.ModTime().Before(start.Add(-5*time.Second)) {
			continue // 历史会话（早于本次运行）不算
		}
		if best == "" || st.ModTime().After(bestTime) {
			best, bestTime = strings.TrimSuffix(e.Name(), ".jsonl"), st.ModTime()
		}
	}
	return best
}

// ocrSessionsRoot ocr 会话根目录（$OCR_SESSION_DIR，默认 ~/.opencodereview/sessions）。
func ocrSessionsRoot() string {
	if v := strings.TrimSpace(os.Getenv("OCR_SESSION_DIR")); v != "" {
		return filepath.Join(v, "sessions")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".opencodereview", "sessions")
}

// repoHashName ocr 的仓库会话目录名：绝对路径 → '/' 换 '-'、去前导 '-'。
// （与 ocr CLI 目录命名同规则；两者必须同步，否则 board 侧拼不出会话文件路径。）
func repoHashName(repoDir string) string {
	n := strings.ReplaceAll(filepath.Clean(repoDir), "/", "-")
	return strings.TrimPrefix(n, "-")
}

// sessionList map → 排序切片。
func sessionList(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for s := range m {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

// normalizeOCRProvider provider 归一（S8 模型管理，与 evolve-driver/pi 同源规则）：
// OCR_MODEL + OCR_BASE_URL 命中 model_profiles（sync_agents=1，即已同步进宿主
// ~/.opencodereview/config.json 的 "model-managed/<档案名>" 子 provider）的档案时，
// 把 OCR_PROVIDER 改写为 "model-managed/<档案名>"、OCR_MODEL 改写为档案 model；
// 未命中（档案不存在 / 端点不匹配 / DB 不可达）保持原值（宿主 config.json 手工维护
// 的 provider，如 local）。
//
// 背景：ocr 的 custom provider "model-managed" 父 provider 只聚合 models 列表、无
// url（多档案多 endpoint），用它当 --provider 会被拒：
// "custom provider \"model-managed\" requires a url field for protocol \"openai\""；
// 必须指向带 endpoint 的子 provider（model-managed/<档案名>）。
func normalizeOCRProvider(logw io.Writer) {
	if strings.TrimSpace(os.Getenv("MYSQL_HOST")) == "" {
		return // adapter 独立运行且无 DB 配置：无法归一，保持 env
	}
	cfg := config.Load()
	dbHandle, err := db.Open(cfg)
	if err != nil {
		fmt.Fprintf(logw, "provider-normalize: mysql 连接失败，保持 OCR_PROVIDER=%s: %v\n", os.Getenv("OCR_PROVIDER"), err)
		return
	}
	defer func() {
		if sqlDB, err := dbHandle.DB.DB(); err == nil {
			_ = sqlDB.Close()
		}
	}()
	var p db.ModelProfile
	q := dbHandle.Where("sync_agents = 1 AND model = ?", strings.TrimSpace(os.Getenv("OCR_MODEL")))
	if base := strings.TrimSpace(os.Getenv("OCR_BASE_URL")); base != "" {
		q = q.Where("base_url = ?", base)
	}
	if err := q.Order("active DESC, id").First(&p).Error; err != nil {
		return // 未命中档案：保持 env
	}
	want := "model-managed/" + p.Name // 与 approval.managedProviderName 同值（跨包不导出）
	if os.Getenv("OCR_PROVIDER") != want {
		fmt.Fprintf(logw, "provider-normalize: OCR_PROVIDER %q → %q（档案 %q，model %q）\n",
			os.Getenv("OCR_PROVIDER"), want, p.Name, p.Model)
		_ = os.Setenv("OCR_PROVIDER", want)
	}
	if os.Getenv("OCR_MODEL") != p.Model {
		fmt.Fprintf(logw, "provider-normalize: OCR_MODEL %q → %q（档案 %q）\n",
			os.Getenv("OCR_MODEL"), p.Model, p.Name)
		_ = os.Setenv("OCR_MODEL", p.Model)
	}
}

// reviewer 放大口径默认值（2026-12-10）：2 并发 + 3600s 总预算是按「单仓库小 diff」定的；
// 多子仓库 + 几十上百文件的任务在旧口径下必然烧满共享总预算（11 个仓库平摊 1 小时）。
// 包级 var 便于测试注入；运行期由 board UI 配置（reviewer_settings 表）经 applyOCRSettings 覆盖。
var (
	ocrFilesPerConcStep = 10       // 每 10 个改动文件 +1 并发
	ocrMaxConcurrency   = 8        // 并发上限：再大 LLM 侧排队/限流反而更慢
	ocrSecPerFile       = 90       // 每个改动文件追加的总预算秒数
	ocrSecPerRepo       = 300      // 每个额外仓库的固定开销（会话启动/上下文装载）
	ocrMaxTimeoutSec    = 4 * 3600 // 总预算上限（外侧 exec 超时 42000s 兜得住）
)

// ocrScaleParams 放大口径（UI 可配；见 applyOCRSettings）。
type ocrScaleParams struct {
	FilesPerStep   int // 每 N 个改动文件 +1 并发
	MaxConcurrency int // 并发上限
	SecPerFile     int // 每个改动文件追加的总预算秒数
	SecPerRepo     int // 每个额外仓库的固定开销
	MaxTimeoutSec  int // 总预算上限
}

func defaultOCRScaleParams() ocrScaleParams {
	return ocrScaleParams{
		FilesPerStep: ocrFilesPerConcStep, MaxConcurrency: ocrMaxConcurrency,
		SecPerFile: ocrSecPerFile, SecPerRepo: ocrSecPerRepo, MaxTimeoutSec: ocrMaxTimeoutSec,
	}
}

// applyOCRSettings 把 UI 下发的参数（reviewer_settings 表，driver 经 input 送来）覆盖到 env
// 与放大口径，返回生效的放大口径。s == nil（driver 未下发）= 全代码默认；
// 字段 0 = 不覆盖（effort 空 = 不覆盖）。scale_sec_per_* 允许有意设 0，故用 >=0 判定
// （与其余字段「0=不覆盖」口径不同，见 db.ReviewerSettings 注释）。
// ⚠️ 因此 producer 必须下发**全字段**：JSON 缺字段会解码成 0，scale_sec_per_* 会被当成
// 「有意设 0」。现有唯一 producer 是 evolve-driver（从 reviewer_settings 行整行读出），
// 行内永远有值（默认 300），不存在缺字段歧义；新增 producer 时必须发全字段。
func applyOCRSettings(env *OCREnv, s *OCRSettings) ocrScaleParams {
	p := defaultOCRScaleParams()
	if s == nil {
		return p
	}
	if s.Concurrency > 0 {
		env.Concurrency = s.Concurrency
	}
	if s.TimeoutSec > 0 {
		env.TimeoutSec = s.TimeoutSec
	}
	if s.LLMTimeoutSec > 0 {
		env.LLMTimeout = s.LLMTimeoutSec
	}
	if e := strings.TrimSpace(s.Effort); e != "" {
		env.Effort = e
	}
	if s.ScaleFilesPerStep > 0 {
		p.FilesPerStep = s.ScaleFilesPerStep
	}
	if s.ScaleMaxConcurrency > 0 {
		p.MaxConcurrency = s.ScaleMaxConcurrency
	}
	if s.ScaleSecPerFile > 0 {
		p.SecPerFile = s.ScaleSecPerFile
	}
	if s.ScaleSecPerRepo >= 0 {
		p.SecPerRepo = s.ScaleSecPerRepo
	}
	if s.ScaleMaxTimeoutSec > 0 {
		p.MaxTimeoutSec = s.ScaleMaxTimeoutSec
	}
	return p
}

// scaleOCRForVolume 按改动文件数与仓库数放大并发与总超时预算（原地改 env.Concurrency /
// env.TimeoutSec），返回放大后的总预算秒数。files<=0（空 diff，正常不会进 reviewer）不放大。
func scaleOCRForVolume(env *OCREnv, files, repos int, p ocrScaleParams) int {
	if p.FilesPerStep <= 0 {
		p.FilesPerStep = ocrFilesPerConcStep
	}
	if p.MaxConcurrency <= 0 {
		p.MaxConcurrency = ocrMaxConcurrency
	}
	if p.MaxTimeoutSec <= 0 {
		p.MaxTimeoutSec = ocrMaxTimeoutSec
	}
	if files <= 0 {
		return env.TimeoutSec
	}
	if c := env.Concurrency + files/p.FilesPerStep; c > p.MaxConcurrency {
		env.Concurrency = p.MaxConcurrency
	} else {
		env.Concurrency = c
	}
	t := env.TimeoutSec + files*p.SecPerFile
	if repos > 1 {
		t += (repos - 1) * p.SecPerRepo
	}
	if t > p.MaxTimeoutSec {
		t = p.MaxTimeoutSec
	}
	env.TimeoutSec = t
	return t
}

// diffFileCount 数 diff 里的文件头（行首 diff --git a/... b/...）：未跟踪新文件经
// git diff --no-index 也带同样的头，故一份 diff 即全部改动文件数（hunk 正文里的同名字符串不算）。
func diffFileCount(diff string) int {
	n := 0
	for _, line := range strings.Split(diff, "\n") {
		if strings.HasPrefix(line, "diff --git ") {
			n++
		}
	}
	return n
}

// runOCRRepo 在单个 git 仓库（主仓库或子仓库 worktree）内跑 ocr，返回原始 JSON 输出。
// 超时 / 非零退出 / 评审 failed 均返回 error（由调用方 fail 上报）。
func runOCRRepo(ctx context.Context, env OCREnv, repoDir, base string, timeout int, exclude []string) (string, error) {
	args := []string{"review", "--format", "json", "--audience", "agent", "--provider", env.Provider}
	if env.Model != "" {
		args = append(args, "--model", env.Model)
	}
	args = append(args, "--concurrency", strconv.Itoa(env.Concurrency))
	// ocr 内置「并发任务总预算」--timeout 单位是分钟；与外侧进程超时对齐。
	minutes := timeout / 60
	if minutes < 1 {
		minutes = 1
	}
	args = append(args, "--timeout", strconv.Itoa(minutes))
	if env.Effort != "" {
		args = append(args, "--effort", env.Effort)
	}
	// 生成产物不送审（内置默认表 + apps/<app>/.aiflow 的 review_ignore）。
	if len(exclude) > 0 {
		args = append(args, "--exclude", strings.Join(exclude, ","))
	}
	// ocr 1.9.x：--from 必须配 --to。worktree 场景 coder 改动为未提交工作区变更
	//（HEAD == base）→ 不带 --from/--to，review 工作区（staged+unstaged+untracked）；
	// HEAD 领先 base（有 commit）→ 分支 diff 模式 --from base --to HEAD。
	if base != "" {
		if strings.TrimSpace(gitOut("", gitIn(repoDir, "rev-list", base+"..HEAD")...)) != "" {
			args = append(args, "--from", base, "--to", "HEAD")
		}
	}

	cmd := exec.CommandContext(ctx, env.Bin, args...)
	cmd.Dir = repoDir
	cmd.Stdin = strings.NewReader("") // </dev/null：避免 ocr 交互式提示挂起
	// 单请求 LLM 超时：默认 300 偏小（reasoning 模型单轮思考常超）→ 放宽，外侧进程超时兜底。
	cmd.Env = append(os.Environ(), "OCR_LLM_TIMEOUT="+strconv.Itoa(env.LLMTimeout))
	var out, errOut bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errOut

	runErr := cmd.Run()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return "", fmt.Errorf("ocr timeout after %ds: stderr=%s", timeout, tail(strings.TrimSpace(errOut.String()), 300))
	}
	if runErr != nil {
		code := -1
		var ee *exec.ExitError
		if errors.As(runErr, &ee) {
			code = ee.ExitCode()
		}
		detail := strings.TrimSpace(out.String() + "\n" + errOut.String())
		return "", fmt.Errorf("ocr exited with code %d: %s", code, tail(detail, 500))
	}
	// JSON 结果在 stdout（--audience agent 时进度只在 stderr），解析不受进度行干扰。
	trimmedOut := strings.TrimSpace(out.String())
	// ocr v1.13 的 --format json 是「run manifest」（status/manifest/coverage + comments）：
	// 必须区分「评审完且无问题」与「评审未做完」（skipped/failed）——
	// 后者若当干净通过，会把 failed 评审放行到上游，与 error 级即打回的设计相背。
	if status, failed, isManifest := ocrRunManifest(trimmedOut); isManifest {
		if status == "failed" || failed > 0 {
			return "", fmt.Errorf("ocr review failed (status=%s, failed_items=%d): %s",
				status, failed, tail(trimmedOut, 400))
		}
	}
	return trimmedOut, nil
}

// ---- ocr 输出 → 协议评论 ----

// mustJSON 序列化（失败返回空串；仅用于兜底展示）。
func mustJSON(v any) string {
	s, err := jsonCompact(v)
	if err != nil {
		return fmt.Sprintf("%v", v)
	}
	return s
}
