import { test, expect, type Page } from "@playwright/test";
import { readFileSync } from "node:fs";
const url = process.env.WORKDECK_TEST_URL || "",
  nodeName = process.env.WORKDECK_TEST_NODE_NAME;
test.skip(
  !nodeName || !/^http:\/\/127\.0\.0\.1:\d+$/.test(url),
  "requires a dedicated local test node",
);
const thread = "11111111-1111-4111-8111-111111111111";
function navigation(page: Page) {
  const frames: string[] = [];
  page.on("websocket", (ws) =>
    ws.on("framesent", (f) => {
      if (typeof f.payload !== "string") return;
      try {
        const msg = JSON.parse(f.payload);
        if (msg.type?.startsWith("codex-")) frames.push(msg.type);
      } catch {}
    }),
  );
  return frames;
}
test("提问列表仅取索引，跳转使用当前终端，拒绝未绑定线程和只读操作", async ({
  page,
  context,
}) => {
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
    headers = { "X-Workdeck-CSRF": csrf, Origin: url };
  const state = await (await page.request.get("/api/state")).json(),
    node = state.nodes.find(
      (n: { name: string; online: boolean }) => n.name === nodeName && n.online,
    );
  const created = await page.request.post("/api/terminals", {
    headers,
    data: {
      node_id: node.id,
      cwd: process.env.WORKDECK_FILE_TEST_ROOT,
      name: "对话定位测试 " + Date.now(),
    },
  });
  expect(created.ok()).toBe(true);
  const terminal = await created.json();
  const calls: {
    thread?: string;
    turn?: string;
    cursor?: string;
    search?: string;
  }[] = [];
  const controllerFrames = navigation(page);
  try {
    await context.route("**/api/state", async (r) =>
      r.fulfill({
        json: {
          nodes: [
            {
              ...node,
              capabilities: [
                ...(node.capabilities || []),
                "codex-conversation-v1",
                "codex-native-jump-v1",
              ],
            },
          ],
          terminals: [{ ...terminal, kind: "codex" }],
        },
      }),
    );
    await context.route("**/api/events", (r) =>
      r.fulfill({ contentType: "text/event-stream", body: ": test\n\n" }),
    );
    await context.route("**/api/terminals/*/conversation", async (r) => {
      const q = r.request().postDataJSON();
      calls.push(q);
      expect(r.request().method()).toBe("POST");
      expect(new URL(r.request().url()).search).toBe("");
      expect(q.turn).toBeUndefined();
      if (q.search && !q.cursor)
        return r.fulfill({ json: { thread, cursor: "earlier" } });
      const old = Boolean(q.cursor);
      return r.fulfill({
        json: {
          thread,
          cursor: old ? "" : "earlier",
          turns: [
            {
              id: old ? "old" : "new",
              prompt: old ? "第一次规划" : "当前进展",
              started: 1720000000,
            },
          ],
        },
      });
    });
    const open = async (p: Page) => {
      await p.goto("/?transport=relay&terminal=" + terminal.id);
      await expect(
        p.getByRole("button", { name: "对话定位", exact: true }),
      ).toBeVisible();
    };
    await open(page);
    await expect(page.locator(".terminal-state")).toHaveText("控制中");
    expect(calls).toHaveLength(0);
    await page
      .locator(".terminal-mount")
      .evaluate((e) => e.setAttribute("data-connection-test", "original"));
    await page.getByRole("button", { name: "对话定位", exact: true }).click();
    const picker = page.getByRole("dialog", { name: "定位到 Codex 原文" });
    await expect(picker.getByText("当前进展")).toBeVisible();
    await picker.getByRole("button", { name: "加载更早的提问" }).click();
    await expect(picker.getByText("第一次规划")).toBeVisible();
    await picker.getByRole("textbox", { name: "搜索提问" }).fill("规划");
    await expect
      .poll(() =>
        calls.some((q) => q.search === "规划" && q.cursor === "earlier"),
      )
      .toBe(true);
    expect(controllerFrames).toEqual([]);
    await picker
      .getByRole("button", { name: "跳转到原文：第一次规划" })
      .click();
    await expect(picker.getByRole("alert")).toContainText("对话标识");
    expect(controllerFrames).toEqual(["codex-jump"]);
    await expect(page.locator(".terminal-mount")).toBeVisible();

    const viewer = await context.newPage(),
      viewerFrames = navigation(viewer);
    await open(viewer);
    await expect(viewer.locator(".terminal-state")).toHaveText("只读连接");
    await viewer.getByRole("button", { name: "对话定位", exact: true }).click();
    await expect(
      viewer.getByRole("button", { name: "跳转到原文：当前进展" }),
    ).toBeDisabled();
    await expect(viewer.getByText(/接管终端后可以跳转/)).toBeVisible();
    await expect(viewer.getByRole("button", { name: "原生查找" })).toHaveCount(
      0,
    );
    await viewer.getByRole("button", { name: "回到底部", exact: true }).click();
    await expect(
      viewer.getByRole("dialog", { name: "定位到 Codex 原文" }),
    ).toHaveCount(0);
    expect(viewerFrames).toEqual([]);
    await viewer.close();
    await page.getByRole("button", { name: "回到底部", exact: true }).click();
    await expect(picker).toHaveCount(0);
    await expect
      .poll(() => controllerFrames)
      .toEqual(["codex-jump", "codex-latest"]);
    await page.getByRole("button", { name: "对话定位", exact: true }).click();
    await picker.getByRole("button", { name: "原生查找" }).click();
    await expect
      .poll(() => controllerFrames)
      .toEqual(["codex-jump", "codex-latest", "codex-find"]);
    await expect(page.locator(".terminal-mount")).toHaveAttribute(
      "data-connection-test",
      "original",
    );
    expect(
      await page.evaluate(() =>
        JSON.stringify({ ...localStorage, ...sessionStorage }),
      ),
    ).not.toContain("第一次规划");
  } finally {
    await page.request.delete("/api/terminals/" + terminal.id, { headers });
  }
});
