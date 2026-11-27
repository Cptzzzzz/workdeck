import { useCallback, useEffect, useRef, useState } from "react";
import { ChevronLeft, ChevronRight, Search, X } from "lucide-react";
import { api } from "../../services/api";
import "./conversation.css";

type Turn = { id: string; prompt: string; started?: number };
type Item = {
  role: "user" | "assistant" | "plan";
  text: string;
  continued?: boolean;
};
type Page = { thread: string; cursor?: string; turns?: Turn[]; items?: Item[] };
type Load<T> = {
  key: string | null;
  rows: T[];
  thread: string;
  next: string;
  busy: boolean;
  error: string;
};
const turns = (p: Page) => p.turns || [],
  items = (p: Page) => p.items || [];

function usePages<T>(
  id: string,
  query: string | null,
  select: (p: Page) => T[],
) {
  const [state, setState] = useState<Load<T>>({
    key: null,
    rows: [],
    thread: "",
    next: "",
    busy: false,
    error: "",
  });
  const pending = useRef<AbortController | null>(null);
  const read = useCallback(
    async (cursor = "", thread = "") => {
      pending.current?.abort();
      if (query === null) return;
      const ctl = new AbortController();
      pending.current = ctl;
      setState((s) => ({
        key: query,
        rows: cursor ? s.rows : [],
        thread,
        next: cursor,
        busy: true,
        error: "",
      }));
      try {
        let next = cursor,
          rows: T[] = [];
        const seen = new Set<string>();
        // Search can skip whole pages, as can turns containing mostly tool output.
        do {
          if (seen.has(next)) throw Error("分页位置未前进，请重新读取");
          seen.add(next);
          const params = JSON.parse(query);
          if (thread) params.thread = thread;
          if (next) params.cursor = next;
          const p = await api<Page>(`/terminals/${id}/conversation`, {
            method: "POST",
            body: JSON.stringify(params),
            signal: ctl.signal,
            cache: "no-store",
          });
          if (ctl.signal.aborted) return;
          if (thread && p.thread !== thread)
            throw Error("终端已切换对话，请重新打开目录");
          thread = p.thread;
          rows = select(p);
          next = p.cursor || "";
        } while (!rows.length && next && seen.size < 12);
        setState((s) => ({
          key: query,
          rows: cursor ? [...s.rows, ...rows] : rows,
          thread,
          next,
          busy: false,
          error: "",
        }));
      } catch (e) {
        if (!ctl.signal.aborted)
          setState((s) => ({ ...s, busy: false, error: (e as Error).message }));
      }
    },
    [id, query, select],
  );
  useEffect(() => {
    void read();
    return () => pending.current?.abort();
  }, [read]);
  return {
    state:
      state.key === query
        ? state
        : {
            rows: [] as T[],
            thread: "",
            next: "",
            busy: query !== null,
            error: "",
          },
    read,
  };
}

const when = (s?: number) =>
  s
    ? new Date(s * 1000).toLocaleString("zh-CN", {
        month: "2-digit",
        day: "2-digit",
        hour: "2-digit",
        minute: "2-digit",
        hour12: false,
      })
    : "";

export function Conversation({
  id,
  available,
  onClose,
  onLatest,
  onFind,
}: {
  id: string;
  available: boolean;
  onClose: () => void;
  onLatest: () => void;
  onFind?: () => void;
}) {
  const [input, setInput] = useState(""),
    [search, setSearch] = useState(""),
    [choice, setChoice] = useState("");
  const searchBox = useRef<HTMLInputElement>(null),
    paper = useRef<HTMLDivElement>(null);
  useEffect(() => {
    searchBox.current?.focus();
  }, []);
  useEffect(() => {
    const t = setTimeout(() => {
      setSearch(input.trim());
    }, 200);
    return () => clearTimeout(t);
  }, [input]);
  const list = usePages(
    id,
    available ? JSON.stringify(search ? { search } : {}) : null,
    turns,
  );
  const entries = list.state.rows;
  const i = Math.max(
      0,
      entries.findIndex((x) => x.id === choice),
    ),
    active = entries[i];
  const detail = usePages(
    id,
    active
      ? JSON.stringify({
          thread: list.state.thread,
          turn: active.id,
        })
      : null,
    items,
  );
  useEffect(() => {
    if (paper.current) paper.current.scrollTop = 0;
  }, [active?.id, list.state.thread]);
  const moreList = () => void list.read(list.state.next, list.state.thread);
  const moreItems = () =>
    void detail.read(detail.state.next, detail.state.thread);
  return (
    <section
      className="conversation-reader"
      aria-label="Codex 对话定位"
      onKeyDown={(e) => {
        if (
          e.key === "Escape" ||
          (e.key === "End" && (e.ctrlKey || e.metaKey))
        ) {
          e.preventDefault();
          e.stopPropagation();
          if (e.key === "Escape") onClose();
          else onLatest();
        }
      }}
    >
      <header>
        <strong>对话定位</strong>
        {onFind && <button onClick={onFind}>在终端原文中查找</button>}
        <button
          className="icon-button"
          aria-label="关闭对话定位"
          onClick={onClose}
        >
          <X size={15} />
        </button>
      </header>
      <div className="conversation-body">
        <div className="conversation-index">
          <label>
            <Search size={14} />
            <input
              ref={searchBox}
              value={input}
              maxLength={120}
              onChange={(e) => setInput(e.target.value)}
              placeholder="搜索提问"
              aria-label="搜索提问"
            />
          </label>
          <nav aria-label="历史提问">
            {entries.map((t) => (
              <button
                key={t.id}
                title={t.prompt}
                aria-current={t.id === active?.id ? "true" : undefined}
                onClick={() => setChoice(t.id)}
              >
                {t.started ? <time>{when(t.started)}</time> : null}
                <span>{t.prompt}</span>
              </button>
            ))}
            {list.state.busy && <small role="status">正在查找对话…</small>}
            {list.state.error && <p role="alert">{list.state.error}</p>}
            {!available && <p>此节点尚未提供对话目录。</p>}
            {available &&
              !list.state.busy &&
              !entries.length &&
              !list.state.error && (
                <small>{search ? "没有匹配的提问" : "还没有对话轮次"}</small>
              )}
            {(list.state.next || list.state.error) && !list.state.busy && (
              <button className="conversation-more" onClick={moreList}>
                {list.state.error
                  ? "重试"
                  : search
                    ? "继续查找"
                    : "加载更早的提问"}
              </button>
            )}
          </nav>
        </div>
        <div className="conversation-turn">
          {active && (
            <header>
              <strong>{when(active.started) || "对话记录"}</strong>
              <button
                aria-label="上一轮（更早）"
                title="上一轮（更早）"
                disabled={i + 1 >= entries.length}
                onClick={() => setChoice(entries[i + 1].id)}
              >
                <ChevronLeft size={15} />
              </button>
              <button
                aria-label="下一轮（更新）"
                title="下一轮（更新）"
                disabled={!i}
                onClick={() => setChoice(entries[i - 1].id)}
              >
                <ChevronRight size={15} />
              </button>
            </header>
          )}
          <div
            ref={paper}
            className="conversation-paper"
            tabIndex={0}
            aria-label="本轮对话"
          >
            {detail.state.rows.map((x, j) => (
              <article key={j} className={"conversation-" + x.role}>
                {!x.continued && (
                  <b>
                    {x.role === "user"
                      ? "你"
                      : x.role === "plan"
                        ? "计划"
                        : "Codex"}
                  </b>
                )}
                <div>{x.text}</div>
              </article>
            ))}
            {detail.state.busy && (
              <small role="status">正在读取本轮内容…</small>
            )}
            {detail.state.error && <p role="alert">{detail.state.error}</p>}
            {(detail.state.next || detail.state.error) &&
              !detail.state.busy && (
                <button className="conversation-more" onClick={moreItems}>
                  {detail.state.error ? "重试" : "继续读取本轮内容"}
                </button>
              )}
            {active &&
              !detail.state.busy &&
              !detail.state.error &&
              !detail.state.rows.length &&
              !detail.state.next && <small>本轮尚无可显示的消息。</small>}
          </div>
        </div>
      </div>
    </section>
  );
}
