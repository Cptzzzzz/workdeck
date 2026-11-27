import { parse, serialize, type DefaultTreeAdapterTypes as Tree } from "parse5";
import postcss from "postcss";
import valueParser from "postcss-value-parser";
import { relativeWorkspacePath } from "./preview-utils";

type ReadAsset = (
  path: string,
  limit: number,
  signal: AbortSignal,
) => Promise<Uint8Array>;
const MiB = 1024 * 1024;
const types: Record<string, string> = {
  css: "text/css",
  js: "text/javascript",
  mjs: "text/javascript",
  png: "image/png",
  jpg: "image/jpeg",
  jpeg: "image/jpeg",
  gif: "image/gif",
  webp: "image/webp",
  svg: "image/svg+xml",
  ico: "image/x-icon",
  avif: "image/avif",
  woff: "font/woff",
  woff2: "font/woff2",
  ttf: "font/ttf",
  otf: "font/otf",
  mp3: "audio/mpeg",
  ogg: "audio/ogg",
  wav: "audio/wav",
  mp4: "video/mp4",
  webm: "video/webm",
};
const denied = "data:,";
const allowedData = /^data:(?:image\/|font\/|audio\/|video\/)/i;

function dataURL(mime: string, bytes: Uint8Array) {
  let binary = "";
  for (let i = 0; i < bytes.length; i += 16384)
    binary += String.fromCharCode(...bytes.subarray(i, i + 16384));
  return "data:" + mime + ";base64," + btoa(binary);
}

// Reuse local bytes while editing one HTML draft. A manual refresh or a
// change of workspace connection creates a new reader.
export function cachedHTMLAssets(read: ReadAsset): ReadAsset {
  const files = new Map<string, Uint8Array>();
  let used = 0;
  return async (path, limit, signal) => {
    signal.throwIfAborted();
    const hit = files.get(path);
    if (hit) {
      if (hit.byteLength > limit) throw new Error("资源超出本页大小限制");
      return hit;
    }
    const bytes = await read(path, limit, signal);
    signal.throwIfAborted();
    if (files.size >= 64 || used + bytes.byteLength > 24 * MiB) {
      files.clear();
      used = 0;
    }
    files.set(path, bytes);
    used += bytes.byteLength;
    return bytes;
  };
}

export async function prepareHTML(
  text: string,
  path: string,
  read: ReadAsset,
  signal: AbortSignal,
) {
  // Parse without a browser document: discovering a URL must never issue a request.
  const doc = parse(text);
  const cache = new Map<string, string>(),
    warnings = new Set<string>(),
    loading = new Set<string>();
  let total = 0,
    references = 0;
  function warn(value: string) {
    if (warnings.size < 12) warnings.add(value);
  }
  async function asset(
    base: string,
    ref: string,
    kind: "css" | "script" | "asset",
  ): Promise<string> {
    signal.throwIfAborted();
    const url = ref.trim();
    if (url.startsWith("#") || (kind === "asset" && allowedData.test(url)))
      return url;
    const file = relativeWorkspacePath(base, url);
    if (!file) {
      if (url) warn("已跳过外部或超出工作区的资源");
      return denied;
    }
    const ext = file.split(".").pop()?.toLowerCase() || "",
      mime = types[ext];
    if (
      !mime ||
      (kind === "css"
        ? ext !== "css"
        : kind === "script"
          ? mime !== "text/javascript"
          : /^(text\/)/.test(mime))
    ) {
      warn("不支持的资源：" + file);
      return denied;
    }
    const fragment = url.indexOf("#");
    const hash = fragment < 0 ? "" : url.slice(fragment);
    if (loading.has(file) || loading.size >= 8) {
      warn("样式引用循环或层级过深：" + file);
      return denied;
    }
    let encoded = cache.get(file);
    if (encoded === undefined) {
      if (cache.size + loading.size >= 64 || total >= 24 * MiB) {
        warn("已达到本页资源预览上限");
        return denied;
      }
      loading.add(file);
      try {
        const bytes = await read(
          file,
          Math.min(6 * MiB, 24 * MiB - total),
          signal,
        );
        signal.throwIfAborted();
        total += bytes.length;
        encoded =
          kind === "css"
            ? dataURL(
                mime,
                new TextEncoder().encode(
                  await css(new TextDecoder().decode(bytes), file),
                ),
              )
            : dataURL(mime, bytes);
      } catch (e) {
        signal.throwIfAborted();
        warn("无法预览资源：" + file);
        encoded = denied;
      } finally {
        loading.delete(file);
      }
      cache.set(file, encoded);
    }
    references += encoded.length;
    if (references > 48 * MiB)
      throw new Error("页面引用的资源过多，超出 HTML 预览大小限制");
    return encoded + hash;
  }
  async function cssValue(raw: string, base: string, imported = false) {
    const parsed = valueParser(raw);
    if (imported) {
      const first = parsed.nodes.find(
        (n) => n.type !== "space" && n.type !== "comment",
      );
      if (first?.type === "string")
        first.value = await asset(base, first.value, "css");
    }
    const urls: valueParser.FunctionNode[] = [];
    parsed.walk((n) => {
      if (n.type === "function" && n.value.toLowerCase() === "url") {
        urls.push(n);
        return false;
      }
    });
    for (const fn of urls) {
      const first = fn.nodes.find(
        (n) => n.type !== "space" && n.type !== "comment",
      );
      if (first && (first.type === "word" || first.type === "string"))
        first.value = await asset(
          base,
          first.value,
          imported ? "css" : "asset",
        );
    }
    return parsed.toString();
  }
  async function css(raw: string, base: string) {
    let root;
    try {
      root = postcss.parse(raw, { from: undefined });
    } catch {
      warn("有一段样式无法解析");
      return "";
    }
    const rules: (postcss.Declaration | postcss.AtRule)[] = [];
    root.walk((n) => {
      if (
        n.type === "decl" ||
        (n.type === "atrule" && n.name.toLowerCase() === "import")
      )
        rules.push(n);
    });
    for (const n of rules) {
      if (n.type === "decl") n.value = await cssValue(n.value, base);
      else n.params = await cssValue(n.params, base, true);
    }
    return root.toString();
  }
  async function srcset(raw: string) {
    // The URL token may contain commas (notably inside data: URLs). A
    // trailing comma ends a descriptorless candidate in the HTML grammar.
    const out: string[] = [];
    const tokens = /[^\t\n\f\r ,][^\t\n\f\r ]*/gy;
    let i = 0;
    while (i < raw.length) {
      while (i < raw.length && /[\t\n\f\r ,]/.test(raw[i])) i++;
      tokens.lastIndex = i;
      const token = tokens.exec(raw);
      if (!token) break;
      i = tokens.lastIndex;
      const ref = token[0].replace(/,+$/, "");
      let descriptor = "";
      if (ref === token[0]) {
        const end = raw.indexOf(",", i);
        const stop = end < 0 ? raw.length : end;
        descriptor = raw.slice(i, stop).trim();
        i = stop + 1;
      }
      const url = await asset(path, ref, "asset");
      if (url !== denied) out.push(descriptor ? url + " " + descriptor : url);
    }
    return out.join(", ");
  }
  const stack: Tree.Node[] = [doc];
  while (stack.length) {
    signal.throwIfAborted();
    const node = stack.pop()!;
    if ("tagName" in node) {
      const tag = node.tagName;
      const attr = (name: string) => node.attrs.find((a) => a.name === name);
      const rel = (attr("rel")?.value || "").toLowerCase().split(/\s+/);
      if (
        ["iframe", "frame", "object", "embed", "base"].includes(tag) ||
        (tag === "meta" && attr("http-equiv")) ||
        (tag === "link" && !rel.includes("stylesheet") && !rel.includes("icon"))
      ) {
        const parent = node.parentNode;
        if (parent && "childNodes" in parent) {
          const i = parent.childNodes.indexOf(node);
          if (i >= 0) parent.childNodes.splice(i, 1);
        }
        continue;
      }
      if (tag === "style")
        for (const child of node.childNodes)
          if (child.nodeName === "#text" && "value" in child)
            child.value = await css(child.value, path);
      for (const a of node.attrs) {
        if (a.name === "style") a.value = await css(a.value, path);
        else if (a.name === "srcset" && (tag === "img" || tag === "source"))
          a.value = await srcset(a.value);
        else if (a.name === "src" || a.name === "poster")
          a.value = await asset(
            path,
            a.value,
            tag === "script" ? "script" : "asset",
          );
        else if (a.name === "href" && tag === "link")
          a.value = await asset(
            path,
            a.value,
            rel.includes("stylesheet") ? "css" : "asset",
          );
        else if (a.name === "href" && !a.value.startsWith("#"))
          a.value =
            tag === "use" || tag === "image"
              ? await asset(path, a.value, "asset")
              : "#";
      }
      // Rewritten stylesheet bytes no longer match the author's integrity hash.
      if (tag === "link" && rel.includes("stylesheet"))
        node.attrs = node.attrs.filter((a) => a.name !== "integrity");
      if (tag === "template" && "content" in node)
        stack.push((node as Tree.Template).content);
    }
    if ("childNodes" in node)
      for (let i = node.childNodes.length - 1; i >= 0; i--)
        stack.push(node.childNodes[i]);
  }
  return { html: serialize(doc), warnings: [...warnings] };
}
