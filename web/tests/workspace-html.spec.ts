import { test, expect } from "@playwright/test";
import {
  mkdtempSync,
  mkdirSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import path from "node:path";
import { reopenWorkspaceSession } from "./helpers/workspace";

const root = process.env.WORKDECK_FILE_TEST_ROOT;
const nodeName = process.env.WORKDECK_TEST_NODE_NAME;
test.skip(
  !root ||
    !nodeName ||
    !/^http:\/\/127\.0\.0\.1:\d+$/.test(process.env.WORKDECK_TEST_URL || ""),
  "requires a dedicated local test node",
);

test("工作区 HTML 草稿、嵌套样式和脚本在隔离预览中运行", async ({ page }) => {
  const dir = mkdtempSync(path.join(root!, "html-")),
    name = "HTML 预览 " + Date.now();
  mkdirSync(path.join(dir, "assets"));
  const png =
    "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR4nGP4z8DwHwAFAAH/iZk9HQAAAABJRU5ErkJggg==";
  writeFileSync(
    path.join(dir, "assets", "dot.png"),
    Buffer.from(png, "base64"),
  );
  writeFileSync(
    path.join(dir, "assets", "dot-2x.png"),
    Buffer.from(
      "iVBORw0KGgoAAAANSUhEUgAAAAIAAAACCAIAAAD91JpzAAAAFklEQVR4nGP8z8DAwMDAxMDAwMDAAAANHQEDasKb6QAAAABJRU5ErkJggg==",
      "base64",
    ),
  );
  writeFileSync(
    path.join(dir, "assets", "colors.css"),
    "h1 { color: rgb(16, 90, 23); }",
  );
  writeFileSync(
    path.join(dir, "assets", "theme.css"),
    "@import './colors.css'; h1 { background-image: url(dot.png); }",
  );
  writeFileSync(
    path.join(dir, "assets", "local.js"),
    "document.querySelector('button').onclick=()=>document.querySelector('output').textContent='交互有效';",
  );
  const source =
    '<!doctype html><meta charset="utf-8"><link rel="stylesheet" href="assets/theme.css"><h1>初始标题</h1><img srcset="assets/dot.png 1x, assets/dot-2x.png 2x"><button>运行</button><output></output><script src="assets/local.js"></script><img src="https://example.invalid/never.png"><img src="../outside.png">';
  writeFileSync(path.join(dir, "index.htm"), source);
  const login = await page.request.post("/api/login", {
    data: {
      username: "admin",
      password: readFileSync(
        process.env.WORKDECK_TEST_PASSWORD_FILE!,
        "utf8",
      ).trim(),
    },
  });
  const { csrf } = await login.json(),
    headers = {
      "X-Workdeck-CSRF": csrf,
      Origin: process.env.WORKDECK_TEST_URL!,
    };
  const nodes = (await (await page.request.get("/api/state")).json()).nodes;
  const node = nodes.find(
    (n: { name: string; online: boolean }) => n.name === nodeName && n.online,
  );
  const created = await page.request.post("/api/terminals", {
    headers,
    data: { node_id: node.id, name, cwd: dir },
  });
  expect(created.ok()).toBeTruthy();
  const { id } = await created.json();
  const leaked: string[] = [];
  let styleReads = 0;
  page.on("websocket", (ws) =>
    ws.on("framesent", (f) => {
      if (typeof f.payload !== "string") return;
      try {
        const cmd = JSON.parse(f.payload);
        if (
          cmd.type === "file.read.open" &&
          cmd.payload?.path === "assets/colors.css"
        )
          styleReads++;
      } catch {}
    }),
  );

  page.on("request", (r) => {
    if (
      r.url().includes("example.invalid") ||
      /^https?:.*\/(?:outside|dot)\.png(?:[?#]|$)/.test(r.url())
    )
      leaked.push(r.url());
  });
  try {
    await page.goto("/?transport=relay");
    await reopenWorkspaceSession(page, name);
    await page
      .getByRole("treeitem", { name: "index.htm", exact: true })
      .click();
    const modes = page.getByRole("group", { name: "HTML 视图" });
    await expect(modes.getByRole("button", { name: "编辑" })).toHaveAttribute(
      "aria-pressed",
      "true",
    );
    await modes.getByRole("button", { name: "预览", exact: true }).click();
    const frame = page.frameLocator('iframe[title="HTML 预览"]');
    const h = frame.getByRole("heading", { name: "初始标题" });
    await expect(h).toBeVisible();
    await expect(h).toHaveCSS("color", "rgb(16, 90, 23)");
    expect(
      await h.evaluate((e) => getComputedStyle(e).backgroundImage),
    ).toContain("data:image/png");
    await expect
      .poll(() =>
        frame
          .locator("img")
          .first()
          .evaluate((el: HTMLImageElement) => el.naturalWidth),
      )
      .toBe(1);
    await frame.getByRole("button", { name: "运行" }).click();
    await expect(frame.locator("output")).toHaveText("交互有效");
    const isolated = await h.evaluate(() => {
      try {
        void parent.document;
        return false;
      } catch {
        return true;
      }
    });
    expect(isolated).toBe(true);
    expect(
      await page.locator('iframe[title="HTML 预览"]').getAttribute("sandbox"),
    ).toBe("allow-scripts");
    const response = await page.request.get("/html-preview-frame.html");
    expect(response.headers()["content-security-policy"]).toContain(
      "connect-src 'none'",
    );
    expect(
      (await page.request.get("/")).headers()["content-security-policy"],
    ).toContain("script-src 'self'");
    await modes.getByRole("button", { name: "并排" }).click();
    await page.locator(".monaco-editor textarea.inputarea").focus();
    await page.keyboard.press("ControlOrMeta+End");
    await page.keyboard.insertText("<h2>草稿更新</h2>");
    await expect(
      frame.getByRole("heading", { name: "草稿更新" }),
    ).toBeVisible();
    expect(readFileSync(path.join(dir, "index.htm"), "utf8")).toBe(source);
    expect(styleReads).toBe(1);
    writeFileSync(
      path.join(dir, "assets", "colors.css"),
      "h1 { color: rgb(12, 34, 56); }",
    );
    await modes.getByRole("button", { name: "刷新 HTML 预览" }).click();
    await expect(h).toHaveCSS("color", "rgb(12, 34, 56)");
    expect(styleReads).toBe(2);
    await modes.getByRole("button", { name: "编辑" }).click();
    await expect(page.locator('iframe[title="HTML 预览"]')).toHaveCount(0);
    expect(leaked).toEqual([]);
  } finally {
    await page.request.delete("/api/terminals/" + id, { headers });
    rmSync(dir, { recursive: true, force: true });
  }
});
