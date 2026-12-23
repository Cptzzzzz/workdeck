import { Select } from "../../components/select";
import { useEffect, useState, useSyncExternalStore } from "react";
import {
  LogOut,
  Plus,
  Search,
  Server,
  Settings2,
  TerminalSquare,
  UserRound,
} from "lucide-react";
import type { ComputeNode, TerminalRecord } from "../../types";
import { codexStatus, isCodexTask } from "../../codex-status";
import { FeishuSettings } from "./feishu-settings";
import { HardwareDetails } from "./hardware-details";
import { api } from "../../services/api";
import { SSHClients } from "./ssh-clients";
import {
  DEFAULT_FONT_SIZE,
  MAX_FONT_SIZE,
  MIN_FONT_SIZE,
} from "../../terminal-preferences";
import {
  readRoutePreference,
  saveRoutePreference,
  subscribeRoutePreference,
} from "../../transport-preferences";

export function SessionsPanel({
  nodes,
  terminals,
  active,
  onOpen,
  onCreate,
  onCreateCodex,
  onRename,
  onTerminate,
}: {
  nodes: ComputeNode[];
  terminals: TerminalRecord[];
  active: string | null;
  onOpen: (id: string) => void;
  onCreate: () => void;
  onCreateCodex: () => void;
  onRename: (terminal: TerminalRecord) => void;
  onTerminate: (terminal: TerminalRecord) => void;
}) {
  const [query, setQuery] = useState("");
  const shown = terminals.filter(
    (t) =>
      t.state !== "closed" &&
      `${t.name} ${t.cwd} ${nodes.find((n) => n.id === t.node_id)?.name || ""}`
        .toLowerCase()
        .includes(query.toLowerCase()),
  );
  return (
    <div className="management-panel management-panel-sessions">
      <header className="management-heading">
        <span className="management-heading-icon">
          <TerminalSquare size={20} />
        </span>
        <div>
          <h2>会话管理</h2>
          <p>选择会话继续工作。</p>
        </div>
        <span className="management-count">{shown.length} 个会话</span>
      </header>
      <div className="management-toolbar">
        <label className="management-search">
          <Search size={16} />
          <input
            aria-label="搜索会话"
            placeholder="搜索会话、节点或目录"
            value={query}
            onChange={(e) => setQuery(e.target.value)}
          />
        </label>

        <div className="management-toolbar-actions">
          <button className="secondary" onClick={onCreate}>
            <Plus size={15} />
            新建终端
          </button>
          <button className="primary" onClick={onCreateCodex}>
            <Plus size={15} />
            新建 Codex
          </button>
        </div>
      </div>
      <div className="management-list">
        {shown.map((t) => {
          const node = nodes.find((n) => n.id === t.node_id);
          const state =
            t.desired_state === "closed" && t.state !== "closed"
              ? "等待终止"
              : t.state === "closed"
                ? "已终止"
                : !node?.online
                  ? "节点离线"
                  : (
                      {
                        running: "运行中",
                        creating: "创建中",
                        exited: "已退出",
                        lost: "会话丢失",
                        error: "启动失败",
                      } as Record<string, string>
                    )[t.state] || t.state;
          const codexSignal =
            isCodexTask(t) && state === "运行中" ? codexStatus(t, node) : null;
          const codexExecution =
            isCodexTask(t) && state === "运行中"
              ? (codexSignal?.text ?? "等待 Codex 状态")
              : null;
          const stateTone = codexExecution
            ? (codexSignal?.kind ?? "unknown")
            : state === "运行中"
              ? "online"
              : state === "节点离线"
                ? "offline"
                : "";
          const canOpen =
            !!node?.online &&
            ["running", "exited", "creating"].includes(t.state) &&
            t.desired_state !== "closed";
          const fileOnly =
            t.desired_state === "closed" ||
            ["closed", "lost", "error"].includes(t.state);
          const canBrowse =
            fileOnly &&
            !!node?.online &&
            !!node.capabilities?.includes("workspace-control-v1") &&
            !!node.capabilities?.includes("workspace-files-v1");
          return (
            <div className="management-item" key={t.id}>
              <div className="management-item-text">
                <b className="management-item-title">
                  {t.name}
                  {active === t.id ? " · 当前" : ""}
                </b>
                <div className="management-item-meta">
                  <span
                    className={`management-badge ${stateTone ? `is-${stateTone}` : ""}`}
                  >
                    {codexExecution || state}
                  </span>
                  {codexExecution && <span>终端运行中</span>}
                  <span>{isCodexTask(t) ? "Codex 任务" : "普通终端"}</span>
                  {t.codex_account && <span>{t.codex_account}</span>}
                  <span>{node?.name || "未知节点"}</span>
                </div>
                <small className="session-directory" title={t.cwd}>
                  {t.cwd}
                </small>
              </div>
              <div className="management-item-actions">
                <button
                  className="management-action-open"
                  disabled={fileOnly ? !canBrowse : !canOpen}
                  title={
                    fileOnly && !canBrowse
                      ? "节点离线或尚未支持文件工作区"
                      : undefined
                  }
                  onClick={() => onOpen(t.id)}
                >
                  {fileOnly ? "查看文件" : "打开"}
                </button>
                <button
                  className="management-action-secondary"
                  onClick={() => onRename(t)}
                >
                  重命名
                </button>
                {t.desired_state !== "closed" && t.state !== "closed" && (
                  <button
                    className="management-action-danger"
                    onClick={() => onTerminate(t)}
                  >
                    终止
                  </button>
                )}
              </div>
            </div>
          );
        })}
        {!shown.length && (
          <p className="management-empty">没有符合条件的会话。</p>
        )}
      </div>
    </div>
  );
}

export function CodexUpdateButton({ node }: { node: ComputeNode }) {
  const [updating, setUpdating] = useState(false);
  const [message, setMessage] = useState("");
  const [status, setStatus] = useState<{
    installed: boolean;
    version?: string;
  } | null>(null);
  const [checking, setChecking] = useState(false);
  const [checkError, setCheckError] = useState("");
  const [refresh, setRefresh] = useState(0);
  const supported = !!node.capabilities?.includes("codex-cli-status-v1");
  useEffect(() => {
    setStatus(null);
    setCheckError("");
    if (!node.online || !supported) {
      setChecking(false);
      return;
    }
    const controller = new AbortController();
    setChecking(true);
    api<{ installed: boolean; version?: string }>(
      `/nodes/${node.id}/codex-cli`,
      { signal: controller.signal },
    )
      .then(setStatus)
      .catch((error) => {
        if (!controller.signal.aborted) setCheckError((error as Error).message);
      })
      .finally(() => {
        if (!controller.signal.aborted) setChecking(false);
      });
    return () => controller.abort();
  }, [node.id, node.online, supported, refresh]);
  async function updateCodex() {
    setUpdating(true);
    setMessage("");
    try {
      const result = await api<{ version: string }>(
        `/nodes/${node.id}/codex-cli`,
        {
          method: "POST",
          body: "{}",
          signal: AbortSignal.timeout(245000),
        },
      );
      setMessage(`Codex ${result.version} 已安装`);
      setRefresh((value) => value + 1);
    } catch (error) {
      setMessage((error as Error).message);
    } finally {
      setUpdating(false);
    }
  }
  return (
    <div className="codex-cli-control">
      <span className="codex-cli-status" role="status">
        {!node.online
          ? "Codex 状态：节点离线"
          : !supported
            ? node.capabilities?.includes("codex-accounts-v1")
              ? "已检测到 Codex · 更新 Agent 可查看版本"
              : "Codex 状态未知 · 请更新 Agent"
            : checking
              ? "正在检查 Codex…"
              : checkError
                ? `检查失败：${checkError}`
                : status?.installed
                  ? `已安装 Codex ${status.version || "（版本未知）"}`
                  : status
                    ? "未安装 Codex"
                    : "Codex 状态未知"}
      </span>
      <button
        className="management-action-secondary"
        disabled={
          !node.online ||
          !node.capabilities?.includes("codex-cli-install-v1") ||
          updating
        }
        title={
          node.capabilities?.includes("codex-cli-install-v1")
            ? "从 npm 镜像安装或更新 Codex"
            : "请先更新节点 Agent"
        }
        onClick={() => void updateCodex()}
      >
        {updating
          ? "安装中…"
          : status
            ? status.installed
              ? "更新 Codex"
              : "安装 Codex"
            : "安装或更新 Codex"}
      </button>
      {checkError && node.online && (
        <button
          className="management-action-secondary"
          onClick={() => setRefresh((value) => value + 1)}
        >
          重新检查
        </button>
      )}
      {message && <span role="status">{message}</span>}
    </div>
  );
}

export function NodesPanel({
  nodes,
  terminals,
  onJoin,
  onProxy,
  onRename,
  onRevoke,
}: {
  nodes: ComputeNode[];
  terminals: TerminalRecord[];
  onJoin: () => void;
  onProxy: (node: ComputeNode) => void;
  onRename: (node: ComputeNode) => void;
  onRevoke: (node: ComputeNode) => void;
}) {
  return (
    <div className="management-panel management-panel-nodes">
      <header className="management-heading">
        <span className="management-heading-icon">
          <Server size={20} />
        </span>
        <div>
          <h2>节点管理</h2>
          <p>查看计算节点的连接状态、运行账户和硬件信息。</p>
        </div>
        <span className="management-count">
          {nodes.filter((n) => n.online).length} / {nodes.length} 台在线
        </span>
      </header>
      <div className="management-toolbar">
        <span className="management-toolbar-caption">
          {nodes.length ? "管理接入节点及其运行环境" : "还没有接入计算节点"}
        </span>
        <button className="primary" onClick={onJoin}>
          <Plus size={15} />
          接入节点
        </button>
      </div>
      <div className="management-list">
        {nodes.map((n) => (
          <div className="management-item node-management-item" key={n.id}>
            <div className="node-management-heading">
              <div className="node-management-mark">
                <Server size={18} />
              </div>
              <div className="node-management-title">
                <b>{n.name}</b>
                <div className="management-item-meta">
                  <span
                    className={`management-badge ${n.online ? "is-online" : "is-offline"}`}
                  >
                    {n.online ? "在线" : "离线"}
                  </span>
                  <span>{n.platform || "等待首次连接"}</span>
                  {n.run_user && <span>运行用户：{n.run_user}</span>}
                </div>
              </div>
              <span className="node-session-count">
                {
                  terminals.filter(
                    (t) => t.node_id === n.id && t.state !== "closed",
                  ).length
                }{" "}
                个运行会话
              </span>
            </div>
            <div className="node-management-facts">
              <span>
                Codex 状态跟踪
                <b>
                  {n.capabilities?.includes("codex-hooks-v1")
                    ? "接入时自动安装"
                    : "需更新节点 Agent"}
                </b>
              </span>
              <span>
                Codex 默认代理
                <b>{n.has_codex_proxy ? "已配置" : "未配置"}</b>
              </span>
            </div>
            <HardwareDetails node={n} />
            <div className="node-management-actions">
              <div className="node-primary-actions">
                <CodexUpdateButton node={n} />
                <button
                  className="management-action-open"
                  onClick={() => onProxy(n)}
                >
                  代理设置
                </button>
                <button
                  className="management-action-secondary"
                  onClick={() => onRename(n)}
                >
                  重命名
                </button>
              </div>
              <section className="node-tracking-card">
                <div>
                  <strong>Codex 状态跟踪</strong>
                  <p>
                    {n.capabilities?.includes("codex-hooks-v1")
                      ? "Workdeck 会在节点连接时自动配置 Hooks，不需要逐台手动安装。首次启动 Codex 时，仍需在 /hooks 中审核并信任 Workdeck Hooks。"
                      : "此节点 Agent 版本不支持自动配置。更新 Agent 后，Workdeck 会在节点连接时自动安装；首次启动 Codex 时仍需在 /hooks 中审核并信任。"}
                  </p>
                </div>
              </section>
              <section className="node-revoke-card">
                <div>
                  <strong>撤销此节点的 Workdeck 身份</strong>
                  <p>
                    收回节点接入权限，结束其 Workdeck
                    终端及后台进程。离线节点下次连接时执行清理。项目文件会保留。
                  </p>
                </div>
                <button
                  className="management-action-danger"
                  title="撤销节点身份会关闭该节点的 Workdeck 终端并清理其运行资源。项目文件会保留。"
                  onClick={() => onRevoke(n)}
                >
                  撤销节点身份
                </button>
              </section>
            </div>
          </div>
        ))}
        {!nodes.length && (
          <p className="management-empty">尚未接入计算节点。</p>
        )}
      </div>
    </div>
  );
}

export function AccountPanel({
  username,
  onCodex,
  onPassword,
  onLogout,
}: {
  username: string;
  onCodex: () => void;
  onPassword: () => void;
  onLogout: () => void;
}) {
  return (
    <div className="management-panel">
      <div className="modal-symbol">
        <UserRound size={24} />
      </div>
      <h2>账户管理</h2>
      <p className="modal-description">
        当前登录：{username}。退出只影响此设备。
      </p>
      <div className="management-account-actions">
        <button className="secondary" onClick={onCodex}>
          Codex 账号
        </button>
        <button className="secondary" onClick={onPassword}>
          修改密码
        </button>
        <button className="secondary" onClick={onLogout}>
          <LogOut size={15} />
          退出此设备
        </button>
      </div>
    </div>
  );
}

export function SettingsPanel({
  fontSize,
  onFontSize,
  autoSave,
  onAutoSave,
}: {
  fontSize: number;
  onFontSize: (size: number) => void;
  autoSave: boolean;
  onAutoSave: (enabled: boolean) => void;
}) {
  const [notifications, setNotifications] = useState(
    () => localStorage.getItem("workdeck-task-notifications") === "on",
  );
  const routePreference = useSyncExternalStore(
    subscribeRoutePreference,
    readRoutePreference,
  );
  return (
    <div className="management-panel">
      <div className="modal-symbol">
        <Settings2 size={24} />
      </div>
      <h2>设置</h2>
      <p className="modal-description">
        显示和链路设置保存在当前浏览器；飞书通知设置在主服务生效。
      </p>
      <label className="management-setting">
        终端字号
        <Select
          aria-label="终端字号"
          value={String(fontSize)}
          options={Array.from(
            { length: MAX_FONT_SIZE - MIN_FONT_SIZE + 1 },
            (_, i) => i + MIN_FONT_SIZE,
          ).map((size) => ({
            value: String(size),
            label: `${size} px${size === DEFAULT_FONT_SIZE ? "（默认）" : ""}`,
          }))}
          onChange={(value) => onFontSize(Number(value))}
        />
      </label>
      <label className="management-setting">
        链路策略
        <Select
          aria-label="链路策略"
          value={routePreference}
          options={[
            { value: "prefer-direct", label: "优先直连" },
            { value: "balanced", label: "平衡延迟" },
          ]}
          onChange={(value) =>
            saveRoutePreference(
              value === "balanced" ? "balanced" : "prefer-direct",
            )
          }
        />
      </label>
      <p className="modal-description">
        优先直连允许适度增加延迟以节省主服务器带宽；不稳定或延迟过高时仍会中转。策略在下一轮检测生效。
      </p>
      <label className="management-check">
        <input
          type="checkbox"
          checked={autoSave}
          onChange={(e) => onAutoSave(e.target.checked)}
        />
        停止输入后自动保存文件
      </label>
      <p className="modal-description">
        默认关闭；遇到冲突、连接中断或草稿存储错误时暂停。
      </p>
      <label className="management-check">
        <input
          type="checkbox"
          checked={notifications}
          onChange={async (e) => {
            const enabled =
              e.target.checked &&
              "Notification" in window &&
              (await Notification.requestPermission()) === "granted";
            localStorage.setItem(
              "workdeck-task-notifications",
              enabled ? "on" : "off",
            );
            setNotifications(enabled);
          }}
        />
        Codex 停止或可能需要处理时显示浏览器通知
      </label>
      <p className="modal-description">
        仅在本设备页面打开并保持登录时生效；首次打开不会补发旧通知。浏览器需要允许通知。
      </p>
      <SSHClients />
      <FeishuSettings />
    </div>
  );
}
