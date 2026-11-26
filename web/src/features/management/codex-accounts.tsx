import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  Check,
  Copy,
  ExternalLink,
  Fingerprint,
  RefreshCw,
  Star,
  Trash2,
} from "lucide-react";
import type { ComputeNode } from "../../types";
import { api } from "../../services/api";
import { Select } from "../../components/select";
import {
  QuotaBreakdown,
  quotaTime,
  type QuotaDetails,
} from "./codex-quota-details";
import "./codex-accounts.css";

type Window = { bucket: string; used: number; reset?: number };
type Account = {
  id: string;
  label: string;
  email: string;
  workspace?: string;
  plan?: string;
  bindings: { node: string; preferred: boolean }[];
  windows: Window[];
  details?: QuotaDetails;
  sampled: number;
  attempted: number;
  problem?: string;
};
type Point = { at: number; windows: Window[] | null; resetCount?: number };
type Grant = {
  id: string;
  state: string;
  account_id?: string;
  code?: string;
  url?: string;
  problem?: string;
};
const title = (a: Account) => a.label || a.email;
const weekly = (a: Account) =>
  a.windows.find((w) => w.bucket === "codex") || a.windows[0];
const remaining = (w: Window) => Number((100 - w.used).toFixed(1));
const time = (seconds: number) =>
  new Date(seconds * 1000).toLocaleString("zh-CN", {
    timeZone: "Asia/Shanghai",
    month: "2-digit",
    day: "2-digit",
    hour: "2-digit",
    minute: "2-digit",
    hour12: false,
  });
const supported = (n?: ComputeNode) =>
  !!n?.capabilities?.includes("codex-accounts-v1");
const errorText = (e: unknown) => (e as Error).message;

function DeviceLogin({
  node,
  onDone,
}: {
  node: string;
  onDone: (id: string) => void;
}) {
  const [grant, setGrant] = useState<Grant | null>(null),
    [busy, setBusy] = useState(false),
    [error, setError] = useState(""),
    [copied, setCopied] = useState(false);
  const onFinish = useRef(onDone);
  onFinish.current = onDone;
  const request = useRef<AbortController | null>(null);
  useEffect(() => () => request.current?.abort(), []);
  const apply = useCallback((g: Grant) => {
    setGrant(g);
    if (g.state === "complete" && g.account_id) {
      setGrant(null);
      setError("");
      onFinish.current(g.account_id);
    }
    if (g.state === "failed") {
      setGrant(null);
      setError(g.problem || "授权未完成，可以重新获取设备码");
    }
  }, []);
  const pending = grant?.id;
  useEffect(() => {
    if (!pending) return;
    const c = new AbortController();
    let timer: ReturnType<typeof setTimeout>;
    const poll = async () => {
      try {
        const g = await api<Grant>(`/codex-logins/${pending}`, {
          signal: c.signal,
        });
        if (c.signal.aborted) return;
        setError("");
        apply(g);
        if (g.state !== "pending") return;
      } catch (e) {
        if (c.signal.aborted) return;
        setError(errorText(e));
      }
      timer = setTimeout(poll, 2500);
    };
    timer = setTimeout(poll, 1500);
    return () => {
      c.abort();
      clearTimeout(timer);
    };
  }, [pending, apply]);
  async function start() {
    const c = new AbortController();
    request.current = c;
    setBusy(true);
    setError("");
    setCopied(false);
    try {
      const g = await api<Grant>(`/nodes/${node}/codex-logins`, {
        method: "POST",
        signal: c.signal,
      });
      if (!c.signal.aborted) apply(g);
    } catch (e) {
      if (!c.signal.aborted) setError(errorText(e));
    } finally {
      if (!c.signal.aborted) setBusy(false);
    }
  }
  return (
    <div className="codex-device">
      {grant ? (
        <>
          <span className="codex-muted">
            在 OpenAI 页面登录并输入一次性设备码
          </span>
          {grant.code && (
            <div className="codex-device-code">
              <code>{grant.code}</code>
              <button
                type="button"
                aria-label="复制设备码"
                onClick={async () => {
                  try {
                    await navigator.clipboard.writeText(grant.code!);
                    setCopied(true);
                  } catch {
                    setError("请选中设备码并复制");
                  }
                }}
              >
                {copied ? <Check size={16} /> : <Copy size={16} />}
              </button>
            </div>
          )}
          <div className="codex-actions">
            {grant.url && (
              <a
                className="secondary"
                href={grant.url}
                target="_blank"
                rel="noopener noreferrer"
              >
                打开 OpenAI 授权页 <ExternalLink size={14} />
              </a>
            )}
            <button
              type="button"
              className="secondary"
              disabled={busy}
              onClick={async () => {
                setBusy(true);
                try {
                  const g = await api<Grant>(`/codex-logins/${grant.id}`, {
                    method: "DELETE",
                  });
                  apply(g);
                } catch (e) {
                  setError(errorText(e));
                } finally {
                  setBusy(false);
                }
              }}
            >
              取消授权
            </button>
          </div>
        </>
      ) : (
        <button
          className="secondary"
          type="button"
          disabled={!node || busy}
          onClick={start}
        >
          <Fingerprint size={16} />
          {busy ? "正在获取设备码…" : "使用设备码添加账号"}
        </button>
      )}
      {error && (
        <div role="alert" className="form-error">
          {error}
        </div>
      )}
    </div>
  );
}

export function LaunchAccount({
  node,
  value,
  onChange,
  onLoading,
}: {
  node?: ComputeNode;
  value: string;
  onChange: (v: string) => void;
  onLoading: (v: boolean) => void;
}) {
  const [accounts, setAccounts] = useState<Account[]>([]),
    [error, setError] = useState(""),
    [revision, reload] = useState(0);
  const selectAfter = useRef<string | null>(null);
  const nodeID = node?.id,
    enabled = supported(node);
  useEffect(() => {
    if (!enabled) {
      onChange("");
      onLoading(false);
      return;
    }
    const c = new AbortController();
    onLoading(true);
    setError("");
    api<Account[]>("/codex-accounts", { signal: c.signal })
      .then((all) => {
        if (c.signal.aborted) return;
        const available = all.filter((a) =>
          a.bindings.some((b) => b.node === nodeID),
        );
        setAccounts(available);
        const preferred = available.find((a) =>
          a.bindings.some((b) => b.node === nodeID && b.preferred),
        );
        onChange(
          available.find((a) => a.id === selectAfter.current)?.id ||
            preferred?.id ||
            "",
        );
        selectAfter.current = null;
      })
      .catch((e) => {
        if (!c.signal.aborted) {
          setError(errorText(e));
          onChange("");
        }
      })
      .finally(() => {
        if (!c.signal.aborted) onLoading(false);
      });
    return () => c.abort();
  }, [nodeID, enabled, onChange, onLoading, revision]);
  if (!enabled) return null;
  return (
    <div className="codex-launch-account">
      <label>
        Codex 账号
        <Select
          aria-label="Codex 账号"
          value={value}
          onChange={onChange}
          options={[
            { value: "", label: "节点原有账号" },
            ...accounts.map((a) => {
              const w = weekly(a);
              return {
                value: a.id,
                label: title(a) + (w ? ` · 周剩余 ${remaining(w)}%` : ""),
              };
            }),
          ]}
        />
      </label>
      {error && (
        <p className="form-error">
          {error}{" "}
          <button
            type="button"
            className="secondary"
            onClick={() => reload((v) => v + 1)}
          >
            重试
          </button>
        </p>
      )}
      {nodeID && (
        <details>
          <summary>授权其他 Codex 账号</summary>
          <DeviceLogin
            node={nodeID}
            onDone={(id) => {
              selectAfter.current = id;
              reload((v) => v + 1);
            }}
          />
        </details>
      )}
    </div>
  );
}

function SampleDetails({ id, point }: { id: string; point: Point }) {
  const [sample, setSample] = useState<{ details?: QuotaDetails }>();
  const [problem, setProblem] = useState("");
  useEffect(() => {
    const c = new AbortController();
    api<{ details?: QuotaDetails }>(
      `/codex-accounts/${id}/history/${point.at}`,
      { signal: c.signal },
    )
      .then((value) => {
        if (!c.signal.aborted) setSample(value);
      })
      .catch((e) => {
        if (!c.signal.aborted) setProblem(errorText(e));
      });
    return () => c.abort();
  }, [id, point]);
  return (
    <div className="codex-sample">
      <strong>{quotaTime(point.at)}（北京时间）</strong>
      {point.windows?.map((w) => (
        <small key={w.bucket}>
          {w.bucket} · 周剩余 {remaining(w)}%
        </small>
      ))}
      {sample?.details ? (
        <QuotaBreakdown value={sample.details} />
      ) : (
        <small>
          {problem ||
            (sample
              ? point.windows
                ? "本次采样没有扩展额度信息。"
                : "本次采样未取得额度。"
              : "正在读取采样…")}
        </small>
      )}
    </div>
  );
}

function Trend({
  id,
  bucket,
  version,
}: {
  id: string;
  bucket: string;
  version: number;
}) {
  const [hover, setHover] = useState<number | null>(null);
  const [metric, setMetric] = useState("weekly");
  const [selectedAt, setSelectedAt] = useState<number | null>(null);
  const [days, setDays] = useState("7"),
    [points, setPoints] = useState<Point[]>([]),
    [error, setError] = useState("");
  const history = useRef<{ id: string; days: string; points: Point[] } | null>(
    null,
  );
  useEffect(() => {
    const c = new AbortController();
    const cached = history.current;
    const previous =
      cached?.id === id && cached.days === days ? cached.points : [];
    const since = previous.at(-1)?.at;
    if (!previous.length) setPoints([]);
    setError("");
    const query = new URLSearchParams({ days });
    if (since !== undefined) query.set("since", String(since));
    api<Point[]>(`/codex-accounts/${id}/history?${query}`, {
      signal: c.signal,
    })
      .then((received) => {
        if (c.signal.aborted) return;
        const start = Math.floor(Date.now() / 1000) - Number(days) * 86400;
        // Include the last second again: a manual refresh can replace that sample.
        const next =
          since === undefined
            ? received
            : [
                ...previous.filter((p) => p.at >= start && p.at < since),
                ...received.filter((p) => p.at >= since),
              ];
        history.current = { id, days, points: next };
        setPoints(next);
      })
      .catch((e) => {
        if (!c.signal.aborted) setError(errorText(e));
      });
    return () => c.abort();
  }, [id, days, version]);
  const cards = metric === "cards";
  const { samples, paths, max } = useMemo(() => {
    const end = Math.floor(Date.now() / 1000),
      start = end - Number(days) * 86400;
    const max = cards
      ? points.reduce((n, p) => Math.max(n, p.resetCount ?? 0), 1)
      : 100;
    const samples: { x: number; y: number; at: number; value: number }[] = [];
    const paths: { x: number; y: number; coords: string[] }[] = [];
    let previous: { at: number; reset?: number; y: number } | undefined;
    for (const p of points) {
      const w = p.windows?.find((item) => item.bucket === bucket);
      const value = cards ? p.resetCount : w && remaining(w);
      if (value == null) {
        previous = undefined;
        continue;
      }
      const x =
        4 + Math.max(0, Math.min(1, (p.at - start) / (end - start))) * 392;
      const y = 96 - (value / max) * 90;
      if (
        !previous ||
        p.at - previous.at > 32 * 60 ||
        (!cards && previous.reset !== w?.reset)
      )
        paths.push({ x, y, coords: [] });
      else if (cards && y !== previous.y)
        paths[paths.length - 1].coords.push(`${x},${previous.y}`);
      paths[paths.length - 1].coords.push(`${x},${y}`);
      samples.push({ x, y, at: p.at, value });
      previous = { at: p.at, reset: w?.reset, y };
    }
    return {
      samples,
      paths: paths.map((p) => ({
        ...p,
        single: p.coords.length === 1,
        coords: p.coords.join(" "),
      })),
      max,
    };
  }, [points, days, cards, bucket]);
  function closest(x: number) {
    let low = 0,
      high = samples.length;
    while (low < high) {
      const mid = (low + high) >>> 1;
      if (samples[mid].x < x) low = mid + 1;
      else high = mid;
    }
    const right = samples[low],
      left = samples[low - 1];
    return !right || (left && x - left.x < right.x - x) ? left : right;
  }
  const nearest = hover === null ? undefined : closest(hover);
  const unit = cards ? " 张" : "%";
  const selectedIndex =
    selectedAt === null ? -1 : points.findIndex((p) => p.at === selectedAt);
  const selected = points[selectedIndex];
  return (
    <section className="codex-trend">
      <header>
        <div role="group" aria-label="趋势指标">
          <button
            type="button"
            aria-pressed={!cards}
            onClick={() => setMetric("weekly")}
          >
            周额度剩余趋势
          </button>
          <button
            type="button"
            aria-pressed={cards}
            onClick={() => setMetric("cards")}
          >
            重置卡趋势
          </button>
        </div>
        <div role="group" aria-label="趋势时间范围">
          {["7", "30"].map((d) => (
            <button
              type="button"
              key={d}
              aria-pressed={days === d}
              onClick={() => setDays(d)}
            >
              {d} 天
            </button>
          ))}
        </div>
      </header>
      {paths.length ? (
        <>
          <div className="codex-plot">
            <div className="codex-scale" aria-hidden="true">
              <span>
                {max}
                {unit}
              </span>
              <span>{!cards || max % 2 === 0 ? `${max / 2}${unit}` : ""}</span>
              <span>0{unit}</span>
            </div>
            <svg
              onPointerMove={(event) => {
                const rect = event.currentTarget.getBoundingClientRect();
                setHover(((event.clientX - rect.left) * 400) / rect.width);
              }}
              onPointerLeave={() => setHover(null)}
              onClick={(event) => {
                const rect = event.currentTarget.getBoundingClientRect();
                const p = closest(
                  ((event.clientX - rect.left) * 400) / rect.width,
                );
                if (p) setSelectedAt(p.at);
              }}
              role="img"
              aria-label={
                cards
                  ? "按采样时间显示的可用重置卡数"
                  : "按采样时间显示的周剩余额度"
              }
              viewBox="0 0 400 102"
              preserveAspectRatio="none"
            >
              {[6, 51, 96].map((y) => (
                <line
                  key={y}
                  x1="0"
                  y1={y}
                  x2="400"
                  y2={y}
                  stroke="var(--line)"
                  strokeDasharray="3 4"
                />
              ))}
              {paths.map((s, i) =>
                s.single ? (
                  <circle
                    key={i}
                    cx={s.x}
                    cy={s.y}
                    r="2.5"
                    fill="var(--green)"
                  />
                ) : (
                  <polyline
                    key={i}
                    points={s.coords}
                    stroke="var(--green)"
                    fill="none"
                    strokeWidth="2"
                    vectorEffect="non-scaling-stroke"
                  />
                ),
              )}
              {nearest && (
                <circle
                  cx={nearest.x}
                  cy={nearest.y}
                  r="3.5"
                  fill="var(--accent)"
                />
              )}
            </svg>
          </div>
          <footer>
            <span>{days} 天前</span>
            {nearest && (
              <span>
                {time(nearest.at)} · 剩余 {nearest.value}
                {unit}
              </span>
            )}
            <span>现在</span>
          </footer>
        </>
      ) : (
        <p className="codex-muted">
          {error ||
            (cards
              ? "此时间范围暂无重置卡数量样本"
              : "此时间范围暂无周额度样本")}
        </p>
      )}
      {points.length > 0 && (
        <div className="codex-sample-nav">
          <button
            type="button"
            aria-expanded={!!selected}
            onClick={() =>
              setSelectedAt(selected ? null : points[points.length - 1].at)
            }
          >
            {selected ? "收起采样明细" : "查看采样明细"}
          </button>
          {selected && (
            <>
              <button
                type="button"
                disabled={selectedIndex === 0}
                onClick={() => setSelectedAt(points[selectedIndex - 1].at)}
              >
                上一次
              </button>
              <button
                type="button"
                disabled={selectedIndex === points.length - 1}
                onClick={() => setSelectedAt(points[selectedIndex + 1].at)}
              >
                下一次
              </button>
            </>
          )}
        </div>
      )}
      {selected && <SampleDetails key={selected.at} id={id} point={selected} />}
    </section>
  );
}

export function CodexAccounts({ nodes }: { nodes: ComputeNode[] }) {
  const available = nodes.filter((n) => n.online && supported(n));
  const [node, setNode] = useState(available[0]?.id || ""),
    [accounts, setAccounts] = useState<Account[]>([]),
    [selected, setSelected] = useState(""),
    [name, setName] = useState(""),
    [revision, reload] = useState(0),
    [error, setError] = useState(""),
    [busy, setBusy] = useState(false),
    [loaded, setLoaded] = useState(false),
    [remove, setRemove] = useState(""),
    [bucket, setBucket] = useState("");
  const active = accounts.find((a) => a.id === selected) || accounts[0];
  const nodeID =
    available.find((n) => n.id === node)?.id || available[0]?.id || "";
  useEffect(() => {
    const c = new AbortController();
    let timer: ReturnType<typeof setTimeout>;
    const update = async () => {
      try {
        const list = await api<Account[]>("/codex-accounts", {
          signal: c.signal,
        });
        if (!c.signal.aborted) {
          setAccounts(list);
          setLoaded(true);
        }
      } catch (e) {
        if (!c.signal.aborted) setError(errorText(e));
      }
      if (!c.signal.aborted) timer = setTimeout(update, 20000);
    };
    void update();
    return () => {
      c.abort();
      clearTimeout(timer);
    };
  }, [revision]);
  useEffect(() => {
    setName(active?.label || "");
    setRemove("");
    setBucket("");
  }, [active?.id, active?.label]);
  async function action(path: string, method: string, body?: object) {
    setBusy(true);
    setError("");
    try {
      await api(path, {
        method,
        body: body ? JSON.stringify(body) : undefined,
        signal: AbortSignal.timeout(125000),
      });
      setRemove("");
      reload((n) => n + 1);
    } catch (e) {
      setError(errorText(e));
    } finally {
      setBusy(false);
    }
  }
  const w =
    active?.windows.find((item) => item.bucket === bucket) ||
    (active && weekly(active));
  return (
    <>
      <header className="codex-accounts-heading">
        <div className="modal-symbol">
          <Fingerprint size={24} />
        </div>
        <h2 id="codex-accounts-title">Codex 账号</h2>
      </header>
      <section
        className="codex-accounts"
        aria-labelledby="codex-accounts-title"
        tabIndex={0}
      >
        <div className="codex-enroll">
          <label>
            授权节点
            <Select
              aria-label="授权节点"
              value={nodeID}
              options={available.map((n) => ({ value: n.id, label: n.name }))}
              onChange={setNode}
              placeholder="没有支持多账号的在线节点"
            />
          </label>
          <DeviceLogin
            key={nodeID}
            node={nodeID}
            onDone={(id) => {
              setSelected(id);
              reload((v) => v + 1);
            }}
          />
        </div>
        {error && (
          <p role="alert" className="form-error">
            {error}
          </p>
        )}
        {active ? (
          <div className="codex-account-grid">
            <nav aria-label="已添加的 Codex 账号">
              {accounts.map((a) => (
                <button
                  key={a.id}
                  type="button"
                  aria-pressed={a.id === active.id}
                  onClick={() => {
                    setSelected(a.id);
                    setError("");
                  }}
                >
                  <b>{title(a)}</b>
                  <small>
                    {[a.workspace, a.plan].filter(Boolean).join(" · ") ||
                      a.email}
                  </small>
                </button>
              ))}
            </nav>
            <div className="codex-account-details">
              <header>
                <div>
                  <b>{title(active)}</b>
                  <small>
                    {[active.email, active.workspace, active.plan]
                      .filter(Boolean)
                      .join(" · ")}
                  </small>
                </div>
                <button
                  type="button"
                  title="刷新额度"
                  aria-label="刷新额度"
                  className="secondary"
                  disabled={busy}
                  onClick={() =>
                    action(`/codex-accounts/${active.id}/refresh`, "POST")
                  }
                >
                  <RefreshCw size={15} />
                </button>
              </header>
              <div className="codex-quota">
                <div>
                  <span>本周剩余</span>
                  <strong>{w ? `${remaining(w)}%` : "—"}</strong>
                </div>
                {w && (
                  <progress
                    aria-label="本周剩余额度"
                    max="100"
                    value={remaining(w)}
                  />
                )}
                {active.windows.length > 1 && (
                  <Select
                    aria-label="额度分类"
                    value={w?.bucket || ""}
                    options={active.windows.map((item) => ({
                      value: item.bucket,
                      label: item.bucket,
                    }))}
                    onChange={setBucket}
                  />
                )}
                <small>
                  {w?.reset
                    ? `重置 ${time(w.reset)}（北京时间）`
                    : !active.sampled
                      ? "等待节点采样"
                      : w
                        ? "重置时间未提供"
                        : "当前账号未返回七天额度窗口"}
                  {active.sampled > 0 && ` · 上次采样 ${time(active.sampled)}`}
                </small>
                {active.problem && (
                  <p role="status">
                    {active.problem}
                    {active.attempted > 0 && ` · ${time(active.attempted)}`}
                  </p>
                )}
              </div>
              <QuotaBreakdown value={active.details} />
              <Trend
                key={active.id}
                id={active.id}
                bucket={w?.bucket || "codex"}
                version={revision + active.sampled + active.attempted}
              />
              <form
                className="codex-alias"
                onSubmit={(e) => {
                  e.preventDefault();
                  void action(`/codex-accounts/${active.id}`, "PATCH", {
                    label: name.trim(),
                  });
                }}
              >
                <label>
                  账号别名
                  <input
                    value={name}
                    onChange={(e) => setName(e.target.value)}
                    maxLength={64}
                    placeholder={active.email}
                  />
                </label>
                <button
                  className="secondary"
                  disabled={busy || name === active.label}
                >
                  保存
                </button>
              </form>
              <strong>已授权节点</strong>
              {active.bindings.map((b) => (
                <div key={b.node} className="codex-binding">
                  <span>
                    {nodes.find((n) => n.id === b.node)?.name || b.node}
                  </span>
                  {remove === b.node ? (
                    <>
                      <small>
                        {active.bindings.length === 1
                          ? "移除最后一个授权将清除该账号的额度历史。"
                          : "移除此节点的登录凭据？"}
                      </small>
                      <button
                        type="button"
                        disabled={busy}
                        onClick={() =>
                          action(
                            `/nodes/${b.node}/codex-accounts/${active.id}`,
                            "DELETE",
                          )
                        }
                      >
                        确认移除
                      </button>
                      <button onClick={() => setRemove("")}>取消</button>
                    </>
                  ) : (
                    <>
                      <button
                        type="button"
                        className={b.preferred ? "is-default" : ""}
                        aria-pressed={b.preferred}
                        disabled={busy}
                        onClick={() =>
                          action(`/nodes/${b.node}/codex-default`, "PUT", {
                            account_id: b.preferred ? "" : active.id,
                          })
                        }
                      >
                        <Star size={14} />
                        {b.preferred ? "默认账号" : "设为默认"}
                      </button>
                      <button
                        type="button"
                        title="移除此节点授权"
                        aria-label="移除此节点授权"
                        disabled={busy}
                        onClick={() => setRemove(b.node)}
                      >
                        <Trash2 size={14} />
                      </button>
                    </>
                  )}
                </div>
              ))}
            </div>
          </div>
        ) : (
          <p className="codex-muted">
            {loaded
              ? "尚未添加账号。选择一个节点，使用设备码登录后即可查看额度。"
              : "正在读取账号…"}
          </p>
        )}
      </section>
    </>
  );
}
