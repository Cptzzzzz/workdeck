import { expect, type Page } from "@playwright/test";

/** Re-select a terminal after reloads, which intentionally do not reopen a session. */
export async function reopenWorkspaceSession(page: Page, name: string) {
  const selectSession = page.getByRole("button", {
    name: "选择会话",
    exact: true,
  });
  const workspaceModeView = page.locator(".workbench-mode");
  const overviewSession = page.getByRole("button", { name, exact: true });
  await expect
    .poll(
      async () =>
        (await selectSession.isVisible()) ||
        (await overviewSession.isVisible()),
      { timeout: 20000 },
    )
    .toBe(true);
  if (await selectSession.isVisible()) {
    await selectSession.click();
    const dialog = page.getByRole("dialog", { name: "会话管理" });
    const row = dialog.locator(".management-item").filter({ hasText: name });
    await row.getByRole("button", { name: "打开", exact: true }).click();
    await expect(page.locator(".workbench-mode")).toBeVisible();
    return;
  }

  const card = page.locator("article").filter({ has: overviewSession });
  await card.getByRole("button", { name: "进入终端", exact: true }).click();
  const workspaceMode = page.getByRole("button", {
    name: "工作区模式",
    exact: true,
  });
  if (await workspaceMode.isVisible()) await workspaceMode.click();
  await expect(workspaceModeView).toBeVisible();
}

export async function expandWorkspaceFolder(page: Page, name: string) {
  const folder = page.getByRole("treeitem", { name, exact: true });
  await expect(folder).toBeVisible();
  if ((await folder.getAttribute("aria-expanded")) !== "true")
    await folder.click();
  await expect(folder).toHaveAttribute("aria-expanded", "true");
}
