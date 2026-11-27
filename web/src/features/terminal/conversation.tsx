import { useCallback, useEffect, useRef, useState } from "react";
import { CornerDownLeft, Search, X } from "lucide-react";
import { api } from "../../services/api";
import "./conversation.css";

type Turn = { id: string; prompt: string; started?: number };
type Page = { thread: string; turns?: Turn[]; cursor?: string };

export function Conversation({
  id,
  available,
  canJump,
  hint,
  locating,
  jumpError,
  onJump,
  onClose,
  onLatest,
  onFind,
}: {
  id: string;
  available: boolean;
  canJump: boolean;
  hint: string;
  locating: string;
  jumpError: string;
  onJump: (thread: string, turn: string) => void;
  onClose: () => void;
  onLatest: () => void;
  onFind?: () => void;
}) {
  const box = useRef<HTMLElement>(null),
    field = useRef<HTMLInputElement>(null),
    pending = useRef<AbortController | null>(null);
  const [input, setInput] = useState(""),
    [query, setQuery] = useState("");
  const [page, setPage] = useState<Page>({ thread: "" }),
    [loading, setLoading] = useState(false),
    [error, setError] = useState("");
  useEffect(() => {
    field.current?.focus();
  }, []);
  useEffect(() => {
    function outside(e: PointerEvent) {
      if (
        e.target instanceof Element &&
        !e.target.closest("[data-codex-index-toggle]") &&
        !box.current?.contains(e.target)
      )
        onClose();
    }
    document.addEventListener("pointerdown", outside);
    return () => document.removeEventListener("pointerdown", outside);
  }, [onClose]);
  useEffect(() => {
    const t = setTimeout(() => setQuery(input.trim()), 180);
    return () => clearTimeout(t);
  }, [input]);
  const read = useCallback(
    async (cursor = "", thread = "") => {
      pending.current?.abort();
      const controller = new AbortController();
      pending.current = controller;
      setError("");
      if (!cursor) setPage({ thread: "" });
      if (!available) {
        setLoading(false);
        return;
      }
      setLoading(true);
      try {
        let next = cursor;
        const seen = new Set<string>();
        do {
          if (seen.has(next)) throw Error("分页位置未前进，请重新读取");
          seen.add(next);
          const data = await api<Page>(`/terminals/${id}/conversation`, {
            method: "POST",
            cache: "no-store",
            signal: controller.signal,
            body: JSON.stringify({
              search: query || undefined,
              thread: thread || undefined,
              cursor: next || undefined,
            }),
          });
          if (controller.signal.aborted) return;
          if (thread && data.thread !== thread)
            throw Error("终端已切换对话，请重新打开列表");
          thread = data.thread;
          next = data.cursor || "";
          if (data.turns?.length || !next || seen.size >= 12) {
            setPage((previous) => ({
              thread: data.thread,
              cursor: next,
              turns: [
                ...(cursor ? previous.turns || [] : []),
                ...(data.turns || []),
              ],
            }));
            break;
          }
        } while (next);
      } catch (e) {
        if (!controller.signal.aborted) setError((e as Error).message);
      } finally {
        if (!controller.signal.aborted) setLoading(false);
      }
    },
    [id, available, query],
  );
  useEffect(() => {
    void read();
    return () => pending.current?.abort();
  }, [read]);
  return (
    <section
      ref={box}
      className="conversation-picker"
      role="dialog"
      aria-label="定位到 Codex 原文"
      onKeyDown={(e) => {
        if (
          e.key === "Escape" ||
          (e.key === "End" && (e.ctrlKey || e.metaKey))
        ) {
          e.preventDefault();
          e.stopPropagation();
          if (e.key === "Escape") onClose();
          else onLatest();
        } else if (e.target === field.current && e.key === "ArrowDown") {
          e.preventDefault();
          box.current
            ?.querySelector<HTMLButtonElement>(".turn-choice:not(:disabled)")
            ?.focus();
        }
      }}
    >
      <header>
        <strong>对话定位</strong>
        {onFind && (
          <button className="native-find" onClick={onFind}>
            原生查找
          </button>
        )}
        <button
          className="icon-button"
          aria-label="关闭对话定位"
          onClick={onClose}
        >
          <X size={15} />
        </button>
      </header>
      <label className="turn-search">
        <Search size={14} />
        <input
          ref={field}
          placeholder="搜索历史提问"
          aria-label="搜索提问"
          value={input}
          maxLength={120}
          onChange={(e) => setInput(e.target.value)}
        />
      </label>
      {hint && <small role="status">{hint}</small>}
      {jumpError && <p role="alert">{jumpError}</p>}
      <nav aria-label="历史提问">
        {page.turns?.map((t) => (
          <button
            className="turn-choice"
            key={t.id}
            disabled={!canJump || !!locating}
            title={t.prompt}
            aria-label={`跳转到原文：${t.prompt}`}
            onClick={() => onJump(page.thread, t.id)}
          >
            {t.started ? (
              <time>
                {new Date(t.started * 1000).toLocaleString("zh-CN", {
                  month: "2-digit",
                  day: "2-digit",
                  hour: "2-digit",
                  minute: "2-digit",
                  hour12: false,
                })}
              </time>
            ) : null}
            <span>{t.prompt}</span>
            <CornerDownLeft size={13} />
          </button>
        ))}
        {loading && <small role="status">正在查找提问…</small>}
        {error && <p role="alert">{error}</p>}
        {available && !loading && !error && !page.turns?.length && (
          <small>{query ? "没有匹配的提问" : "暂无提问"}</small>
        )}
        {(page.cursor || error) && !loading && (
          <button
            className="more-turns"
            onClick={() => void read(page.cursor, page.thread)}
          >
            {error ? "重试" : query ? "继续查找" : "加载更早的提问"}
          </button>
        )}
      </nav>
      {locating && <small role="status">正在定位到原生终端…</small>}
    </section>
  );
}
