import { selectThemedOption } from "./helpers";
import { test, expect } from "@playwright/test";
import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { execFileSync } from "node:child_process";
import path from "node:path";

const root = process.env.WORKDECK_FILE_TEST_ROOT,
  nodeName = process.env.WORKDECK_TEST_NODE_NAME,
  url = process.env.WORKDECK_TEST_URL || "";
test.skip(
  !root || !nodeName || !/^http:\/\/127\.0\.0\.1:\d+$/.test(url),
  "requires an isolated local node",
);

test("workspace management navigates existing forms without terminating sessions", async ({
  page,
}) => {
  const dir = mkdtempSync(path.join(root!, "management-ui-"));
  const name = `management fixture ${Date.now()}`;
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
    await page.getByRole("button", { name, exact: true }).click();
    await page
      .locator(".terminal-mount")
      .evaluate((el) => el.setAttribute("data-management-test", "same"));
    await page.getByRole("button", { name: "工作区模式" }).click();
    await page.route("**/api/state", async (route) => {
      const response = await route.fetch();
      const state = await response.json();
      state.terminals.push({
        id: "managed-codex-status-fixture",
        node_id: fixture.terminal.node_id,
        name: "Codex 状态 fixture",
        cwd: dir,
        state: "running",
        desired_state: "running",
        created_at: "",
        updated_at: "",
        error: "",
        viewers: 0,
        exit_code: null,
        kind: "codex",
        task: {
          note: "不应在会话列表展示的备注",
          tags: "隐藏标签",
          important: true,
          manual_status: "waiting",
          codex_status: "goal_active",
          codex_detected: true,
          codex: {
            managed: true,
            goal: { status: "active", tokens_used: 20, created_at: 1 },
          },
        },
      });
      await route.fulfill({ response, json: state });
    });
    const trigger = page.getByRole("button", { name: "会话管理" });
    await trigger.click();
    let dialog = page.getByRole("dialog", { name: "会话管理" });
    await expect(dialog.getByText(name)).toBeVisible();
    const codexRow = dialog
      .locator(".management-item")
      .filter({ hasText: "Codex 状态 fixture" });
    await expect(codexRow).toContainText("Codex Goal 执行中");
    await expect(codexRow).toContainText("终端运行中");
    await expect(codexRow).not.toContainText("任务详情");
    await expect(codexRow).not.toContainText("隐藏标签");
    await expect(codexRow).not.toContainText("不应在会话列表展示的备注");
    await dialog.getByLabel("搜索会话").fill(name);
    await dialog.getByRole("button", { name: "终止", exact: true }).click();
    await expect(page.getByRole("dialog", { name: "终止终端" })).toBeVisible();
    await page
      .getByRole("dialog", { name: "终止终端" })
      .getByRole("button", { name: "取消" })
      .click();
    dialog = page.getByRole("dialog", { name: "会话管理" });
    await expect(dialog).toBeVisible();
    await dialog.getByLabel("搜索会话").fill(name);
    await dialog.getByRole("button", { name: "重命名" }).click();
    const rename = page.getByRole("dialog", { name: "重命名终端" });
    await rename.getByLabel("终端名称").fill(`${name} renamed`);
    await rename.getByRole("button", { name: "保存名称" }).click();
    await expect(dialog.getByText(`${name} renamed`)).toBeVisible();
    expect(
      await page.evaluate(
        async (id) =>
          (await fetch("/api/state").then((r) => r.json())).terminals.find(
            (t: any) => t.id === id,
          ).name,
        id,
      ),
    ).toBe(`${name} renamed`);
    await dialog.getByRole("button", { name: "新建终端" }).click();
    await expect(page.getByRole("dialog", { name: "新建终端" })).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(page.getByRole("dialog", { name: "会话管理" })).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(trigger).toBeFocused();
    await page.getByRole("button", { name: "节点管理" }).click();
    const nodes = page.getByRole("dialog", { name: "节点管理" });
    await expect(nodes.getByText(nodeName!)).toBeVisible();
    await expect(nodes.getByText("Codex 状态跟踪").first()).toBeVisible();
    await expect(nodes.getByText("接入时自动安装")).toBeVisible();
    await expect(nodes.getByText("撤销此节点的 Workdeck 身份")).toBeVisible();
    await expect(
      nodes.getByRole("button", { name: "撤销节点身份" }),
    ).toBeVisible();
    await expect(
      nodes.getByRole("button", { name: /跟踪配置/ }),
    ).toHaveCount(0);
    await nodes.getByRole("button", { name: "重命名" }).click();
    await expect(
      page.getByRole("dialog", { name: "重命名节点" }),
    ).toBeVisible();
    await page.getByRole("button", { name: "取消" }).click();
    await expect(nodes).toBeVisible();
    await nodes.getByRole("button", { name: "关闭对话框" }).click();
    await page.getByRole("button", { name: "账户管理" }).click();
    const account = page.getByRole("dialog", { name: "账户管理" });
    await account.getByRole("button", { name: "修改密码" }).click();
    await expect(page.getByRole("dialog", { name: "修改密码" })).toBeVisible();
    await page.getByRole("button", { name: "关闭对话框" }).click();
    await expect(account).toBeVisible();
    await account.getByRole("button", { name: "关闭对话框" }).click();
    await page.getByRole("button", { name: "设置", exact: true }).click();
    const settings = page.getByRole("dialog", { name: "设置" });
    await selectThemedOption(settings.getByLabel("终端字号"), "14");
    await expect(settings.getByLabel("终端字号")).toHaveAttribute(
      "data-value",
      "14",
    );
    await expect(settings.getByLabel("链路策略")).toHaveAttribute(
      "data-value",
      "prefer-direct",
    );
    await selectThemedOption(settings.getByLabel("链路策略"), "balanced");
    await settings.getByRole("button", { name: "关闭对话框" }).click();
    const network = page.locator(".terminal-network");
    await network.locator("summary").first().click();
    await expect(network.getByLabel("链路策略")).toHaveAttribute(
      "data-value",
      "balanced",
    );
    await selectThemedOption(network.getByLabel("链路策略"), "prefer-direct");
    await network.locator("summary").first().click();
    await page.getByRole("button", { name: "设置", exact: true }).click();
    await expect(settings.getByLabel("链路策略")).toHaveAttribute(
      "data-value",
      "prefer-direct",
    );
    await expect
      .poll(() =>
        page.evaluate(() =>
          localStorage.getItem("workdeck.transport.preference.v1"),
        ),
      )
      .toBe("prefer-direct");
    await settings.getByRole("button", { name: "关闭对话框" }).click();
    await page.getByRole("button", { name: "终端模式" }).click();
    await expect(
      page.locator('.terminal-mount[data-management-test="same"]'),
    ).toHaveCount(1);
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
