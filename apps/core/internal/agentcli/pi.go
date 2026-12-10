package agentcli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/wetee/ai-workflow/internal/config"
	"github.com/wetee/ai-workflow/internal/db"
)

// PiEnv pi adapter 运行环境（driver 经 env 注入，与旧 adapter.sh 一致）。
type PiEnv struct {
	WebURL     string // PI_WEB_URL（默认 http://pi-web:30141）
	Password   string // PI_WEB_PASSWORD（Basic Auth，用户名固定 pi）
	TimeoutSec int    // PI_TIMEOUT_SEC（默认 21600 = 6h）：整轮硬上限
	StallSec   int    // PI_STALL_SEC（默认 3600）：会话文件持续不增长 → 判定 agent 静默死亡
	PollSec    int    // PI_POLL_SEC（默认 5）
	// ReadOnlyNudgeCalls 只读催促阈值（默认 60）：工具调用达到该数量且 worktree 零改动 →
	// 发一条 steer 立即打断只读空转并要求落代码（0 关闭）。
	ReadOnlyNudgeCalls int
	Provider           string // PI_PROVIDER（必填）
	Model              string // PI_MODEL（必填）
	SessionDir         string // PI_SESSION_DIR（默认 /host/.pi/agent）
	HostRepo           string // PI_HOST_REPO（默认 /repo）：pi-web 所在主机上的仓库根，用于把容器内 /repo/... 的 cwd 翻译成宿主路径
}

// LoadPiEnv 从环境变量组装配置。
func LoadPiEnv() PiEnv {
	return PiEnv{
		WebURL:             envOr("PI_WEB_URL", "http://pi-web:30141"),
		Password:           os.Getenv("PI_WEB_PASSWORD"),
		TimeoutSec:         envInt("PI_TIMEOUT_SEC", 21600),
		StallSec:           envInt("PI_STALL_SEC", 3600),
		PollSec:            envInt("PI_POLL_SEC", 5),
		ReadOnlyNudgeCalls: envInt("PI_READONLY_NUDGE_CALLS", 60),
		Provider:           os.Getenv("PI_PROVIDER"),
		Model:              os.Getenv("PI_MODEL"),
		SessionDir:         envOr("PI_SESSION_DIR", "/host/.pi/agent"),
		HostRepo:           envOr("PI_HOST_REPO", "/repo"),
	}
}

// hostCwd 把容器内仓库路径（/repo/...）翻译成 pi-web 所在主机的路径。
// pi-web 容器化时两者相同（都挂 /repo）；宿主运行时 pi-web 看不到 /repo，
// 必须换成宿主真实仓库根（PI_HOST_REPO）。
func (e PiEnv) hostCwd(cwd string) string {
	if e.HostRepo == "/repo" || e.HostRepo == "" {
		return cwd
	}
	if cwd == "/repo" {
		return e.HostRepo
	}
	if strings.HasPrefix(cwd, "/repo/") {
		return e.HostRepo + cwd[len("/repo"):]
	}
	return cwd
}

// piStablePolls 完成判据的文件稳定次数（× PollSec 秒）。
// var 而非 const：单测需要把它调小，避免每个用例真等 6×pollSec。
var piStablePolls = 6

// normalizePiProvider provider 归一（S8 模型管理，与 evolve-driver 同源规则）：
// PI_MODEL + PI_BASE_URL 命中 model_profiles（sync_agents=1，即已同步进宿主
// pi-web models.json 的 "model-managed" provider）的档案时，把 PI_PROVIDER
// 改写为 "model-managed"；未命中（档案不存在 / 端点不匹配 / DB 不可达）保持
// 原值（宿主 models.json 手工维护的 provider，如 local）。
//
// 背景：provider/modelId 必须命中 pi-web 的模型目录，否则建会话被拒
// （"Model is not available in the enabled scope"）。模型同步只写受管
// provider，env 兑底的 provider 名与档案端点错位就会触发该错误。
func normalizePiProvider(logw io.Writer) {
	if strings.TrimSpace(os.Getenv("MYSQL_HOST")) == "" {
		return // adapter 独立运行且无 DB 配置：无法归一，保持 env
	}
	cfg := config.Load()
	dbHandle, err := db.Open(cfg)
	if err != nil {
		fmt.Fprintf(logw, "provider-normalize: mysql 连接失败，保持 PI_PROVIDER=%s: %v\n", os.Getenv("PI_PROVIDER"), err)
		return
	}
	defer func() {
		if sqlDB, err := dbHandle.DB.DB(); err == nil {
			_ = sqlDB.Close()
		}
	}()
	var p db.ModelProfile
	q := dbHandle.Where("sync_agents = 1 AND model = ?", strings.TrimSpace(os.Getenv("PI_MODEL")))
	base := strings.TrimSpace(os.Getenv("PI_BASE_URL"))
	if base == "" {
		base = strings.TrimSpace(os.Getenv("OPENAI_BASE_URL"))
	}
	if base != "" {
		q = q.Where("base_url = ?", base)
	}
	if err := q.Order("active DESC, id").First(&p).Error; err != nil {
		return // 未命中档案：保持 env
	}
	if os.Getenv("PI_PROVIDER") != "model-managed" {
		fmt.Fprintf(logw, "provider-normalize: PI_PROVIDER %q → %q（档案 %q，model %q）\n",
			os.Getenv("PI_PROVIDER"), "model-managed", p.Name, p.Model)
		_ = os.Setenv("PI_PROVIDER", "model-managed")
	}
	// 档案名与档案 model 同步（S8 模型管理）：model_profiles.model 是 pi-web 目录里的
	// 真实 modelId，档案展示名（name）可能与 modelId 不同（如 local-qwen3.8 vs
	// Qwen3.8-27B）；消费面只传档案名时会报 "Model is not available in the enabled scope"。
	if os.Getenv("PI_MODEL") != p.Model {
		fmt.Fprintf(logw, "provider-normalize: PI_MODEL %q → %q（档案 %q）\n",
			os.Getenv("PI_MODEL"), p.Model, p.Name)
		_ = os.Setenv("PI_MODEL", p.Model)
	}
}

// piFollowUpRetries "already processing" 时的重试次数（每 15s 一次，共 ~5 分钟）。
var piFollowUpRetries = 20

// piSetToolsRetries set_tools 对齐失败（非 "Session not found"）时的重试次数。
// 轮次边界 pi-web 会短暂报忙（agent 刚跑完、会话状态还没翻回来 / 正在流式输出），
// 这是暂态；直接 fail-fast 会让 driver cancel 整个任务、上一轮 coder 产出白费
// （2026-12-10 卡片 27 实测：轮次刚结束撞上报忙 → 整轮被杀 → 任务 cancelled）。
// 重试耗尽仍失败才失败返回，保留「不带坏工具集跑整轮」的保证。
var piSetToolsRetries = 10

// piSetToolsRetryDelay 每次 set_tools 重试的退避间隔（与 followUp 重试口径一致，15s）。
var piSetToolsRetryDelay = 15 * time.Second

// piReadOnlyNudges 单次 coder 运行内最多发几次只读催促（防刷屏）。
var piReadOnlyNudges = 2

// writeToolNames 视为「写操作」的工具名（pi 的写文件工具）。
var writeToolNames = map[string]bool{
	"write": true, "edit": true, "patch": true, "apply_patch": true,
	"str_replace": true, "multiedit": true, "notebook_edit": true,
}

// RunPi coder adapter（op=fix）：经 pi-web HTTP API 驱动 agent 改代码并上报 worktree 累计 diff。
// 走 pi-web 而非 pi CLI：对话记录在 pi-web UI 可见（人工可直接看 coder 每一步）。
// RunPi coder adapter（op=fix）：经 pi-web HTTP API 驱动 agent 改代码并上报 worktree 累计 diff。
// 走 pi-web 而非 pi CLI：对话记录在 pi-web UI 可见（人工可直接看 coder 每一步）。
func RunPi(in io.Reader, stdout, stderr io.Writer) error {
	p := &protoIO{stdout: stdout, stderr: stderr}

	var input FixInput
	if err := p.readInput(in, &input); err != nil {
		return err
	}
	if input.Op != "fix" {
		return p.fail("unsupported op: %s", input.Op)
	}
	if strings.TrimSpace(input.Task) == "" {
		return p.fail("missing task")
	}
	if input.Workdir == "" {
		return p.fail("missing workdir")
	}
	if st, err := os.Stat(input.Workdir); err != nil || !st.IsDir() {
		return p.fail("workdir not found: %s", input.Workdir)
	}

	env := LoadPiEnv()
	if env.Provider == "" {
		return p.fail("coder provider not configured: set PI_PROVIDER env")
	}
	if env.Model == "" {
		return p.fail("coder model not configured: set PI_MODEL env")
	}
	normalizePiProvider(p.stderr)
	env.Provider = os.Getenv("PI_PROVIDER")
	env.Model = os.Getenv("PI_MODEL")
	EnsureSafeDirectory(input.Workdir)

	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(env.TimeoutSec)*time.Second)
	defer cancel()

	client := newPiWeb(env)
	sessionID, err := p.submit(ctx, client, env, input)
	if err != nil {
		return err
	}
	p.logf("session=%s, waiting for agent to finish...", sessionID)

	if err := p.waitForAgent(ctx, env, client, sessionID, input.Workdir); err != nil {
		return err
	}

	diff := ""
	files := []string{}
	if GitAvailable(input.Workdir) {
		diff, files = CollectChanges(input.Workdir)
	}
	return p.emit(FixOutput{OK: true, Diff: diff, FilesChanged: files, SessionID: sessionID})
}

// submit 提交本轮 prompt：续接已有会话（followUp）或新建会话。
// 返回本轮使用的 session ID。
func (p *protoIO) submit(ctx context.Context, client *piWeb, env PiEnv, input FixInput) (string, error) {
	// 新建会话用完整提示词；续接只发上一轮反馈（session 已保留任务上下文）。
	full := BuildFixPrompt(input.Kind, input.Task, input.Files) + WorkdirGuard(input.Workdir)
	cont := BuildContinuePrompt(input.Feedback) + WorkdirGuard(input.Workdir)

	if input.SessionID != "" {
		// 去重：若 session 里最后一条 user 消息 == 本次要发的反馈，说明该反馈已排队/已处理
		// （LLM 慢时 followUp 会堆积；driver 重启复用 session 也会重发同一条）→ 跳过发送，
		// 直接进入等待循环（agent 跑完/文件稳定后检查 diff），避免同一反馈重复入队。
		if p.lastUserMessage(env.SessionDir, input.SessionID) == cont {
			// ⚠️ 去重命中 ≠ 已锚定：历史消息可能是旧版无工作目录守卫的纯反馈，而续接轮的
			// pi-web agent 进程 cwd 不可控（实测沿宿主仓库写盘）→ 不能盲等，必须 fail-fast。
			return "", p.fail("feedback %q already queued in session %s (agent busy?)", tail(cont, 120), input.SessionID)
		}
		// 显式对齐工具集：老会话可能创建于 coder 带工具预设之前，或停在旧的 default
		// 预设上（缺 grep/find/ls 就会只读空转）。这里必须真的把工具集对齐成功：对齐失败时
		// 本轮消息仍会被 followUp 投递，agent 就在工具集没对齐的状态下跑完整轮，无人值守链路里
		// 等于白烧一轮模型 → 先有界退避重试（alignTools），耗尽才失败返回；新建时
		// 工具集由 createSession 用同一份预设展开，两条路径口径一致。
		toolPreset := LoadCoderToolPreset(p.stderr)
		target := input.SessionID
		// set_tools 前置检查在 pi-web 里只认「会话文件已存在」；driver 预生成的 id 在会话文件
		// 落盘前会返回 404 "Session not found"。这种会话尚未创建 → 交给下面的新建路径（新建时
		// 用同一份预设展开工具集），不在此处判失败。其余失败（agent 正在流式输出、会话被重建
		// 失败等）说明工具集没对齐：先有界退避重试（轮次边界的报忙是暂态），重试耗尽仍失败
		// 才失败返回——继续 followUp 会让 agent 带着坏工具集跑完整轮，无人值守链路里等于白烧一轮。
		id, terr := p.alignTools(ctx, client, target, toolPreset)
		switch {
		case terr == nil:
			if id != target {
				p.logf("set_tools recreated session %s → %s", target, id)
				target = id
			}
		case strings.Contains(terr.Error(), "Session not found"):
			p.logf("session %s not created in pi-web yet, creating new...", input.SessionID)
			return p.createNewSession(ctx, client, env, input, full)
		default:
			return "", p.fail("align tools on session %s (preset=%s, tools=%v): %s",
				target, toolPreset, coderSessionToolNames(toolPreset), tail(terr.Error(), 300))
		}
		// streamingBehavior=followUp：agent 还在跑时消息排队（不拒绝），跑完自动处理。
		body, err := client.sendFollowUp(ctx, target, cont)
		if err != nil {
			p.logf("followUp request failed (%v), creating new session...", err)
			return p.createNewSession(ctx, client, env, input, full)
		}
		for i := 0; strings.Contains(body, "already processing") && i < piFollowUpRetries; i++ {
			p.logf("agent still processing, retrying in 15s...")
			select {
			case <-ctx.Done():
				return "", p.fail("pi-web agent timeout after %ds (session=%s)", env.TimeoutSec, input.SessionID)
			case <-time.After(15 * time.Second):
			}
			if body, err = client.sendFollowUp(ctx, target, cont); err != nil {
				break
			}
		}
		// agent 持续在处理（5 分钟仍未排队）→ 反馈实际已入队，直接等这一轮跑完，不新建会话
		// （新建会丢上下文且同一个任务出现两个 pi-web 会话）。
		if err == nil && strings.Contains(body, "already processing") {
			p.logf("agent still processing after retries, keeping session %s", input.SessionID)
			return input.SessionID, nil
		}
		// session 不存在（driver 预生成的 id 在 pi-web 里还没创建）→ 回退新建（完整提示词）。
		if err == nil && !strings.Contains(body, "Session not found") {
			if id := sessionIDFromBody(body, input.SessionID); id != "" {
				return id, nil
			}
		}
		p.logf("session %s not found in pi-web, creating new...", input.SessionID)
	}

	return p.createNewSession(ctx, client, env, input, full)
}

// alignTools 在已有会话上对齐工具集：成功返回生效会话 ID；"Session not found" 原样返回
// （调用方据此回退新建）；其余错误先按 piSetToolsRetries/piSetToolsRetryDelay 有界退避重试，
// 重试耗尽（或 ctx 取消）才返回最后的错误。
func (p *protoIO) alignTools(ctx context.Context, client *piWeb, sessionID, toolPreset string) (string, error) {
	id, err := client.setTools(ctx, sessionID, toolPreset)
	for i := 0; err != nil && !strings.Contains(err.Error(), "Session not found") && i < piSetToolsRetries; i++ {
		p.logf("set_tools on session %s failed (%s) → retry %d/%d in %s",
			sessionID, tail(err.Error(), 200), i+1, piSetToolsRetries, piSetToolsRetryDelay)
		select {
		case <-ctx.Done():
			p.logf("set_tools retry aborted: %v", ctx.Err())
			return id, err
		case <-time.After(piSetToolsRetryDelay):
		}
		if id, err = client.setTools(ctx, sessionID, toolPreset); err == nil {
			return id, nil
		}
	}
	return id, err
}

// createNewSession 新建 coder 会话：完整提示词 + 本次预设展开出的内置工具名数组。
// 新建与续接（setTools）两条路径都经 coderSessionToolNames 展开，工具集口径一致。
func (p *protoIO) createNewSession(ctx context.Context, client *piWeb, env PiEnv, input FixInput, prompt string) (string, error) {
	toolPreset := LoadCoderToolPreset(p.stderr)
	p.logf("creating pi-web session (cwd=%s, preset=%s, tools=%v)",
		env.hostCwd(input.Workdir), toolPreset, coderSessionToolNames(toolPreset))
	sessionID, err := client.createSession(ctx, env.hostCwd(input.Workdir), prompt, env.Provider, env.Model, toolPreset)
	if err != nil {
		// 错误文本已含上下文（如 "pi-web API returned error: {...}" / 网络错误）
		return "", p.fail("%s", tail(err.Error(), 500))
	}
	return sessionID, nil
}

// waitForAgent 等待 agent 完成。
//
// pi-web 的 RPC session 进程在 agent 完成后不退出（running 永远 true），不能靠
// GET /api/agent/[id] 的 running 字段判断完成。完成判据（双条件同时满足，避免两类误判）：
//   - ① 最后一条是「本轮终结的 assistant」：role=assistant 且 stopReason != toolUse
//     且 content 无 toolCall —— 排除 LLM 长思考时（最后一条是 toolResult，等下一轮）的误判，
//     否则会在首条消息未完成时就发下一轮 → follow-up 堆积。
//   - ② 会话文件大小连续 piStablePolls 次（默认 6×5s）不变 —— 排除空 assistant
//     （LLM 瞬态错误）造成的过早判定。
//
// 另有两道防线（2026-10-29 实测：pi-web 会话在 toolResult 之后循环静默停止，
// 无错误日志、无连接、无子进程，而上面两个判据永不满足 → 只能等 25h 硬超时）：
//   - 停滞检测：会话文件连续 StallSec（默认 3600s / 1 小时）不增长 → 立即失败，
//     让 driver 取消/重跑，而不是干等。
//     取 1 小时而非 30 分钟：本地模型（Qwen3.8-27B @ llama.cpp）冷启动/大上下文预填
//     阶段只算不输出，会话文件长时间不增长，阈值太短会误杀正常推理（2026-10-29）。
//   - 只读催促：工具调用已达 ReadOnlyNudgeCalls 且 worktree 零改动 → 发 steer
//     立即打断只读空转并要求落代码（followUp 会排队到本轮结束，agent 可能继续空转数十分钟）。
func (p *protoIO) waitForAgent(ctx context.Context, env PiEnv, client *piWeb, sessionID, workdir string) error {
	pollSec := env.PollSec
	if pollSec < 1 {
		pollSec = 1
	}
	deadline := time.Now().Add(time.Duration(env.TimeoutSec) * time.Second)
	stable := 0
	var lastSize int64 = -1
	lastProgress := time.Now() // 会话文件最后一次变化的时间（停滞检测基准）
	nudgeAt := env.ReadOnlyNudgeCalls
	nudges := 0
	tick := 0

	timer := time.NewTimer(time.Duration(pollSec) * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return p.fail("pi-web agent timeout after %ds (session=%s)", env.TimeoutSec, sessionID)
		case <-timer.C:
		}
		if time.Now().After(deadline) {
			return p.fail("pi-web agent timeout after %ds (session=%s)", env.TimeoutSec, sessionID)
		}
		// 停滞检测：文件不增长超过 StallSec → agent 已静默死亡，快速失败。
		// 放在会话文件存在性判断之前：会话文件一直不出现也算停滞（旧逻辑会干等硬超时）。
		if env.StallSec > 0 && time.Since(lastProgress) > time.Duration(env.StallSec)*time.Second {
			p.logf("stall detected: no session progress for %ds (session=%s)", env.StallSec, sessionID)
			return p.fail("pi-web agent stalled: no session progress for %ds (session=%s)",
				env.StallSec, sessionID)
		}
		file := SessionFileByID(env.SessionDir, sessionID)
		if file == "" {
			// 会话文件还没出现（pi-web 还在初始化）→ 继续等
			timer.Reset(time.Duration(pollSec) * time.Second)
			continue
		}
		size := fileSize(file)
		terminal := LastMessageTerminal(file)
		if size != lastSize {
			lastSize = size
			lastProgress = time.Now()
			stable = 0
		} else if terminal && size > 0 {
			stable++
			if stable >= piStablePolls {
				p.logf("agent finished (session=%s, last=assistant no toolCall, size stable %dB for %ds)",
					sessionID, size, piStablePolls*pollSec)
				return nil
			}
		} else {
			stable = 0
		}

		// 只读催促：每 6 个轮询（30s）才解析一次会话，避免大会话文件被频繁扫描。
		// agent 已产出终结回复（正在稳定判定中）时不再催：steer 会滞留到下一轮，
		// 下一轮一开始就收到「停止探索」反而误伤。
		tick++
		if client != nil && !terminal && env.ReadOnlyNudgeCalls > 0 && tick%6 == 0 && nudges < piReadOnlyNudges {
			calls, writes := countToolCalls(file)
			if calls >= nudgeAt && writes == 0 && !HasChanges(workdir) {
				nudges++
				nudgeAt += env.ReadOnlyNudgeCalls
				// 去重：上一条催促还在 pi-web 队列里未消费（agent 慢，催促堆积）→ 跳过本次。
				// 否则同一条「只读不写」催促会堆积 N 份，LLM 恢复后被重复提示刷屏
				//（2026-11-11 实测：62 次调用后连续多条同文案 followUp）。
				// 优先查 pi-web 真实队列（get_state.queuedMessages.{steering,followUp}，
				// 含正在处理中的那条）；查询失败回退会话文件比对（只能覆盖「最后一条是催促且未消费」）。
				if p.lastUserMessage(env.SessionDir, sessionID) == readOnlyNudgeMessage(calls) {
					p.logf("read-only nudge already queued (session=%s), skipping", sessionID)
					continue
				}
				if client.queuePendingCount(ctx, sessionID) > 0 {
					p.logf("pending queue not drained (session=%s), skipping nudge", sessionID)
					continue
				}
				p.logf("read-only spiral: %d tool calls, 0 writes → steering agent (session=%s)", calls, sessionID)
				body, err := client.sendSteer(ctx, sessionID, readOnlyNudgeMessage(calls))
				if err != nil {
					p.logf("nudge failed: %v", err)
				} else {
					p.logf("nudge sent: %s", tail(strings.TrimSpace(body), 120))
				}
			}
		}
		timer.Reset(time.Duration(pollSec) * time.Second)
	}
}

// ---- 会话文件（pi-web 写在 $PI_SESSION_DIR/sessions/<cwd-hash>/<ts>_<id>.jsonl）----

// readOnlyNudgeMessage 只读催促文案：明确要求立即落代码（先骨架后完善）。
func readOnlyNudgeMessage(calls int) string {
	return fmt.Sprintf("你已经执行了 %d 次工具调用，但 worktree 里没有任何文件改动（只读不写）。"+
		"请立即停止探索，用 write/edit 创建或修改文件：先落一个最小可运行骨架，再迭代完善。"+
		"继续只读不写本轮将判定失败。", calls)
}

// lastUserMessage 会话里最后一条 user 消息文本（content 为 string 或 [{type:text,text:...}]）。
func (p *protoIO) lastUserMessage(sessionDir, id string) string {
	file := SessionFileByID(sessionDir, id)
	if file == "" {
		return ""
	}
	last := ""
	for _, line := range tailLines(file, 80) {
		var entry struct {
			Message *struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal([]byte(line), &entry) != nil || entry.Message == nil {
			continue
		}
		if entry.Message.Role == "user" {
			last = messageText(entry.Message.Content)
		}
	}
	return strings.TrimSpace(last)
}
