import { useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import type { FileClient } from "../../services/files/client";
import { prepareHTML, cachedHTMLAssets } from "./html-assets";

type Rendered = Awaited<ReturnType<typeof prepareHTML>> & { key: string };

function HTMLFrame({ page }: { page: Rendered }) {
  const frame = useRef<HTMLIFrameElement>(null);
  const [failed, setFailed] = useState(false);
  useLayoutEffect(() => {
    const element = frame.current!;
    const timer = window.setTimeout(() => setFailed(true), 9000);
    function ready(event: MessageEvent) {
      if (
        event.source !== element.contentWindow ||
        event.origin !== "null" ||
        event.data?.type !== "workdeck-html-preview" ||
        event.data.key !== page.key ||
        !event.ports[0]
      )
        return;
      window.removeEventListener("message", ready);
      window.clearTimeout(timer);
      event.ports[0].postMessage(page.html);
      event.ports[0].close();
    }
    window.addEventListener("message", ready);
    element.src = "/html-preview-frame.html#" + page.key;
    return () => {
      window.removeEventListener("message", ready);
      window.clearTimeout(timer);
    };
  }, [page]);
  return (
    <>
      {failed && <p role="alert">HTML 预览未能启动，请刷新预览。</p>}
      <iframe
        title="HTML 预览"
        ref={frame}
        sandbox="allow-scripts"
        referrerPolicy="no-referrer"
      />
    </>
  );
}

export function HTMLPreview({
  text,
  path,
  client,
  revision,
}: {
  text: string;
  path: string;
  client: FileClient | null;
  revision: number;
}) {
  const [page, setPage] = useState<Rendered>(),
    [error, setError] = useState("");
  const readAsset = useMemo(
    () =>
      cachedHTMLAssets(async (file, limit, signal) => {
        if (!client) throw new Error("文件连接已断开");
        return (await client.readBytes(file, "", limit, signal)).bytes;
      }),
    [client, path, revision],
  );
  useEffect(() => {
    const abort = new AbortController();
    const timer = window.setTimeout(async () => {
      try {
        const rendered = await prepareHTML(text, path, readAsset, abort.signal);
        if (!abort.signal.aborted) {
          setPage({ ...rendered, key: crypto.randomUUID() });
          setError("");
        }
      } catch (e) {
        if (!abort.signal.aborted) {
          setError((e as Error).message);
          setPage(undefined);
        }
      }
    }, 250);
    return () => {
      clearTimeout(timer);
      abort.abort();
    };
  }, [text, path, readAsset]);
  return (
    <div className="workspace-html-preview">
      {error && <p role="alert">{error}</p>}
      {page?.warnings.length ? (
        <details>
          <summary>{page.warnings.length} 项资源提示</summary>
          {page.warnings.map((w) => (
            <div key={w}>{w}</div>
          ))}
        </details>
      ) : null}
      {page ? (
        <HTMLFrame key={page.key} page={page} />
      ) : (
        !error && <div className="workbench-empty">正在生成 HTML 预览…</div>
      )}
    </div>
  );
}
