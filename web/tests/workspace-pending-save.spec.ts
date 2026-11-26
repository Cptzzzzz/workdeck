import { test, expect } from "@playwright/test";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { execFileSync } from "node:child_process";
import path from "node:path";
import { reopenWorkspaceSession } from "./helpers/workspace";

const root = process.env.WORKDECK_FILE_TEST_ROOT,
  nodeName = process.env.WORKDECK_TEST_NODE_NAME,
  url = process.env.WORKDECK_TEST_URL || "";
test.skip(
  !root || !nodeName || !/^http:\/\/127\.0\.0\.1:\d+$/.test(url),
  "requires an isolated local node",
);

test("pending saves are reconciled without replay or losing drafts", async ({
  page,
}) => {
  const dir = mkdtempSync(path.join(root!, "pending-save-ui-")),
    file = path.join(dir, "example.txt"),
    name = `pending fixture ${Date.now()}`;
  writeFileSync(file, "original\n");
  let id = "",
    csrf = "";
  try {
    await page.addInitScript(() => {
      const Original = window.WebSocket;
      (window as any).__fileSockets = [];
      class ObservedSocket extends Original {
        constructor(url: string | URL, protocols?: string | string[]) {
          super(url, protocols);
          if (String(url).includes("/api/workspaces/"))
            (window as any).__fileSockets.push(this);
        }
        send(data: string | ArrayBufferLike | Blob | ArrayBufferView) {
          if (
            typeof data === "string" &&
            this.url.includes("/api/workspaces/")
          ) {
            const msg = JSON.parse(data);
            if (
              msg.type === "file.write.commit" &&
              (window as any).__commitFault
            ) {
              const mode = (window as any).__commitFault;
              (window as any).__commitFault = "";
              if (mode === "before") {
                this.close();
                return;
              }
              if (mode === "after") {
                const prior = this.onmessage;
                this.onmessage = (event) => {
                  if (
                    typeof event.data === "string" &&
                    JSON.parse(event.data).request_id === msg.request_id
                  ) {
                    this.close();
                    return;
                  }
                  prior?.call(this, event);
                };
              }
            }
          }
          super.send(data);
        }
      }
      window.WebSocket = ObservedSocket;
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
          (n: any) => n.name === nodeName && n.online,
        );
        if (nodes.length !== 1) throw new Error("isolated node unavailable");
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
    await reopenWorkspaceSession(page, name);
    await page
      .getByRole("treeitem", { name: "example.txt", exact: true })
      .click();
    const editor = page.locator(".monaco-editor textarea.inputarea"),
      screen = page.locator(".monaco-editor .view-lines");
    await expect(editor).toBeAttached();
    await editor.focus();
    await page.keyboard.press("ControlOrMeta+A");
    await page.keyboard.insertText("draft one\n");
    await page.evaluate(() => {
      (window as any).__commitFault = "before";
    });
    await page.getByRole("button", { name: "保存文件", exact: true }).click();
    await expect
      .poll(() => readFileSync(file, "utf8"), { timeout: 30000 })
      .toBe("draft one\n");
    await expect(screen).toContainText("draft one");
    await expect(
      page.getByRole("button", { name: /核对保存状态|取消未完成保存/ }),
    ).toHaveCount(0);
    await page.evaluate(() => {
      (window as any).__commitFault = "after";
    });
    await editor.focus();
    await page.keyboard.press("ControlOrMeta+A");
    await page.keyboard.insertText("draft two\n");
    await page.getByRole("button", { name: "保存文件", exact: true }).click();
    await expect
      .poll(() => readFileSync(file, "utf8"), { timeout: 30000 })
      .toBe("draft two\n");
    await expect(
      page.getByRole("button", { name: /核对保存状态|取消未完成保存/ }),
    ).toHaveCount(0);
    await editor.focus();
    await page.keyboard.press("ControlOrMeta+A");
    await page.keyboard.insertText("draft three\n");
    await expect(screen).toContainText("draft three");
    await expect(page.locator(".workbench-unsaved-dot")).toBeVisible();
    await page.waitForTimeout(800);
    await expect(screen).toContainText("draft three");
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
