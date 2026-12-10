import { useState } from "react";
import { Loader2, Trash2, Check, Pencil, Plus } from "lucide-react";
import {
  listModelProfiles,
  createModelProfile,
  updateModelProfile,
  deleteModelProfile,
  applyModelProfile,
  type ModelProfile,
  type ModelProfileBody,
} from "../api";
import { useAsync } from "../hooks";

// 模型管理（S8）：模型档案（model_profiles 表）维护 + 设为默认（active 唯一）。
// 档案 = 接入配置（provider/model/base_url/key）+ 能力参数（上下文长度/回复长度/
// 支持的思考强度）。默认模型驱动：
//   - core（Go 核心 LLM：api/audit/ops-report…）：分钟级 ticker 拉取热切；
//   - aiflow（ai-flow 网关）：设默认时推 model_list + /reload，全部 agent 立即切换；
//   - coder / reviewer（进化链 evolve-driver）：agent 未单独绑定时兜底，下轮进化执行生效。
// S8.1：sync_agents（默认开）的档案在设默认时同步进 agent 框架的模型目录：
// ai-flow model_list、pi-web ~/.pi/agent/models.json（contextWindow/maxTokens
// 取档案能力参数）、ocr ~/.opencodereview/config.json（evolve-driver 另有 5 分钟兜底 ticker）。
// 档案不管理「作用到哪个 agent」：per-agent 选模型在「Agent 管理」页配置（优先级高于默认）。
// api_key 保存后不回显（编辑留空 = 不改）。

interface Draft {
  id: number | null; // null = 新建
  name: string;
  provider: string;
  model: string;
  base_url: string;
  api_key: string;
  embedding_model: string;
  context_length: string; // tokens，空 = 未设置（默认 262144）
  max_output_tokens: string; // tokens，空 = 未设置（默认 32000）
  thinking_levels: string; // 逗号分隔，如 low,medium,high
  sync_agents: boolean;
  note: string;
}

const emptyDraft = (): Draft => ({
  id: null,
  name: "",
  provider: "openai",
  model: "",
  base_url: "",
  api_key: "",
  embedding_model: "",
  context_length: "",
  max_output_tokens: "",
  thinking_levels: "",
  sync_agents: true,
  note: "",
});

const draftFromProfile = (p: ModelProfile): Draft => ({
  id: p.id,
  name: p.name,
  provider: p.provider || "openai",
  model: p.model,
  base_url: p.base_url,
  api_key: "",
  embedding_model: p.embedding_model,
  context_length: p.context_length ? String(p.context_length) : "",
  max_output_tokens: p.max_output_tokens ? String(p.max_output_tokens) : "",
  thinking_levels: p.thinking_levels || "",
  sync_agents: p.sync_agents == null ? true : p.sync_agents === 1,
  note: p.note,
});

// 各厂商推荐思考强度档位（点选切换 / 整组填入；字段仍可自由编辑）。
// 依据：ai-flow ThinkingLevel 规范集（off/low/medium/high/xhigh/adaptive，
// pkg/agent/thinking.go）+ 各厂商 API 枚举与本仓映射实现（anthropic
// budget_tokens 4k/16k/32k/64k、deepseek reasoning_effort high/max、gemini
// thinkingLevel、qwen/glm/doubao 思考开关）。按 provider+model 匹配，先具体后泛化。
interface ThinkingPreset {
  label: string;
  match: RegExp;
  levels: string[];
  note?: string;
}

const THINKING_PRESETS: ThinkingPreset[] = [
  { label: "Claude", match: /claude|anthropic/i, levels: ["off", "low", "medium", "high", "xhigh", "adaptive"], note: "adaptive 仅 Claude 4.6+；low/medium/high/xhigh → budget 4k/16k/32k/64k" },
  { label: "DeepSeek", match: /deepseek/i, levels: ["off", "low", "medium", "high", "xhigh"], note: "low/medium/high → 上游 effort=high，xhigh → max；不支持 adaptive" },
  { label: "Qwen", match: /qwen|dashscope/i, levels: ["off", "low", "high", "xhigh"], note: "无 medium 档" },
  { label: "GLM", match: /\bglm|zhipu|\bzai\b/i, levels: ["off", "high"], note: "thinking 开关二值，off = 关闭" },
  { label: "Doubao", match: /doubao|volcengine|volces/i, levels: ["off", "high"], note: "thinking 开关二值，off = 关闭" },
  { label: "Gemini", match: /gemini|google/i, levels: ["off", "minimal", "low", "medium", "high"], note: "3.x 原生档（Pro 无 minimal）；2.5 走 thinkingBudget" },
  { label: "OpenAI", match: /openai|gpt|o[134]\b/i, levels: ["off", "minimal", "low", "medium", "high"], note: "reasoning_effort 原生枚举" },
];
const THINKING_GENERIC: ThinkingPreset = { label: "通用", match: /.*/, levels: ["off", "low", "medium", "high", "xhigh"], note: "未匹配到厂商，ai-flow 规范档" };

function matchThinkingPreset(provider: string, model: string): ThinkingPreset {
  const s = `${provider} ${model}`.toLowerCase();
  return THINKING_PRESETS.find((p) => p.match.test(s)) ?? THINKING_GENERIC;
}

// 切换档位后重排：已知档按预置表顺序，自定义值追加在后。
function toggleLevelIn(order: string[], cur: string[], lv: string): string {
  const set = new Set(cur);
  if (set.has(lv)) set.delete(lv);
  else set.add(lv);
  return [...order.filter((x) => set.has(x)), ...[...set].filter((x) => !order.includes(x))].join(",");
}

function fmtTime(v: string | null | undefined): string {
  if (!v) return "—";
  return v.replace("T", " ").slice(0, 19);
}

export function Models() {
  const { data: models, loading, error, reload } = useAsync<ModelProfile[]>(
    () => listModelProfiles(),
    [],
  );
  const list = models ?? [];

  const [draft, setDraft] = useState<Draft | null>(null);
  const [saving, setSaving] = useState(false);
  const [applyingId, setApplyingId] = useState<number | null>(null);
  const [msg, setMsg] = useState("");
  const [errMsg, setErrMsg] = useState("");

  const notify = (okMsg: string) => {
    setMsg(okMsg);
    setErrMsg("");
  };
  const notifyErr = (e: unknown) => {
    setErrMsg(e instanceof Error ? e.message : String(e));
    setMsg("");
  };

  const onSave = async () => {
    if (!draft) return;
    if (!draft.name.trim() || !draft.model.trim()) {
      notifyErr("name 与 model 必填");
      return;
    }
    setSaving(true);
    try {
      const body: ModelProfileBody = {
        name: draft.name.trim(),
        provider: draft.provider.trim() || "openai",
        model: draft.model.trim(),
        base_url: draft.base_url.trim(),
        embedding_model: draft.embedding_model.trim(),
        context_length: parseInt(draft.context_length, 10) || 0,
        max_output_tokens: parseInt(draft.max_output_tokens, 10) || 0,
        thinking_levels: draft.thinking_levels.trim(),
        sync_agents: draft.sync_agents,
        note: draft.note.trim(),
      };
      if (draft.api_key) body.api_key = draft.api_key;
      if (draft.id == null) await createModelProfile(body);
      else await updateModelProfile(draft.id, body);
      setDraft(null);
      notify(`已保存模型档案「${draft.name}」`);
      await reload();
    } catch (e) {
      notifyErr(e);
    } finally {
      setSaving(false);
    }
  };

  const onApply = async (p: ModelProfile) => {
    setApplyingId(p.id);
    try {
      const r = await applyModelProfile(p.id);
      const parts = [`已将「${p.name}」设为默认模型：core 侧分钟级热切生效`];
      if (typeof r.aiflow === "string") parts.push(`ai-flow：${r.aiflow}`);
      if (r.agents && typeof r.agents === "object") {
        for (const [k, v] of Object.entries(r.agents)) parts.push(`${k}：${v}`);
      }
      notify(parts.join("；"));
      await reload();
    } catch (e) {
      notifyErr(e);
    } finally {
      setApplyingId(null);
    }
  };

  const onDelete = async (p: ModelProfile) => {
    if (!window.confirm(`删除模型档案「${p.name}」？`)) return;
    try {
      await deleteModelProfile(p.id);
      notify(`已删除「${p.name}」`);
      await reload();
    } catch (e) {
      notifyErr(e);
    }
  };

  const inputCls =
    "w-full bg-black/40 border border-(--border-default) px-2 py-1.5 text-xs text-white focus:border-white outline-none";

  return (
    <div className="p-6 h-full w-full overflow-auto">
      <div className="flex items-center justify-between mb-4">
        <div>
          <h1 className="text-lg font-bold tracking-tight text-white">模型管理</h1>
          <p className="text-[11px] text-(--text-muted) mt-0.5">
            模型档案（model_profiles）· 「设为默认」后全局生效：core 分钟级热切 · ai-flow 即时推送并热更全部 agent · coder/reviewer 未绑定时兜底 · 勾选「agent 目录」的档案同步进 pi-web/ocr 可选模型列表（能力参数随目录下发）· per-agent 选模型在「Agent 管理」页配置（优先级高于默认）
          </p>
        </div>
        <div className="flex items-center gap-2">
          <button
            type="button"
            onClick={() => { setDraft(emptyDraft()); setMsg(""); setErrMsg(""); }}
            className="flex items-center gap-2 px-3 py-1.5 text-xs text-black bg-white border border-white hover:bg-(--bg-elevated) transition-colors cursor-pointer"
          >
            <Plus className="h-3.5 w-3.5" /> 新建模型
          </button>
        </div>
      </div>

      {error && <div className="text-xs text-red-400 border border-red-400/40 p-3 mb-4">{error}</div>}
      {(msg || errMsg) && (
        <div className={`text-xs p-3 mb-4 border ${errMsg ? "text-red-400 border-red-400/40" : "text-white border-white/40"}`}>
          {errMsg || msg}
        </div>
      )}

      {/* 编辑表单 */}
      {draft && (
        <div className="border border-white/40 p-4 mb-6 space-y-3">
          <div className="text-[10px] font-bold uppercase tracking-widest text-white">
            {draft.id == null ? "新建模型档案" : `编辑 #${draft.id}`}
          </div>
          <div className="grid grid-cols-2 gap-3">
            <label className="block">
              <span className="text-[10px] uppercase tracking-widest text-(--text-muted)">名称（唯一，如 Qwen3.8）</span>
              <input className={inputCls} value={draft.name} onChange={(e) => setDraft({ ...draft, name: e.target.value })} />
            </label>
            <label className="block">
              <span className="text-[10px] uppercase tracking-widest text-(--text-muted)">Model（上游模型标识）</span>
              <input className={inputCls} value={draft.model} onChange={(e) => setDraft({ ...draft, model: e.target.value })} />
            </label>
            <label className="block">
              <span className="text-[10px] uppercase tracking-widest text-(--text-muted)">Provider（openai = OpenAI 兼容）</span>
              <input className={inputCls} value={draft.provider} onChange={(e) => setDraft({ ...draft, provider: e.target.value })} />
            </label>
            <label className="block">
              <span className="text-[10px] uppercase tracking-widest text-(--text-muted)">Base URL（OpenAI 兼容端点）</span>
              <input className={inputCls} value={draft.base_url} onChange={(e) => setDraft({ ...draft, base_url: e.target.value })} placeholder="http://host:port/v1" />
            </label>
            <label className="block">
              <span className="text-[10px] uppercase tracking-widest text-(--text-muted)">API Key{draft.id != null ? "（留空 = 保留原 key）" : ""}</span>
              <input className={inputCls} type="password" value={draft.api_key} onChange={(e) => setDraft({ ...draft, api_key: e.target.value })} />
            </label>
            <label className="block">
              <span className="text-[10px] uppercase tracking-widest text-(--text-muted)">Embedding Model（core 向量检索用，可空）</span>
              <input className={inputCls} value={draft.embedding_model} onChange={(e) => setDraft({ ...draft, embedding_model: e.target.value })} />
            </label>
            <label className="block">
              <span className="text-[10px] uppercase tracking-widest text-(--text-muted)">上下文长度（tokens，空 = 默认 262144）</span>
              <input className={inputCls} type="number" min={0} value={draft.context_length} onChange={(e) => setDraft({ ...draft, context_length: e.target.value })} placeholder="如 262144" />
            </label>
            <label className="block">
              <span className="text-[10px] uppercase tracking-widest text-(--text-muted)">回复长度（最大输出 tokens，空 = 默认 32000）</span>
              <input className={inputCls} type="number" min={0} value={draft.max_output_tokens} onChange={(e) => setDraft({ ...draft, max_output_tokens: e.target.value })} placeholder="如 32000" />
            </label>
          </div>
          <label className="block">
            <span className="text-[10px] uppercase tracking-widest text-(--text-muted)">支持的思考强度（逗号分隔；可点选下方推荐档位）</span>
            <input className={inputCls} value={draft.thinking_levels} onChange={(e) => setDraft({ ...draft, thinking_levels: e.target.value })} placeholder="如 low,medium,high" />
          </label>
          {(() => {
            const preset = matchThinkingPreset(draft.provider, draft.model);
            const cur = draft.thinking_levels.split(",").map((s) => s.trim()).filter(Boolean);
            return (
              <div className="border border-(--border-default) p-2">
                <div className="flex items-center gap-2 flex-wrap">
                  <span className="text-[10px] font-bold uppercase tracking-widest text-white">推荐 · {preset.label}</span>
                  <button
                    type="button"
                    onClick={() => setDraft({ ...draft, thinking_levels: preset.levels.join(",") })}
                    className="px-1.5 py-0.5 text-[10px] border border-(--border-default) text-(--text-muted) hover:text-white hover:border-white transition-colors cursor-pointer"
                  >
                    整组填入
                  </button>
                  {preset.note && <span className="text-[10px] text-(--text-muted)">{preset.note}</span>}
                </div>
                <div className="flex gap-1.5 mt-1.5 flex-wrap">
                  {preset.levels.map((lv) => (
                    <button
                      key={lv}
                      type="button"
                      onClick={() => setDraft({ ...draft, thinking_levels: toggleLevelIn(preset.levels, cur, lv) })}
                      className={`px-2 py-1 text-[10px] font-bold uppercase tracking-widest border transition-colors cursor-pointer ${
                        cur.includes(lv)
                          ? "text-black bg-white border-white"
                          : "text-(--text-muted) border-(--border-default) hover:text-white"
                      }`}
                    >
                      {lv}
                    </button>
                  ))}
                </div>
              </div>
            );
          })()}
          <label className="flex items-center gap-2 text-xs text-(--text-secondary) cursor-pointer select-none">
            <input
              type="checkbox"
              checked={draft.sync_agents}
              onChange={(e) => setDraft({ ...draft, sync_agents: e.target.checked })}
              className="accent-white"
            />
            纳入 agent 模型目录（同步到 ai-flow / pi-web / ocr 的可选模型列表）
          </label>
          <label className="block">
            <span className="text-[10px] uppercase tracking-widest text-(--text-muted)">备注</span>
            <input className={inputCls} value={draft.note} onChange={(e) => setDraft({ ...draft, note: e.target.value })} />
          </label>
          <div className="flex gap-2 pt-1">
            <button
              type="button"
              onClick={() => void onSave()}
              disabled={saving}
              className="flex items-center gap-2 px-3 py-1.5 text-xs text-black bg-white border border-white cursor-pointer disabled:opacity-50"
            >
              {saving ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <Check className="h-3.5 w-3.5" />} 保存
            </button>
            <button
              type="button"
              onClick={() => setDraft(null)}
              className="px-3 py-1.5 text-xs text-(--text-secondary) border border-(--border-default) hover:text-white cursor-pointer"
            >
              取消
            </button>
          </div>
        </div>
      )}

      {/* 档案列表 */}
      {loading ? (
        <div className="flex items-center gap-2 text-xs text-(--text-muted) p-6">
          <Loader2 className="h-4 w-4 animate-spin" /> 加载中…
        </div>
      ) : (
        <table className="w-full text-xs">
          <thead>
            <tr className="text-[10px] uppercase tracking-widest text-(--text-muted) border-b border-(--border-default)">
              <th className="text-left py-2 pr-3">name</th>
              <th className="text-left py-2 pr-3">model</th>
              <th className="text-left py-2 pr-3">base_url</th>
              <th className="text-left py-2 pr-3">embedding</th>
              <th className="text-left py-2 pr-3" title="上下文长度 / 回复长度 / 支持的思考强度">能力</th>
              <th className="text-left py-2 pr-3">agent 目录</th>
              <th className="text-left py-2 pr-3">key</th>
              <th className="text-left py-2 pr-3">更新</th>
              <th className="text-right py-2">操作</th>
            </tr>
          </thead>
          <tbody>
            {list.map((p) => (
              <tr key={p.id} className={`border-b border-(--border-divider) ${p.active ? "text-white" : "text-(--text-secondary)"}`}>
                <td className="py-2 pr-3 font-mono">
                  <div className="flex items-center justify-between gap-2">
                    <span>{p.name}</span>
                    {p.active === 1 && (
                      <span className="shrink-0 border border-white px-1.5 py-0.5 text-[10px] font-bold uppercase tracking-widest">默认</span>
                    )}
                  </div>
                </td>
                <td className="py-2 pr-3 font-mono">{p.model}</td>
                <td className="py-2 pr-3 font-mono text-(--text-muted)">{p.base_url || "—"}</td>
                <td className="py-2 pr-3 font-mono text-(--text-muted)">{p.embedding_model || "—"}</td>
                <td
                  className="py-2 pr-3 font-mono text-(--text-muted) whitespace-nowrap"
                  title={`上下文 ${p.context_length || "默认"} · 回复 ${p.max_output_tokens || "默认"} · 思考 ${p.thinking_levels || "未设置"}`}
                >
                  {p.context_length || "—"} / {p.max_output_tokens || "—"}
                  {p.thinking_levels ? ` · ${p.thinking_levels}` : ""}
                </td>
                <td className="py-2 pr-3">{p.sync_agents === 0 ? "—" : "✓"}</td>
                <td className="py-2 pr-3">{p.has_api_key ? "✓" : "—"}</td>
                <td className="py-2 pr-3 text-(--text-muted)">{fmtTime(p.updated_at)}</td>
                <td className="py-2 text-right whitespace-nowrap">
                  {p.active !== 1 && (
                    <button
                      type="button"
                      onClick={() => void onApply(p)}
                      disabled={applyingId === p.id}
                      title="设为系统默认模型（推送 ai-flow + 同步 agent 目录；各 agent 可在「Agent 管理」页单独覆盖）"
                      className="mr-2 px-2 py-1 text-[10px] uppercase tracking-widest border border-white text-white hover:bg-white hover:text-black transition-colors cursor-pointer disabled:opacity-50"
                    >
                      {applyingId === p.id ? "设置中…" : "设为默认"}
                    </button>
                  )}
                  <button
                    type="button"
                    onClick={() => { setDraft(draftFromProfile(p)); setMsg(""); setErrMsg(""); }}
                    title="编辑"
                    className="mr-2 p-1 text-(--text-muted) hover:text-white cursor-pointer"
                  >
                    <Pencil className="h-3.5 w-3.5" />
                  </button>
                  <button
                    type="button"
                    onClick={() => void onDelete(p)}
                    title="删除"
                    className="p-1 text-(--text-muted) hover:text-red-400 cursor-pointer"
                  >
                    <Trash2 className="h-3.5 w-3.5" />
                  </button>
                </td>
              </tr>
            ))}
            {list.length === 0 && (
              <tr>
                <td colSpan={9} className="py-6 text-center text-xs text-(--text-muted)">
                  暂无模型档案。点击「新建模型」添加，保存后「设为默认」即可全局生效。
                </td>
              </tr>
            )}
          </tbody>
        </table>
      )}
    </div>
  );
}
