import { test, expect } from "@playwright/test";
import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { execFileSync } from "node:child_process";
import { reopenWorkspaceSession } from "./helpers/workspace";
import path from "node:path";

const root = process.env.WORKDECK_FILE_TEST_ROOT,
  nodeName = process.env.WORKDECK_TEST_NODE_NAME,
  url = process.env.WORKDECK_TEST_URL || "";
test.skip(
  !root || !nodeName || !/^http:\/\/127\.0\.0\.1:\d+$/.test(url),
  "requires an isolated local node",
);

test("multiple uploads preserve conflicts and multi-selection downloads one intact ZIP", async ({
  page,
}) => {
  const dir = mkdtempSync(path.join(root!, "management-ui-"));
  const name = `batch transfer fixture ${Date.now()}`;
  writeFileSync(path.join(dir, "existing.txt"), "keep original");
  mkdirSync(path.join(dir, "sub"));
  writeFileSync(path.join(dir, "sub", "copy.txt"), "nested");
  await page.addInitScript(() =>
    Object.defineProperty(window, "showSaveFilePicker", {
      value: undefined,
      configurable: true,
    }),
  );
  let id = "",
    csrf = "";
  try {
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
        const response = await fetch("/api/terminals", {
          method: "POST",
          headers: {
            "Content-Type": "application/json",
            "X-Workdeck-CSRF": me.csrf,
          },
          body: JSON.stringify({ node_id: nodes[0].id, name, cwd: dir }),
        });
        if (!response.ok) throw new Error(`fixture ${response.status}`);
        return { terminal: await response.json(), csrf: me.csrf };
      },
      { nodeName, dir, name },
    );
    id = fixture.terminal.id;
    csrf = fixture.csrf;

    await page.reload();
    await reopenWorkspaceSession(page, name);
    const input = page.locator(".workbench-tree-actions input[type=file]");
    const picker = page.waitForEvent("filechooser");
    await page.getByRole("button", { name: "上传文件到所选目录" }).click();
    expect((await picker).isMultiple()).toBe(true);
    await input.setInputFiles([
      {
        name: "copy.txt",
        mimeType: "text/plain",
        buffer: Buffer.from("top level"),
      },
      {
        name: "existing.txt",
        mimeType: "text/plain",
        buffer: Buffer.from("must not overwrite"),
      },
      { name: "空.txt", mimeType: "text/plain", buffer: Buffer.alloc(0) },
    ]);
    await expect(page.getByText(/上传结束 · 成功 2\/3/)).toContainText(
      "existing.txt",
    );
    expect(readFileSync(path.join(dir, "existing.txt"), "utf8")).toBe(
      "keep original",
    );
    expect(readFileSync(path.join(dir, "copy.txt"), "utf8")).toBe("top level");
    const row = (path: string) => page.locator(`[data-tree-path="${path}"]`);
    await row("sub").click();
    await row("copy.txt").click({ modifiers: ["Control"] });
    await row("sub/copy.txt").click({ modifiers: ["Control"] });
    await row("空.txt").click({ modifiers: ["Control"] });
    await expect(page.getByText("已选 3 个文件 · 右键下载")).toBeVisible();
    await row("sub/copy.txt").click({ button: "right" });
    const event = page.waitForEvent("download");
    await page
      .getByRole("menuitem", { name: "下载所选 3 个文件（ZIP）" })
      .click();
    const download = await event;
    expect(await download.failure()).toBeNull();
    const archive = await download.path();
    const files = execFileSync(
      "python3",
      [
        "-c",
        "import json,sys,zipfile; z=zipfile.ZipFile(sys.argv[1]); assert z.testzip() is None; print(json.dumps({n:z.read(n).decode() for n in z.namelist()}))",
        archive!,
      ],
      { encoding: "utf8" },
    );
    expect(JSON.parse(files)).toEqual({
      "copy.txt": "top level",
      "sub/copy.txt": "nested",
      "空.txt": "",
    });
    // A Chromium save picker supplies a real FileSystemFileHandle. Exercise
    // its streamed writer separately from the browser-managed Blob download.
    await page.evaluate(() => {
      Object.defineProperty(window, "showSaveFilePicker", {
        configurable: true,
        value: async () => {
          const root = await navigator.storage.getDirectory();
          return root.getFileHandle("qa-export.zip", { create: true });
        },
      });
    });
    await row("sub/copy.txt").click({ button: "right" });
    await page.getByRole("menuitem", { name: /下载所选/ }).click();
    await expect
      .poll(async () =>
        page.evaluate(async () => {
          const root = await navigator.storage.getDirectory();
          try {
            const file = await (
              await root.getFileHandle("qa-export.zip")
            ).getFile();
            return file.size;
          } catch {
            return 0;
          }
        }),
      )
      .toBe(readFileSync(archive!).length);
    const saved = await page.evaluate(async () => {
      const root = await navigator.storage.getDirectory();
      const file = await (await root.getFileHandle("qa-export.zip")).getFile();
      const bytes = [...new Uint8Array(await file.arrayBuffer())];
      await root.removeEntry("qa-export.zip");
      return bytes;
    });
    expect(Buffer.from(saved)).toEqual(readFileSync(archive!));
    await row("copy.txt").click();
    await row("空.txt").click({ modifiers: ["Shift"] });
    await expect(row("existing.txt")).toHaveAttribute("aria-selected", "true");
    await page.evaluate(() => {
      Object.defineProperty(window, "showSaveFilePicker", {
        configurable: true,
        value: async () => ({
          createWritable: async () => ({
            write: async () => {
              throw new Error("测试磁盘空间不足");
            },
            close: async () => {
              throw new Error("不应提交部分 ZIP");
            },
            abort: async () => {
              document.body.dataset.archiveAborted = "yes";
            },
          }),
        }),
      });
    });
    await row("existing.txt").click({ button: "right" });
    await page.getByRole("menuitem", { name: /下载所选/ }).click();
    await expect(page.locator("body")).toHaveAttribute(
      "data-archive-aborted",
      "yes",
    );
    await expect(
      page.getByText("批量下载失败：测试磁盘空间不足", { exact: true }),
    ).toBeVisible();

    await page.evaluate(() => {
      const read = Blob.prototype.arrayBuffer;
      Blob.prototype.arrayBuffer = async function () {
        await new Promise((resolve) => setTimeout(resolve, 200));
        return read.call(this);
      };
    });
    const nextPicker = page.waitForEvent("filechooser");
    await page.getByRole("button", { name: "上传文件到所选目录" }).click();
    await (
      await nextPicker
    ).setFiles([
      {
        name: "cancel.bin",
        mimeType: "application/octet-stream",
        buffer: Buffer.alloc(4 * 1024 * 1024),
      },
      {
        name: "never-started.txt",
        mimeType: "text/plain",
        buffer: Buffer.from("not queued after cancel"),
      },
    ]);
    await page.getByRole("button", { name: "取消传输" }).click();
    await expect(page.getByText("已取消 · 成功 0/2")).toBeVisible();
    for (const parent of [dir, path.join(dir, "sub")]) {
      expect(existsSync(path.join(parent, "never-started.txt"))).toBe(false);
      expect(existsSync(path.join(parent, "cancel.bin"))).toBe(false);
    }
  } finally {
    if (id && csrf)
      await page.request.delete(`/api/terminals/${id}`, {
        headers: { "X-Workdeck-CSRF": csrf, Origin: url },
      });
    rmSync(dir, { force: true, recursive: true });
  }
});
