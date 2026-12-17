import { useEffect, useState } from "react";
import { Loader2, Pencil, Plus, RefreshCw, Trash2 } from "lucide-react";
import {
  createAIBot,
  deleteAIBot,
  listAIBots,
  listNotifySubscriptions,
  setNotifySubscriptions,
  updateAIBot,
  NOTIFY_CATEGORIES,
  type AIBotAccount,
  type AIBotInput,
} from "../api";
import { useAsync, useAuth } from "../hooks";

const CHANNELS = ["telegram", "discord", "feishu", "slack", "wecom", "matrix", "line", "onebot"];
const CUSTOM_CHANNEL = "__custom__";
const ROLE_OPTIONS = ["user", "board_approver", "admin"];
const NOTIFY_ALL_KEYS = NOTIFY_CATEGORIES.map((c) => c.key) as string[];

function fmtTime(iso: string): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return d.toLocaleString("zh-CN", { hour12: false });
}

function BoolCell({ value }: { value: boolean }) {
  return (
    <span className={value ? "text-green-400" : "text-(--text-muted)"}>
      {value ? "是" : "否"}
    </span>
  );
}

// AI Bot 账户：渠道原生账号（telegram / discord …），不是 auth_users（无钱包/邮箱）。
// 仅 admin 角色可见可用（Sidebar 门控 + 本页双重校验）。
export function AIBots() {
  const { isConnected, user } = useAuth();
  const [channelFilter, setChannelFilter] = useState("");
  const [q, setQ] = useState("");

  // 新增 / 编辑表单（editingId 为空表示新增）
  const [showForm, setShowForm] = useState(false);
  const [editingId, setEditingId] = useState<string | null>(null);
  const [formChannel, setFormChannel] = useState("telegram");
  const [customChannel, setCustomChannel] = useState("");
  const [formPlatformUserID, setFormPlatformUserID] = useState("");
  const [formDisplayName, setFormDisplayName] = useState("");
  const [formRoles, setFormRoles] = useState<string[]>(["user"]);
  const [formCanView, setFormCanView] = useState(true);
  const [formCanWrite, setFormCanWrite] = useState(false);
  const [formEnabled, setFormEnabled] = useState(true);
  const [submitting, setSubmitting] = useState(false);

  const isAdmin = !!isConnected && user?.roles.includes("admin");

  // 消息订阅（仅 telegram 账号）：key = 去 "telegram:" 前缀的 platform_user_id，
  // value = 勾选类别；无记录 = 收全部（展示为全勾）。改动 ≤60s 生效（通知器缓存）。
  const [subs, setSubs] = useState<Record<string, string[]>>({});
  const [subSaving, setSubSaving] = useState<string | null>(null);

  useEffect(() => {
    if (!isAdmin) return;
    listNotifySubscriptions()
      .then((list) => {
        const m: Record<string, string[]> = {};
        for (const s of list) {
          if (s.channel !== "telegram") continue;
          m[s.platform_user_id.replace(/^telegram:/, "")] = s.categories
            ? s.categories.split(",").filter(Boolean)
            : [];
        }
        setSubs(m);
      })
      .catch(() => {
        /* 订阅读取失败不阻断账号列表（默认展示全勾 = 收全部） */
      });
  }, [isAdmin]);

  const { data, loading, error, reload: load, setError } = useAsync<{ items: AIBotAccount[] }>(
    async () => {
      const res = await listAIBots({
        channel: channelFilter || undefined,
        q: q.trim() || undefined,
      });
      return { items: res.items ?? [] };
    },
    [channelFilter, q],
    { immediate: false },
  );
  const bots = data?.items ?? [];

  useEffect(() => {
    if (isAdmin) void load();
  }, [isAdmin, load]);

  if (!isConnected) {
    return (
      <div className="flex-1 p-4 overflow-y-auto">
        <div className="border border-(--border-subtle) p-8 text-center text-(--text-muted) font-mono text-sm">
          请先登录（需管理员权限）
        </div>
      </div>
    );
  }
  if (!isAdmin) {
    return (
      <div className="flex-1 p-4 overflow-y-auto">
        <div className="border border-(--border-subtle) p-8 text-center text-(--text-muted) font-mono text-sm">
          需要管理员（admin）权限
        </div>
      </div>
    );
  }

  const resetForm = () => {
    setFormChannel("telegram");
    setCustomChannel("");
    setFormPlatformUserID("");
    setFormDisplayName("");
    setFormRoles(["user"]);
    setFormCanView(true);
    setFormCanWrite(false);
    setFormEnabled(true);
  };

  const openCreate = () => {
    setEditingId(null);
    resetForm();
    setError(null);
    setShowForm(true);
  };

  const openEdit = (bot: AIBotAccount) => {
    setEditingId(bot.id);
    if (CHANNELS.includes(bot.channel)) {
      setFormChannel(bot.channel);
      setCustomChannel("");
    } else {
      setFormChannel(CUSTOM_CHANNEL);
      setCustomChannel(bot.channel);
    }
    setFormPlatformUserID(bot.platform_user_id);
    setFormDisplayName(bot.display_name);
    setFormRoles(bot.roles ?? []);
    setFormCanView(bot.can_view);
    setFormCanWrite(bot.can_write);
    setFormEnabled(bot.enabled);
    setError(null);
    setShowForm(true);
  };

  const closeForm = () => {
    setShowForm(false);
    setEditingId(null);
  };

  const toggleRole = (role: string) => {
    setFormRoles((prev) => (prev.includes(role) ? prev.filter((r) => r !== role) : [...prev, role]));
  };

  const handleSubmit = async () => {
    const channel = formChannel === CUSTOM_CHANNEL ? customChannel.trim() : formChannel;
    if (!channel) {
      setError("请填写渠道");
      return;
    }
    const platformUserID = formPlatformUserID.trim();
    if (!platformUserID) {
      setError("请填写平台用户 ID");
      return;
    }
    const input: AIBotInput = {
      channel,
      platform_user_id: platformUserID,
      display_name: formDisplayName.trim(),
      roles: formRoles,
      can_view: formCanView,
      can_write: formCanWrite,
      enabled: formEnabled,
    };
    setSubmitting(true);
    setError(null);
    try {
      if (editingId) {
        await updateAIBot(editingId, input);
      } else {
        await createAIBot(input);
      }
      closeForm();
      await load();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setSubmitting(false);
    }
  };

  const handleDelete = async (bot: AIBotAccount) => {
    const label = `${bot.channel}:${bot.platform_user_id}`;
    if (!window.confirm(`删除 Bot 账户 ${label}？删除后该渠道账号将无法访问看板，不可恢复。`)) return;
    try {
      await deleteAIBot(bot.id);
      await load();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    }
  };

  // 订阅切换：无记录/全勾 = 收全部；全勾时保存发空数组（后端删记录恢复默认）。
  // 至少保留一类：后端无法表达「一类不收」（空 = 全部），全不勾会回到全收，故拦截。
  const subsFor = (bot: AIBotAccount): string[] =>
    subs[bot.platform_user_id.replace(/^telegram:/, "")] ?? NOTIFY_ALL_KEYS;

  const toggleSub = async (bot: AIBotAccount, key: string) => {
    const chat = bot.platform_user_id.replace(/^telegram:/, "");
    const cur = subsFor(bot);
    const next = cur.includes(key) ? cur.filter((k) => k !== key) : [...cur, key];
    if (next.length === 0) {
      setError("至少保留一类消息（不订阅 = 收全部；如需静默请停用该账号）");
      return;
    }
    setSubSaving(chat);
    setError(null);
    try {
      await setNotifySubscriptions(chat, next.length === NOTIFY_ALL_KEYS.length ? [] : next);
      setSubs((prev) => {
        const m = { ...prev };
        if (next.length === NOTIFY_ALL_KEYS.length) delete m[chat];
        else m[chat] = next;
        return m;
      });
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setSubSaving(null);
    }
  };

  return (
    <div className="flex-1 p-4 overflow-y-auto">
      <header className="mb-8 flex items-center justify-between">
        <div>
          <h1 className="text-2xl font-bold tracking-tighter uppercase">AI Bot 账户</h1>
          <p className="mt-1 text-sm text-(--text-muted)">
            渠道原生账号（不绑定 auth 用户）：控制哪些渠道用户可查看看板 / 修改卡片；
            Telegram 账号可勾选订阅的消息类别（执行错误 / 需要审批 / 审批决策 / 卡片完成），不订阅 = 收全部，改动 ≤60s 生效
          </p>
        </div>
        <button
          onClick={() => void load()}
          disabled={loading}
          className="border border-(--border-subtle) px-4 py-2 text-sm font-bold hover:bg-(--bg-elevated) transition disabled:opacity-50 flex items-center gap-2"
        >
          {loading ? (
            <Loader2 className="h-4 w-4 animate-spin" />
          ) : (
            <RefreshCw className="h-4 w-4" />
          )}{" "}
          REFRESH
        </button>
      </header>

      {error && (
        <div className="mb-4 border border-(--border-subtle) p-3 text-sm font-bold bg-(--bg-elevated) text-red-500">
          {error}
        </div>
      )}

      <div className="border border-(--border-subtle)">
        <div className="p-4 border-b border-(--border-subtle) flex items-center justify-between">
          <h2 className="text-xs font-bold uppercase tracking-widest text-(--text-muted)">
            Bot 账户列表（{bots.length}）
          </h2>
          <div className="flex items-center gap-2">
            <select
              value={channelFilter}
              onChange={(e) => setChannelFilter(e.target.value)}
              className="bg-(--bg-elevated) border border-(--border-subtle) px-2 py-1 text-xs focus:outline-none focus:border-white"
            >
              <option value="">全部</option>
              {CHANNELS.map((c) => (
                <option key={c} value={c}>
                  {c}
                </option>
              ))}
            </select>
            <input
              value={q}
              onChange={(e) => setQ(e.target.value)}
              placeholder="搜索平台用户 ID / 显示名"
              className="w-52 bg-(--bg-elevated) border border-(--border-subtle) px-2 py-1 text-xs focus:outline-none focus:border-white"
            />
            <button
              onClick={openCreate}
              className="flex items-center gap-1 border border-(--border-subtle) px-3 py-1 text-xs font-bold text-(--text-secondary) hover:bg-(--bg-elevated) transition"
            >
              <Plus className="h-3 w-3" />
              新增 Bot 账户
            </button>
          </div>
        </div>

        {showForm && (
          <form
            onSubmit={(e) => {
              e.preventDefault();
              void handleSubmit();
            }}
            className="p-4 border-b border-(--border-subtle) bg-(--bg-surface) space-y-3"
          >
            <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
              <div>
                <label className="block text-[10px] uppercase text-(--text-muted) mb-1">渠道（必填）</label>
                <div className="flex items-center gap-2">
                  <select
                    value={formChannel}
                    onChange={(e) => setFormChannel(e.target.value)}
                    className="w-40 bg-(--bg-elevated) border border-(--border-subtle) px-2 py-1.5 text-sm focus:outline-none focus:border-white"
                  >
                    {CHANNELS.map((c) => (
                      <option key={c} value={c}>
                        {c}
                      </option>
                    ))}
                    <option value={CUSTOM_CHANNEL}>其他</option>
                  </select>
                  {formChannel === CUSTOM_CHANNEL && (
                    <input
                      value={customChannel}
                      onChange={(e) => setCustomChannel(e.target.value)}
                      placeholder="自定义渠道名"
                      className="w-40 bg-(--bg-elevated) border border-(--border-subtle) px-2 py-1.5 text-sm focus:outline-none focus:border-white"
                    />
                  )}
                </div>
              </div>
              <div>
                <label className="block text-[10px] uppercase text-(--text-muted) mb-1">
                  平台用户 ID（必填）
                </label>
                <input
                  value={formPlatformUserID}
                  onChange={(e) => setFormPlatformUserID(e.target.value)}
                  placeholder="如 6089322981 或 telegram:6089322981"
                  className="w-full bg-(--bg-elevated) border border-(--border-subtle) px-3 py-1.5 text-sm font-mono focus:outline-none focus:border-white"
                />
              </div>
              <div>
                <label className="block text-[10px] uppercase text-(--text-muted) mb-1">显示名</label>
                <input
                  value={formDisplayName}
                  onChange={(e) => setFormDisplayName(e.target.value)}
                  placeholder="可选，便于识别"
                  className="w-full bg-(--bg-elevated) border border-(--border-subtle) px-3 py-1.5 text-sm focus:outline-none focus:border-white"
                />
              </div>
              <div>
                <label className="block text-[10px] uppercase text-(--text-muted) mb-1">角色</label>
                <div className="flex flex-wrap gap-2">
                  {ROLE_OPTIONS.map((role) => (
                    <button
                      key={role}
                      type="button"
                      onClick={() => toggleRole(role)}
                      className={`border px-3 py-1 text-xs font-bold transition ${
                        formRoles.includes(role)
                          ? "border-white bg-(--accent) text-(--accent-foreground)"
                          : "border-(--border-subtle) text-(--text-secondary) hover:bg-(--bg-elevated)"
                      }`}
                    >
                      {role}
                    </button>
                  ))}
                </div>
              </div>
            </div>

            <div className="flex flex-wrap items-center gap-4">
              <label className="flex items-center gap-2 text-xs text-(--text-secondary) cursor-pointer">
                <input
                  type="checkbox"
                  checked={formCanView}
                  onChange={(e) => setFormCanView(e.target.checked)}
                />
                查看看板
              </label>
              <label className="flex items-center gap-2 text-xs text-(--text-secondary) cursor-pointer">
                <input
                  type="checkbox"
                  checked={formCanWrite}
                  onChange={(e) => setFormCanWrite(e.target.checked)}
                />
                修改卡片
              </label>
              <label className="flex items-center gap-2 text-xs text-(--text-secondary) cursor-pointer">
                <input
                  type="checkbox"
                  checked={formEnabled}
                  onChange={(e) => setFormEnabled(e.target.checked)}
                />
                启用
              </label>
            </div>

            <p className="text-[10px] text-(--text-muted)">
              Telegram 的 platform_user_id 就是 sender_id（给 bot 发消息后可在 ai-flow
              运行日志看到，形如 6089322981；也兼容 telegram:6089322981）。未登记的渠道账号访问看板会被拒绝。
            </p>

            <div className="flex items-center gap-2">
              <button
                type="submit"
                disabled={submitting}
                className="flex items-center gap-1 border border-white bg-(--accent) px-4 py-1.5 text-xs font-bold text-(--accent-foreground) hover:opacity-90 transition disabled:opacity-50"
              >
                {submitting ? <Loader2 className="h-3 w-3 animate-spin" /> : <Plus className="h-3 w-3" />}
                {editingId ? "保存修改" : "确认添加"}
              </button>
              <button
                type="button"
                onClick={closeForm}
                className="border border-(--border-subtle) px-4 py-1.5 text-xs font-bold text-(--text-secondary) hover:bg-(--bg-elevated) transition"
              >
                取消
              </button>
            </div>
          </form>
        )}

        {bots.length === 0 && !loading ? (
          <div className="px-4 py-8 text-center text-(--text-muted) font-mono text-xs">
            暂无 Bot 账户
          </div>
        ) : (
          <table className="w-full text-sm">
            <thead>
              <tr className="border-b border-(--border-subtle) text-[10px] uppercase text-(--text-muted)">
                <th className="px-4 py-2 text-left">渠道</th>
                <th className="px-4 py-2 text-left">平台用户 ID</th>
                <th className="px-4 py-2 text-left">显示名</th>
                <th className="px-4 py-2 text-left">角色</th>
                <th className="px-4 py-2 text-left">查看</th>
                <th className="px-4 py-2 text-left">修改</th>
                <th className="px-4 py-2 text-left">消息订阅</th>
                <th className="px-4 py-2 text-left">状态</th>
                <th className="px-4 py-2 text-left">更新时间</th>
                <th className="px-4 py-2 text-right">操作</th>
              </tr>
            </thead>
            <tbody>
              {bots.map((bot) => (
                <tr key={bot.id} className="border-b border-(--border-divider) hover:bg-(--bg-elevated)">
                  <td className="px-4 py-2 text-xs text-(--text-primary)">{bot.channel}</td>
                  <td className="px-4 py-2 font-mono text-xs text-(--text-primary)">{bot.platform_user_id}</td>
                  <td className="px-4 py-2 text-xs text-(--text-secondary)">{bot.display_name || "-"}</td>
                  <td className="px-4 py-2">
                    <div className="flex flex-wrap gap-1">
                      {(bot.roles ?? []).map((r) => (
                        <span
                          key={r}
                          className={`px-2 py-0.5 text-[10px] font-bold uppercase border ${
                            r === "admin"
                              ? "border-white bg-(--accent) text-(--accent-foreground)"
                              : "border-(--border-subtle) text-(--text-secondary)"
                          }`}
                        >
                          {r}
                        </span>
                      ))}
                    </div>
                  </td>
                  <td className="px-4 py-2 text-xs">
                    <BoolCell value={bot.can_view} />
                  </td>
                  <td className="px-4 py-2 text-xs">
                    <BoolCell value={bot.can_write} />
                  </td>
                  <td className="px-4 py-2">
                    {bot.channel === "telegram" ? (
                      <div className="flex flex-wrap gap-1">
                        {NOTIFY_CATEGORIES.map((c) => {
                          const on = subsFor(bot).includes(c.key);
                          return (
                            <button
                              key={c.key}
                              type="button"
                              disabled={subSaving === bot.platform_user_id.replace(/^telegram:/, "")}
                              onClick={() => void toggleSub(bot, c.key)}
                              title={on ? `点击退订「${c.label}」` : `点击订阅「${c.label}」`}
                              className={`px-2 py-0.5 text-[10px] font-bold border transition disabled:opacity-50 ${
                                on
                                  ? "border-white bg-(--accent) text-(--accent-foreground)"
                                  : "border-(--border-subtle) text-(--text-muted) hover:bg-(--bg-elevated)"
                              }`}
                            >
                              {c.label}
                            </button>
                          );
                        })}
                      </div>
                    ) : (
                      <span className="text-[10px] text-(--text-muted)" title="消息订阅目前仅支持 Telegram 账号">
                        仅 Telegram
                      </span>
                    )}
                  </td>
                  <td className="px-4 py-2 text-xs">
                    <span className={bot.enabled ? "text-green-400" : "text-red-400"}>
                      {bot.enabled ? "启用" : "停用"}
                    </span>
                  </td>
                  <td className="px-4 py-2 font-mono text-[10px] text-(--text-muted)">{fmtTime(bot.updated_at)}</td>
                  <td className="px-4 py-2 text-right">
                    <div className="flex items-center justify-end gap-3">
                      <button
                        onClick={() => openEdit(bot)}
                        title="编辑"
                        className="text-(--text-muted) hover:text-white transition cursor-pointer"
                      >
                        <Pencil className="h-4 w-4" />
                      </button>
                      <button
                        onClick={() => void handleDelete(bot)}
                        title="删除"
                        className="text-(--text-muted) hover:text-red-400 transition cursor-pointer"
                      >
                        <Trash2 className="h-4 w-4" />
                      </button>
                    </div>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </div>
    </div>
  );
}
