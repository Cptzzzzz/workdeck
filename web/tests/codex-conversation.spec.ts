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
test("按轮次搜索和返回实时终端保留连接，只读设备可以独立浏览", async ({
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
      if (q.turn) {
        expect(q.thread).toBe(thread);
        return r.fulfill({
          json: {
            thread,
            items: [
              {
                role: "user",
                text: q.turn === "old" ? "第一次规划" : "当前进展",
              },
              {
                role: "assistant",
                text: q.turn === "old" ? "旧轮的回复" : "刚完成的回复",
              },
            ],
          },
        });
      }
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
    const reader = page.getByRole("region", { name: "Codex 对话定位" });
    await expect(reader.getByText("刚完成的回复")).toBeVisible();
    await reader.getByRole("button", { name: "加载更早的提问" }).click();
    await reader.getByRole("button", { name: /第一次规划/ }).click();
    await expect(reader.getByText("旧轮的回复")).toBeVisible();
    await reader.getByRole("button", { name: "下一轮（更新）" }).click();
    await expect(reader.getByText("刚完成的回复")).toBeVisible();
    await reader.getByRole("textbox", { name: "搜索提问" }).fill("规划");
    await expect(reader.getByText("旧轮的回复")).toBeVisible();
    expect(
      calls.some((q) => q.search === "规划" && q.cursor === "earlier"),
    ).toBe(true);
    expect(controllerFrames).toEqual([]);
    const viewer = await context.newPage(),
      viewerFrames = navigation(viewer);
    await open(viewer);
    await expect(viewer.locator(".terminal-state")).toHaveText("只读连接");
    await viewer.getByRole("button", { name: "对话定位", exact: true }).click();
    await expect(viewer.getByText("刚完成的回复")).toBeVisible();
    await expect(
      viewer.getByRole("button", { name: "在终端原文中查找" }),
    ).toHaveCount(0);
    await viewer.getByRole("button", { name: "回到底部", exact: true }).click();
    await expect(
      viewer.getByRole("region", { name: "Codex 对话定位" }),
    ).toHaveCount(0);
    expect(viewerFrames).toEqual([]);
    await viewer.close();
    await page.getByRole("button", { name: "回到底部", exact: true }).click();
    await expect(reader).toHaveCount(0);
    await expect.poll(() => controllerFrames).toEqual(["codex-latest"]);
    await page.getByRole("button", { name: "对话定位", exact: true }).click();
    await reader.getByRole("button", { name: "在终端原文中查找" }).click();
    await expect
      .poll(() => controllerFrames)
      .toEqual(["codex-latest", "codex-find"]);
    await expect(page.locator(".terminal-mount")).toHaveAttribute(
      "data-connection-test",
      "original",
    );
    expect(
      await page.evaluate(() =>
        JSON.stringify({ ...localStorage, ...sessionStorage }),
      ),
    ).not.toContain("旧轮的回复");
  } finally {
    await page.request.delete("/api/terminals/" + terminal.id, { headers });
  }
});
