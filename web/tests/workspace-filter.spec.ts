import { test, expect } from "@playwright/test";
import {
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { execFileSync } from "node:child_process";
import path from "node:path";

const root = process.env.WORKDECK_FILE_TEST_ROOT,
  nodeName = process.env.WORKDECK_TEST_NODE_NAME,
  url = process.env.WORKDECK_TEST_URL || "";
test.skip(
  !root || !nodeName || !/^http:\/\/127\.0\.0\.1:\d+$/.test(url),
  "requires an isolated local node",
);
test("directory filtering and incremental rendering preserve the running terminal", async ({
  page,
}) => {
  const dir = mkdtempSync(path.join(root!, "watch-ui-")),
    name = `watch fixture ${Date.now()}`;
  mkdirSync(path.join(dir, "sub"));
  mkdirSync(path.join(dir, "__proto__"));
  writeFileSync(path.join(dir, "__proto__", "safe.txt"), "");
  mkdirSync(path.join(dir, ".config"));
  writeFileSync(path.join(dir, ".config", "settings.json"), "{}");
  writeFileSync(path.join(dir, ".env"), "secret=example");
  for (let i = 0; i < 205; i++)
    writeFileSync(
      path.join(dir, `entry-${String(i).padStart(3, "0")}.txt`),
      "",
    );
  writeFileSync(path.join(dir, "sub", "needle.txt"), "");
  let id = "",
    csrf = "";
  try {
    await page.addInitScript(() => {
      (window as any).__watchPolls = 0;
      (window as any).__watchOpens = 0;
      const original = WebSocket.prototype.send;
      WebSocket.prototype.send = function (data: any) {
        if (typeof data === "string" && this.url.includes("/api/workspaces/")) {
          try {
            const type = JSON.parse(data).type;
            if (type === "watch.poll") (window as any).__watchPolls++;
            if (type === "watch.open") (window as any).__watchOpens++;
          } catch {}
        }
        return original.call(this, data);
      };
    });
    await page.goto("/?transport=relay");
    await page.getByLabel("用户名").fill("admin");
    await page
      .getByLabel("密码", { exact: true })
      .fill(
        readFileSync(process.env.WORKDECK_TEST_PASSWORD_FILE!, "utf8").trim(),
      );
    await page.getByRole("button", { name: "进入工作台" }).click();
    await expect(
      page.getByRole("heading", { name: "你的远程工作台." }),
    ).toBeVisible();
    const fixture = await page.evaluate(
      async ({ nodeName, dir, name }) => {
        const me = await fetch("/api/me").then((r) => r.json()),
          state = await fetch("/api/state").then((r) => r.json());
        const nodes = state.nodes.filter(
          (n: any) =>
            n.name === nodeName &&
            n.online &&
            n.capabilities?.includes("workspace-watch-v1"),
        );
        if (nodes.length !== 1)
          throw new Error("isolated watch-capable node unavailable");
        const r = await fetch("/api/terminals", {
          method: "POST",
          headers: {
            "Content-Type": "application/json",
            "X-Workdeck-CSRF": me.csrf,
          },
          body: JSON.stringify({ node_id: nodes[0].id, name, cwd: dir }),
        });
        if (!r.ok) throw new Error(`fixture ${r.status}`);
        return { terminal: await r.json(), csrf: me.csrf };
      },
      { nodeName, dir, name },
    );
    id = fixture.terminal.id;
    csrf = fixture.csrf;
    const pane = () =>
      execFileSync(
        "tmux",
        [
          "-L",
          `workdeck-${id}`,
          "display-message",
          "-p",
          "-t",
          "main",
          "#{pane_pid}",
        ],
        { encoding: "utf8" },
      ).trim();
    const pid = pane();
    await page.reload();
    await expect(
      page.locator(
        '.sidebar-mode-button:visible, .workbench-management button[aria-label="终端模式"]:visible',
      ),
    ).toBeVisible();
    if (
      await page
        .getByRole("button", { name: "终端模式", exact: true })
        .isVisible()
    )
      await page.getByRole("button", { name: "终端模式", exact: true }).click();
    await page.getByRole("button", { name, exact: true }).click();
    await page.getByRole("button", { name: "工作区模式" }).click();
    const tree = page.getByRole("tree", { name: "工作区文件" });
    await expect(tree).toBeVisible();
    await expect(
      page.getByRole("navigation", { name: "工作区导航" }),
    ).toBeVisible();
    const workdeck = page.getByRole("region", {
      name: "Workdeck 信息与操作",
    });
    await expect(workdeck).toContainText(nodeName!);
    await expect(workdeck).toContainText(name);
    await expect(
      workdeck.getByRole("button", { name: "节点待处理写入" }),
    ).toHaveCount(0);
    await expect(page.getByRole("button", { name: /显示更多/ })).toBeVisible();
    await page.getByRole("button", { name: /显示更多/ }).click();
    await expect(
      page.getByRole("treeitem", { name: "entry-204.txt", exact: true }),
    ).toBeVisible();
    const subFolder = page.getByRole("treeitem", {
      name: "sub",
      exact: true,
    });
    await subFolder.focus();
    await page.keyboard.press("ArrowRight");
    await expect(subFolder).toHaveAttribute("aria-expanded", "true");
    await page.keyboard.press("ArrowRight");
    await expect(
      page.getByRole("treeitem", { name: "needle.txt", exact: true }),
    ).toBeFocused();
    await page.keyboard.press("ArrowLeft");
    await expect(subFolder).toBeFocused();
    await page.keyboard.press("ArrowLeft");
    await expect(subFolder).toHaveAttribute("aria-expanded", "false");
    await page.locator(".workbench-root").click();
    const input = page.getByRole("textbox", { name: /筛选目录/ });
    await input.fill("entry-204");
    await page.getByRole("button", { name: "筛选文件", exact: true }).click();
    await expect(
      page.getByRole("treeitem", { name: "entry-204.txt", exact: true }),
    ).toBeVisible();
    await expect(
      page.getByRole("treeitem", { name: "entry-000.txt", exact: true }),
    ).toHaveCount(0);
    await page.getByRole("button", { name: "刷新文件树" }).click();
    await expect(
      page.getByRole("treeitem", { name: "entry-000.txt", exact: true }),
    ).toHaveCount(0);
    await page.getByRole("button", { name: "清除筛选" }).click();
    await page.getByRole("treeitem", { name: "sub", exact: true }).click();
    await expect(subFolder).toHaveAttribute("aria-expanded", "true");
    const nestedFile = page.getByRole("treeitem", {
      name: "needle.txt",
      exact: true,
    });
    await nestedFile.click();
    await expect(nestedFile).toHaveAttribute("aria-selected", "true");
    await expect(subFolder).toHaveAttribute("aria-expanded", "true");
    await input.fill("needle");
    await page.getByRole("button", { name: "筛选文件", exact: true }).click();
    await expect(
      page.getByRole("treeitem", { name: "needle.txt", exact: true }),
    ).toBeVisible();
    writeFileSync(path.join(dir, "sub", "needle-new.txt"), "new");
    await expect(
      page.getByRole("treeitem", { name: "needle-new.txt", exact: true }),
    ).toBeVisible({ timeout: 8000 });
    writeFileSync(path.join(dir, "sub", "other.txt"), "new");
    await page.getByRole("button", { name: "刷新文件树" }).click();
    await expect(
      page.getByRole("treeitem", { name: "other.txt", exact: true }),
    ).toHaveCount(0);
    await page
      .getByRole("treeitem", { name: "__proto__", exact: true })
      .click();
    await input.fill("safe");
    await page.getByRole("button", { name: "筛选文件", exact: true }).click();
    await expect(
      page.getByRole("treeitem", { name: "safe.txt", exact: true }),
    ).toBeVisible();
    const hidden = page.getByRole("button", { name: "显示隐藏文件和目录" });
    await expect(
      page.getByRole("treeitem", { name: ".env", exact: true }),
    ).toHaveCount(0);
    await hidden.click();
    await expect(
      page.getByRole("treeitem", { name: ".env", exact: true }),
    ).toBeVisible();
    await page.locator(".workbench-root").click();
    await input.fill(".env");
    await page.getByRole("button", { name: "筛选文件", exact: true }).click();
    await expect(
      page.getByRole("treeitem", { name: ".env", exact: true }),
    ).toBeVisible();
    await expect(
      page.getByRole("treeitem", { name: ".config", exact: true }),
    ).toHaveCount(0);
    await page.getByRole("button", { name: "清除筛选" }).click();
    await page.getByRole("treeitem", { name: ".config", exact: true }).click();
    await expect(
      page.getByRole("treeitem", { name: "settings.json", exact: true }),
    ).toBeVisible();
    await page.getByRole("button", { name: "刷新文件树" }).click();
    await expect(
      page.getByRole("treeitem", { name: ".env", exact: true }),
    ).toBeVisible();
    await hidden.click();
    await expect(
      page.getByRole("treeitem", { name: ".env", exact: true }),
    ).toHaveCount(0);
    await expect(
      page.getByRole("textbox", { name: "筛选目录 ." }),
    ).toBeVisible();
    await hidden.click();
    await expect(
      page.getByRole("treeitem", { name: ".env", exact: true }),
    ).toBeVisible();
    await page.reload();
    await expect(
      page.locator(
        '.sidebar-mode-button:visible, .workbench-management button[aria-label="终端模式"]:visible',
      ),
    ).toBeVisible();
    if (
      await page
        .getByRole("button", { name: "终端模式", exact: true })
        .isVisible()
    )
      await page.getByRole("button", { name: "终端模式", exact: true }).click();
    await page.getByRole("button", { name, exact: true }).click();
    await page.getByRole("button", { name: "工作区模式" }).click();
    await expect(hidden).toHaveAttribute("aria-pressed", "true");
    await expect(
      page.getByRole("treeitem", { name: ".env", exact: true }),
    ).toBeVisible();
    expect(pane()).toBe(pid);
  } finally {
    if (id && csrf)
      await page.request
        .delete(`/api/terminals/${id}`, {
          headers: { "X-Workdeck-CSRF": csrf },
        })
        .catch(() => {});
    rmSync(dir, { recursive: true, force: true });
  }
});
