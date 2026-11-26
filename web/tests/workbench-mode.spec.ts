import { test, expect } from "@playwright/test";
import { readFileSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { execFileSync } from "node:child_process";
import { build } from "esbuild";
import path from "node:path";
import os from "node:os";
const root = process.env.WORKDECK_FILE_TEST_ROOT,
  nodeName = process.env.WORKDECK_TEST_NODE_NAME,
  testURL = process.env.WORKDECK_TEST_URL || "";
test.skip(
  !root || !nodeName || !/^http:\/\/127\.0\.0\.1:\d+$/.test(testURL),
  "requires a dedicated local test node",
);
test("modes share the terminal and the workspace edits and saves files", async ({
  page,
}) => {
  const dir = mkdtempSync(path.join(root!, "workbench-ui-"));
  const bundleDir = mkdtempSync(
    path.join(os.tmpdir(), "workdeck-transfer-ui-"),
  );
  writeFileSync(path.join(dir, "example.txt"), "original text\n");
  let id = "",
    csrf = "";
  const errors: string[] = [];
  page.on("pageerror", (error) => errors.push(error.message));
  const name = `workbench fixture ${Date.now()}`;
  try {
    const bundle = path.join(bundleDir, "client.js");
    await build({
      entryPoints: [path.resolve("tests/fixtures/file-client-harness.ts")],
      bundle: true,
      format: "iife",
      platform: "browser",
      outfile: bundle,
    });
    await page.route("**/__transfer-ui-harness.js", (route) =>
      route.fulfill({ path: bundle, contentType: "text/javascript" }),
    );
    await page.addInitScript(() => {
      (window as any).__download = [];
      (window as any).__terminalResizes = [];
      const send = WebSocket.prototype.send;
      WebSocket.prototype.send = function (data) {
        if (this.url.includes("/api/terminals/") && typeof data === "string") {
          try {
            const message = JSON.parse(data);
            if (message.type === "resize")
              (window as any).__terminalResizes.push({
                ...message,
                time: performance.now(),
              });
          } catch {}
        }
        return send.call(this, data);
      };
      (window as any).showSaveFilePicker = async () => ({
        createWritable: async () => ({
          write: async (chunk: Uint8Array) =>
            (window as any).__download.push(...chunk),
          close: async () => {},
          abort: async () => {},
        }),
      });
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
      async ({ name, dir, nodeName }) => {
        const me = await fetch("/api/me").then((r) => r.json()),
          state = await fetch("/api/state").then((r) => r.json());
        const nodes = state.nodes.filter(
          (n: any) => n.name === nodeName && n.online,
        );
        if (nodes.length !== 1) throw new Error("fixture node unavailable");
        const response = await fetch("/api/terminals", {
          method: "POST",
          headers: {
            "Content-Type": "application/json",
            "X-Workdeck-CSRF": me.csrf,
          },
          body: JSON.stringify({ node_id: nodes[0].id, name, cwd: dir }),
        });
        if (!response.ok) throw new Error(`create ${response.status}`);
        return { terminal: await response.json(), csrf: me.csrf };
      },
      { name, dir, nodeName },
    );
    id = fixture.terminal.id;
    csrf = fixture.csrf;
    expect(fixture.terminal.state).toBe("running");
    const pid = execFileSync(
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
    await expect(page.locator(".terminal-state")).toContainText("控制中");
    await page
      .locator(".terminal-mount")
      .evaluate((e) => e.setAttribute("data-fixture-stable", "yes"));
    await page.getByRole("button", { name: "工作区模式" }).click();
    await expect(page.locator(".topbar")).toBeHidden();
    await expect(page.locator(".tab-strip")).toHaveCount(0);
    const tabsBox = await page.locator(".workbench-tabs").boundingBox();
    expect(tabsBox?.y).toBe(0);
    await expect(
      page.getByRole("treeitem", { name: "example.txt", exact: true }),
    ).toBeVisible();
    await expect(
      page.getByRole("button", { name: "重命名 example.txt" }),
    ).toHaveCount(0);
    await page
      .getByRole("treeitem", { name: "example.txt", exact: true })
      .click({ button: "right" });
    await expect(
      page.getByRole("menuitem", { name: "打开 example.txt" }),
    ).toBeVisible();
    await expect(
      page.getByRole("menuitem", { name: "重命名 example.txt" }),
    ).toBeVisible();
    await expect(
      page.getByRole("menuitem", { name: "下载 example.txt" }),
    ).toBeVisible();
    await expect(
      page.getByRole("menuitem", { name: "删除 example.txt" }),
    ).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(
      page.getByRole("menu", { name: "example.txt 的操作" }),
    ).toBeHidden();
    await page
      .locator('[data-tree-path="example.txt"] .file-tree-row')
      .dragTo(page.locator(".workbench-editor"));
    await expect(
      page
        .locator(".workbench-tabs .workbench-tab")
        .filter({ hasText: "example.txt" }),
    ).toBeVisible();
    const network = page.locator(".terminal-statusbar .terminal-network");
    await expect(network).toBeVisible();
    const sizeBeforeDetails = await page
      .locator(".terminal-screen")
      .boundingBox();
    await network.locator("summary").first().click();
    await expect(network.getByLabel("WebSocket 中转指标")).toBeVisible();
    await expect(network.getByLabel("WebRTC 直连指标")).toBeVisible();
    const sizeWithDetails = await page
      .locator(".terminal-screen")
      .boundingBox();
    expect(sizeWithDetails?.height).toBe(sizeBeforeDetails?.height);
    await page.keyboard.press("Escape");
    await expect(network.locator(".network-details")).toBeHidden();
    await page.evaluate(() => {
      const original = Blob.prototype.arrayBuffer;
      (window as any).workbenchOriginalArrayBuffer = original;
      Blob.prototype.arrayBuffer = async function () {
        await new Promise((resolve) => setTimeout(resolve, 100));
        return original.call(this);
      };
    });
    const cancelChooser = page.waitForEvent("filechooser");
    await page.getByRole("button", { name: "上传文件到所选目录" }).click();
    await (
      await cancelChooser
    ).setFiles({
      name: "cancel-in-ui.bin",
      mimeType: "application/octet-stream",
      buffer: Buffer.alloc(2 * 1024 * 1024),
    });
    await page.getByRole("button", { name: "取消传输" }).click();
    await expect(page.getByRole("button", { name: "取消传输" })).toBeHidden();
    expect(() => readFileSync(path.join(dir, "cancel-in-ui.bin"))).toThrow();
    await page.evaluate(() => {
      Blob.prototype.arrayBuffer = (window as any).workbenchOriginalArrayBuffer;
    });
    const chooserPromise = page.waitForEvent("filechooser");
    await page.getByRole("button", { name: "上传文件到所选目录" }).click();
    await (
      await chooserPromise
    ).setFiles({
      name: "uploaded.txt",
      mimeType: "text/plain",
      buffer: Buffer.from("upload from browser\n"),
    });
    await expect
      .poll(() => {
        try {
          return readFileSync(path.join(dir, "uploaded.txt"), "utf8");
        } catch {
          return "";
        }
      })
      .toBe("upload from browser\n");
    await expect(
      page.getByRole("treeitem", { name: "uploaded.txt", exact: true }),
    ).toBeVisible();
    await page
      .getByRole("treeitem", { name: "uploaded.txt", exact: true })
      .click({ button: "right" });
    await page.getByRole("menuitem", { name: "下载 uploaded.txt" }).click();
    await expect
      .poll(() =>
        page.evaluate(() =>
          new TextDecoder().decode(new Uint8Array((window as any).__download)),
        ),
      )
      .toBe("upload from browser\n");
    await page.addScriptTag({ url: "/__transfer-ui-harness.js" });
    await page.evaluate(
      async ({ id, csrf, nodeID }) => {
        const h = (window as any).workdeckFileTest;
        h.setCSRF(csrf);
        const view = await fetch(`/api/terminals/${id}/workspace`).then((r) =>
          r.json(),
        );
        const w = view.workspace,
          client = await h.FileClient.connect(w);
        const completeFile = new File(["completed"], "complete.bin");
        const completed = await client.prepareUpload(
          "complete.bin",
          completeFile,
        );
        await client.upload(completed, completeFile);
        const pendingFile = new File([new Uint8Array(131072)], "pending.bin");
        const pending = await client.prepareUpload("pending.bin", pendingFile);
        const abort = new AbortController();
        try {
          await client.upload(pending, pendingFile, {
            signal: abort.signal,
            onProgress: (done: number) => {
              if (done >= 32768) abort.abort();
            },
          });
        } catch (e) {
          if ((e as Error).name !== "AbortError") throw e;
        }
        for (const tx of [completed, pending])
          await h.drafts.recordCreateIntent({
            account: "admin",
            nodeID,
            workspaceID: w.id,
            rootRevision: w.root_revision,
            opID: tx.opID,
            kind: "upload",
            path: tx.spec.path,
            createdAt: Date.now(),
            size: tx.spec.size,
            sha256: tx.spec.sha256,
            sourceName: tx.sourceName,
          });
        client.close();
      },
      { id, csrf, nodeID: fixture.terminal.node_id },
    );
    await page.getByRole("button", { name: "终端模式" }).click();
    await page.getByRole("button", { name: "工作区模式" }).click();
    const completedRow = page
      .locator(".workbench-intents > div")
      .filter({ hasText: "complete.bin" });
    await expect(completedRow).toBeVisible();
    await completedRow.getByRole("button", { name: "核对状态" }).click();
    await expect(completedRow).toBeHidden();
    const pendingRow = page
      .locator(".workbench-intents > div")
      .filter({ hasText: "pending.bin" });
    await pendingRow.getByRole("button", { name: "取消上传" }).click();
    await expect(pendingRow).toBeHidden();
    expect(() => readFileSync(path.join(dir, "pending.bin"))).toThrow();
    writeFileSync(path.join(dir, "added-after-open.txt"), "new\n");
    await page.getByRole("button", { name: "刷新文件树" }).click();
    await expect(
      page.getByRole("treeitem", { name: "added-after-open.txt", exact: true }),
    ).toBeVisible();
    await page
      .getByRole("treeitem", { name: "example.txt", exact: true })
      .click();
    await expect(page.locator(".monaco-editor")).toBeVisible();
    const editor = page.locator(".monaco-editor textarea.inputarea");
    await editor.focus();
    await page.keyboard.press("ControlOrMeta+A");
    await page.keyboard.insertText("saved from workspace\n");
    await page.getByRole("button", { name: "保存文件", exact: true }).click();
    await expect
      .poll(() => readFileSync(path.join(dir, "example.txt"), "utf8"))
      .toBe("saved from workspace\n");
    await editor.focus();
    await page.keyboard.press("ControlOrMeta+A");
    await page.keyboard.insertText("unsaved while switching\n");
    await page.getByRole("button", { name: "终端模式" }).click();
    await expect(
      page.locator('.terminal-mount[data-fixture-stable="yes"]'),
    ).toBeVisible();
    await page.getByRole("button", { name: "工作区模式" }).click();
    await page
      .getByRole("treeitem", { name: "example.txt", exact: true })
      .last()
      .click();
    await expect(page.locator(".monaco-editor")).toContainText(
      "unsaved while switching",
    );
    await page.getByRole("button", { name: "隐藏文件树" }).click();
    await expect(page.locator(".workbench-sidebar")).toBeHidden();
    await expect(
      page.getByRole("button", { name: "显示文件树" }),
    ).toBeVisible();
    await page.getByRole("button", { name: "显示文件树" }).click();
    await expect(page.locator(".workbench-sidebar")).toBeVisible();
    await page.getByRole("button", { name: "最大化终端" }).click();
    await expect(page.locator(".workbench-editor-toolbar")).toBeHidden();
    await expect(
      page.getByRole("button", { name: "恢复终端和编辑区分栏" }),
    ).toBeVisible();
    await expect(
      page.locator('.terminal-mount[data-fixture-stable="yes"]'),
    ).toBeVisible();
    await page.waitForTimeout(300);
    const paneSize = () =>
      execFileSync(
        "tmux",
        [
          "-L",
          `workdeck-${id}`,
          "display-message",
          "-p",
          "-t",
          "main",
          "#{pane_width}x#{pane_height}",
        ],
        { encoding: "utf8" },
      ).trim();
    const terminalSizeBeforeHide = paneSize();
    await page.evaluate(() => ((window as any).__terminalResizes = []));
    await page.getByRole("button", { name: "最大化编辑区" }).click();
    await expect(page.locator(".workbench-editor")).toBeVisible();
    await expect(
      page.locator('.terminal-mount[data-fixture-stable="yes"]'),
    ).toBeHidden();
    await expect(page.locator(".monaco-editor")).toContainText(
      "unsaved while switching",
    );
    await page.waitForTimeout(300);
    expect(paneSize()).toBe(terminalSizeBeforeHide);
    expect(
      await page.evaluate(() => (window as any).__terminalResizes),
    ).toEqual([]);
    await page.getByRole("button", { name: "恢复默认布局" }).click();
    await expect(
      page.getByRole("button", { name: "恢复默认布局" }),
    ).toBeFocused();
    await expect(page.locator(".workbench-editor")).toBeVisible();
    await expect(
      page.locator('.terminal-mount[data-fixture-stable="yes"]'),
    ).toBeVisible();
    await page.setViewportSize({ width: 1024, height: 900 });
    const layoutButtons = page.locator(".workbench-layout-actions");
    await expect(layoutButtons).toBeVisible();
    await expect
      .poll(() =>
        layoutButtons.evaluate((element) => {
          const rect = element.getBoundingClientRect();
          return rect.left >= 0 && rect.right <= innerWidth;
        }),
      )
      .toBe(true);
    await page.setViewportSize({ width: 1440, height: 1000 });
    const grip = page.getByRole("separator", { name: "调整文件树宽度" });
    const before = await grip.boundingBox();
    if (!before) throw new Error("missing sidebar handle");
    await page.evaluate(() => ((window as any).__terminalResizes = []));
    await page.mouse.move(before.x + 3, before.y + 120);
    await page.mouse.down();
    for (let step = 1; step <= 15; step++) {
      await page.mouse.move(before.x + 3 + (80 * step) / 15, before.y + 120);
      await page.waitForTimeout(25);
    }
    await page.mouse.up();
    await page.waitForTimeout(150);
    const dragResizes = await page.evaluate(
      () =>
        (window as any).__terminalResizes as {
          cols: number;
          rows: number;
          time: number;
        }[],
    );
    expect(dragResizes.length).toBeGreaterThan(0);
    const dragDuration = dragResizes.at(-1)!.time - dragResizes[0].time;
    // The browser may take longer to dispatch the drag under load. Allow one
    // initial and one forced final update in addition to the 100 ms throttle.
    expect(dragResizes.length).toBeLessThanOrEqual(
      Math.ceil(dragDuration / 100) + 3,
    );
    expect(dragResizes.every((size) => size.cols > 0 && size.rows > 0)).toBe(
      true,
    );
    await expect
      .poll(async () => (await grip.boundingBox())?.x)
      .toBeGreaterThan(before.x + 60);
    const widthBeforeKeyboard = Number(
      await grip.getAttribute("aria-valuenow"),
    );
    await grip.focus();
    await page.keyboard.press("ArrowLeft");
    await expect(grip).toHaveAttribute(
      "aria-valuenow",
      String(widthBeforeKeyboard - 10),
    );
    const heightGrip = page.getByRole("separator", {
      name: "调整编辑器和终端高度",
    });
    const vertical = await heightGrip.boundingBox();
    if (!vertical) throw new Error("missing height handle");
    await page.mouse.move(vertical.x + 100, vertical.y + 3);
    await page.mouse.down();
    await page.mouse.move(vertical.x + 100, vertical.y - 70, { steps: 5 });
    await page.mouse.up();
    await expect
      .poll(async () => (await heightGrip.boundingBox())?.y)
      .toBeLessThan(vertical.y - 40);
    const heightBeforeKeyboard = Number(
      await heightGrip.getAttribute("aria-valuenow"),
    );
    await heightGrip.focus();
    await page.keyboard.press("ArrowDown");
    await expect(heightGrip).toHaveAttribute(
      "aria-valuenow",
      String(heightBeforeKeyboard + 2),
    );
    await expect
      .poll(() =>
        page
          .locator(".terminal-workspace:not(.hidden) .terminal-screen")
          .evaluate((element) => {
            const clip = element.getBoundingClientRect();
            const grid = element
              .querySelector(".xterm-screen")!
              .getBoundingClientRect();
            const last = element
              .querySelector(".xterm-rows")!
              .lastElementChild!.getBoundingClientRect();
            const footer = document
              .querySelector(
                ".terminal-workspace:not(.hidden) .terminal-statusbar",
              )!
              .getBoundingClientRect();
            return (
              grid.right <= clip.right + 0.5 && last.bottom <= footer.top + 0.5
            );
          }),
      )
      .toBe(true);
    await page.screenshot({ path: "../test-results/workbench-mode.png" });
    await page.waitForTimeout(800); // let the draft transaction complete
    await page.reload();
    await page.getByRole("button", { name: "选择会话", exact: true }).click();
    const sessions = page.getByRole("dialog", { name: "会话管理" });
    await sessions
      .locator(".management-item")
      .filter({ hasText: name })
      .getByRole("button", { name: "打开", exact: true })
      .click();
    await expect(
      page.locator(".workbench-tab.active .workbench-tab-select"),
    ).toHaveAttribute("title", "example.txt");
    await expect(page.locator(".monaco-editor")).toContainText(
      "unsaved while switching",
    );
    await page.evaluate(() => {
      const original = WebSocket.prototype.send;
      (window as any).workbenchOriginalSend = original;
      WebSocket.prototype.send = function (data) {
        let delayed = false;
        if (typeof data === "string") {
          try {
            delayed = JSON.parse(data).type === "file.write.commit";
          } catch {}
        }
        if (delayed) {
          setTimeout(() => original.call(this, data), 1000);
          return;
        }
        original.call(this, data);
      };
    });
    await page.getByRole("button", { name: "保存文件", exact: true }).click();
    await expect(page.locator(".workbench-save-state")).toHaveText("正在保存");
    const reopenedEditor = page.locator(".monaco-editor textarea.inputarea");
    await reopenedEditor.focus();
    await page.keyboard.press("ControlOrMeta+A");
    await page.keyboard.insertText("new edits during save\n");
    await expect
      .poll(() => readFileSync(path.join(dir, "example.txt"), "utf8"))
      .toBe("unsaved while switching\n");
    await expect(page.locator(".monaco-editor")).toContainText(
      "new edits during save",
    );
    await expect(page.locator("[aria-label='未保存']")).toBeVisible();
    await page.evaluate(() => {
      WebSocket.prototype.send = (window as any).workbenchOriginalSend;
    });
    await page.getByRole("button", { name: "保存文件", exact: true }).click();
    await expect
      .poll(() => readFileSync(path.join(dir, "example.txt"), "utf8"))
      .toBe("new edits during save\n");
    expect(errors).toEqual([]);
    expect(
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
      ).trim(),
    ).toBe(pid);
  } finally {
    if (id)
      await page
        .evaluate(
          async ({ id, csrf }) => {
            await fetch(`/api/terminals/${id}`, {
              method: "DELETE",
              headers: { "X-Workdeck-CSRF": csrf },
            });
          },
          { id, csrf },
        )
        .catch(() => {});
    rmSync(dir, { recursive: true, force: true });
    rmSync(bundleDir, { recursive: true, force: true });
  }
});
