import { test, expect } from "@playwright/test";

test("设备码授权、额度趋势和切换账号保留恢复的对话", async ({ page }) => {
  const id = "a".repeat(64),
    other = "b".repeat(64),
    node = "c".repeat(48),
    thread = "01234567-aaaa-bbbb-aaaa-0123456789ab";
  const date = Math.floor(Date.now() / 1000);
  const first = {
    id,
    label: "研究",
    email: "a•••@example.invalid",
    plan: "plus",
    bindings: [{ node, preferred: true }],
    windows: [{ bucket: "codex", used: 24, reset: date + 8000 }],
    details: {
      ordinaryUsageAllowed: true,
      resetCredits: {
        availableCount: 3,
        credits: [
          {
            title: "测试重置卡",
            status: "available",
            grantedAt: date - 86400,
            expiresAt: date + 86400,
          },
        ],
      },
      buckets: {
        codex: {
          primary: { usedPercent: 44, windowDurationMins: 300 },
          credits: { balance: "12.50" },
        },
      },
    },
    sampled: date,
    attempted: date,
  };
  const second = {
    ...first,
    id: other,
    label: "开发",
    details: undefined,
    bindings: [{ node, preferred: false }],
  };
  let added = false,
    submitted: any;
  await page.route("**/api/**", async (route) => {
    const url = new URL(route.request().url()),
      path = url.pathname.slice(4);
    let value: any = {};
    if (path === "/me") value = { username: "admin", csrf: "demo" };
    else if (path === "/state")
      value = {
        nodes: [
          {
            id: node,
            name: "测试节点",
            online: true,
            home: "/project",
            platform: "linux",
            capabilities: [
              "managed-codex-v1",
              "codex-history-v1",
              "codex-accounts-v1",
            ],
          },
        ],
        terminals: [],
      };
    else if (path === "/codex-accounts")
      value = added ? [first, second] : [first];
    else if (path.endsWith("/codex-settings")) value = { proxy: "" };
    else if (path.endsWith("/directories"))
      value = { path: "/project", entries: [] };
    else if (path.endsWith("/codex-history"))
      value = {
        cwd: "/project",
        run_user: "tester",
        entries: [
          {
            id: thread,
            title: "原有本地对话",
            cwd: "/project",
            updated_at: date,
          },
        ],
      };
    else if (path.endsWith("/codex-logins"))
      value = {
        id: "grant",
        node,
        state: "pending",
        url: "https://auth.openai.com/codex/device",
        code: "DEMO-CODE",
      };
    else if (path === "/codex-logins/grant") {
      added = true;
      value = { id: "grant", node, state: "complete", account_id: other };
    } else if (path.endsWith("/history")) {
      const since = Number(url.searchParams.get("since") || 0);
      value = [
        { at: date - 120, windows: first.windows },
        { at: date - 60, windows: first.windows, resetCount: 0 },
        { at: date, windows: first.windows, resetCount: 3 },
      ].filter((point) => point.at >= since);
    } else if (path.includes("/history/")) {
      const at = Number(path.split("/").pop());
      value = {
        at,
        windows: first.windows,
        details:
          at === date
            ? first.details
            : { resetCredits: { availableCount: 0, credits: [] } },
      };
    } else if (path === "/terminals" && route.request().method() === "POST") {
      submitted = route.request().postDataJSON();
      value = { id: "demo", state: "error", error: "测试结束" };
    }
    await route.fulfill({ json: value });
  });
  await page.goto("/");
  await page.getByRole("button", { name: "Codex 账号", exact: true }).click();
  const manager = page.getByRole("dialog", { name: "Codex 账号" });
  await expect(manager.getByText("76%", { exact: true })).toBeVisible();
  await expect(manager.getByText("3 张", { exact: true })).toBeVisible();
  await manager.getByText("额度与重置卡明细", { exact: true }).click();
  await expect(manager.getByText("测试重置卡", { exact: true })).toBeVisible();
  await expect(manager.getByText("主要窗口 · 5 小时")).toBeVisible();
  await expect(manager.getByText("12.50", { exact: true })).toBeVisible();
  await test.step("展开明细后可滚动到已授权节点，也能回到顶部", async () => {
    const lastAction = manager.getByRole("button", { name: "移除此节点授权" });
    const firstField = manager.getByRole("combobox", { name: "授权节点" });
    const close = manager.getByRole("button", { name: "关闭对话框" });
    for (const viewport of [
      { width: 1280, height: 720 },
      { width: 1024, height: 600 },
    ]) {
      await page.setViewportSize(viewport);
      await expect(lastAction).not.toBeInViewport();
      const box = (await manager.boundingBox())!;
      await page.mouse.move(box.x + box.width * 0.7, box.y + box.height * 0.65);
      await page.mouse.wheel(0, 2400);
      await expect(lastAction).toBeInViewport({ ratio: 1, timeout: 4000 });
      await expect(close).toBeInViewport({ ratio: 1 });
      await page.mouse.wheel(0, -2400);
      await expect(firstField).toBeInViewport({ ratio: 1 });
    }
    const content = manager.getByRole("region", { name: "Codex 账号" });
    await content.focus();
    await page.keyboard.press("End");
    await expect(lastAction).toBeInViewport({ ratio: 1 });
    await page.keyboard.press("Home");
    await expect(firstField).toBeInViewport({ ratio: 1 });
    await page.setViewportSize({ width: 1440, height: 1000 });
  });
  await manager.getByRole("button", { name: "重置卡趋势" }).click();
  const resetGraph = manager.getByRole("img", {
    name: "按采样时间显示的可用重置卡数",
  });
  await expect(resetGraph.locator("polyline")).toHaveCount(1);
  await manager.getByRole("button", { name: "查看采样明细" }).click();
  await manager.getByRole("button", { name: "上一次" }).click();
  await expect(manager.getByText("0 张", { exact: true })).toBeVisible();
  await manager.getByRole("button", { name: "收起采样明细" }).click();
  await manager.getByRole("button", { name: "周额度剩余趋势" }).click();
  await expect(
    manager.getByRole("img", { name: "按采样时间显示的周剩余额度" }),
  ).toBeVisible();
  const incremental = page.waitForResponse((r) => {
    const url = new URL(r.url());
    return (
      url.pathname.endsWith("/history") &&
      url.searchParams.get("since") === String(date)
    );
  });
  await manager.getByRole("button", { name: "刷新额度" }).click();
  await incremental;
  await expect(
    manager
      .getByRole("img", { name: "按采样时间显示的周剩余额度" })
      .locator("polyline"),
  ).toHaveCount(1);
  await manager.getByRole("button", { name: "使用设备码添加账号" }).click();
  await expect(manager.getByText("DEMO-CODE")).toBeVisible();
  await expect(
    manager.getByRole("navigation").getByRole("button", { name: /开发/ }),
  ).toBeVisible();
  await expect(manager.getByText("未提供", { exact: true })).toBeVisible();
  await page.keyboard.press("Escape");
  await page
    .getByRole("button", { name: "新建 Codex", exact: true })
    .first()
    .click();
  const modal = page.getByRole("dialog");
  await expect(
    modal.getByRole("combobox", { name: "Codex 账号" }),
  ).toContainText("研究");
  await modal.getByText("恢复已有对话", { exact: false }).first().click();
  const historyPicker = modal.getByRole("combobox", {
    name: /历史对话|选择对话|恢复对话/,
  });
  await historyPicker.click();
  await page.getByRole("option", { name: /原有本地对话/ }).click();
  await modal.getByRole("combobox", { name: "Codex 账号" }).click();
  await page.getByRole("option", { name: /开发/ }).click();
  await expect(historyPicker).toContainText("原有本地对话");
  await modal.getByRole("button", { name: "启动 Codex" }).click();
  await expect
    .poll(() => submitted?.launch)
    .toMatchObject({ account_id: other, resume: thread });
});
