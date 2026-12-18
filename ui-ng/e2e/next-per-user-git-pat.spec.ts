// Copyright 2026 Google LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

import { test, expect } from "./fixtures.js";

// Regression coverage for the 2026-12-18 per-user GitHub PAT walkthrough
// (docs/test-runs/2026-12-18-per-user-github-pat.md): /next/settings/git
// parity for per-user Git connection bindings and the RequireUserGitCredential
// enforcement switch.
test("Settings -> Git displays per-user PAT bindings and toggles RequireUserGitCredential", async ({
  page,
  request,
}) => {
  await page.goto("/next/settings/git");
  await expect(page.getByTestId("card-git-connections")).toBeVisible();

  const toggle = page.getByTestId("require-user-git-credential-switch");
  await expect(toggle).toBeVisible();
  await expect(toggle).toHaveAttribute("aria-checked", "false");

  // Enable per-user GitHub token requirement and confirm it persists across reload.
  await toggle.click();
  await expect(toggle).toHaveAttribute("aria-checked", "true");
  await page.reload();
  await expect(
    page.getByTestId("require-user-git-credential-switch"),
  ).toHaveAttribute("aria-checked", "true");

  // While enforcement is enabled, adding a PAT requires a task author.
  const secretInput = page.getByTestId("input-git-conn-secret");
  const userInput = page.getByTestId("input-git-conn-user");
  const saveBtn = page.getByTestId("save-git-conn-btn");

  await secretInput.fill("ghp_playwright_alice_pat_123456");
  await expect(saveBtn).toBeDisabled();

  await userInput.fill("alice@example.com");
  await expect(saveBtn).toBeEnabled();
  await saveBtn.click();

  // The newly created connection row displays alice@example.com in the User column.
  const aliceCell = page.locator('[data-testid^="git-conn-user-"]', {
    hasText: "alice@example.com",
  });
  await expect(aliceCell).toBeVisible();

  // Clean up: remove the added connection and disable enforcement so the
  // worker's shared demo stays in its original state.
  const conns = await (
    await request.get("/api/deployment/git-connections")
  ).json();
  const list = Array.isArray(conns) ? conns : (conns?.connections ?? []);
  for (const c of list) {
    if (c.user === "alice@example.com" && c.credential) {
      await request.delete(
        `/api/deployment/git-connections/${encodeURIComponent(c.credential)}`,
      );
    }
  }
  await page.getByTestId("require-user-git-credential-switch").click();
  await expect(
    page.getByTestId("require-user-git-credential-switch"),
  ).toHaveAttribute("aria-checked", "false");
});
