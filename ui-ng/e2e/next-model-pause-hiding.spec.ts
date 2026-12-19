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

// Regression coverage for docs/test-plans/2026-12-18.md §5 (PR #1949):
// per-viewer model-quota pause hiding ("Hide until reset") in /next/ —
// localStorage persistence, Undo snackbar, live pill tone, Backlog summary +
// Show, Next up popover Show, reset-window rollover, connection-wide
// escalation, non-hideable states, and never calling DELETE /api/pause.

import { test, expect } from "./fixtures.js";

const HIDDEN_PAUSES_KEY = "grain.hiddenPauses";

function futureISO(minutesFromNow: number): string {
  return new Date(Date.now() + minutesFromNow * 60_000).toISOString();
}

test.describe("Model-quota pause hiding in /next/", () => {
  test("hides a fallback-active model pause, persists across reload, supports Undo/Show, and never calls DELETE /api/pause", async ({
    page,
    axe,
  }) => {
    test.setTimeout(90_000);
    await page.setViewportSize({ width: 1440, height: 900 });

    let deletePauseCalls = 0;
    const until1 = futureISO(120);
    let configPatch: Record<string, unknown> = {
      agentPause: {
        paused: true,
        until: until1,
        reason: "HTTP 429 quota exceeded",
        pauses: [
          {
            connection: "claude-main",
            connectionName: "Claude Main",
            model: "claude-opus-4-6",
            team: "default",
            until: until1,
            reason: "HTTP 429 quota exceeded",
            secondsRemaining: 7200,
            canLift: true,
          },
        ],
      },
    };
    let usageOverride: Record<string, unknown> | null = null;

    await page.route("**/api/pause**", async (route) => {
      if (route.request().method() === "DELETE") {
        deletePauseCalls++;
      }
      await route.fallback();
    });
    await page.route("**/api/config", async (route) => {
      if (route.request().method() !== "GET") {
        await route.fallback();
        return;
      }
      const res = await route.fetch();
      const body = (await res.json()) as Record<string, unknown>;
      await route.fulfill({
        response: res,
        json: { ...body, ...configPatch },
      });
    });
    await page.route("**/api/usage", async (route) => {
      if (route.request().method() !== "GET" || !usageOverride) {
        await route.fallback();
        return;
      }
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify(usageOverride),
      });
    });

    try {
      await page.goto("/next/tasks?tab=backlog");
      await page.evaluate((k) => localStorage.removeItem(k), HIDDEN_PAUSES_KEY);
      await page.reload();

      const globalBanner = page.getByTestId("global-dispatch-banner");
      const globalHideBtn = page.getByTestId("dispatch-banner-hide");
      const backlogNotice = page.getByTestId("backlog-dispatch-notice");
      const backlogHideBtn = page.getByTestId("backlog-dispatch-hide");
      const livePill = page.getByTestId("live-pill");

      // Both global banner and Tasks backlog notice offer Hide until reset.
      await expect(globalBanner).toBeVisible();
      await expect(globalBanner).toHaveClass(/is-warn/);
      await expect(globalHideBtn).toBeVisible();
      await expect(backlogNotice).toBeVisible();
      await expect(backlogHideBtn).toBeVisible();
      await expect(livePill).toHaveClass(/is-paused-warn/);

      // Click Hide until reset on the global banner.
      await globalHideBtn.click();

      // Banner hides, live pill drops amber warning, Undo snackbar appears,
      // Backlog shows one-line hidden summary + Show, localStorage is written,
      // and DELETE /api/pause is never called.
      await expect(globalBanner).toBeHidden();
      await expect(livePill).not.toHaveClass(/is-paused-warn/);
      const snackbar = page.getByTestId("snackbar");
      await expect(snackbar).toContainText(
        "Model pause warning hidden until reset",
      );
      await expect(page.getByTestId("snackbar-action")).toHaveText("Undo");

      const backlogHidden = page.getByTestId("backlog-dispatch-hidden");
      await expect(backlogHidden).toContainText(
        "1 model pause warning hidden until reset",
      );
      await expect(page.getByTestId("backlog-dispatch-show")).toBeVisible();

      const stored = await page.evaluate((k) => {
        const raw = localStorage.getItem(k);
        return raw ? (JSON.parse(raw) as unknown[]) : [];
      }, HIDDEN_PAUSES_KEY);
      expect(stored).toHaveLength(1);
      expect(deletePauseCalls).toBe(0);

      // Test Undo from snackbar restores the banner and clears localStorage.
      await page.getByTestId("snackbar-action").click();
      await expect(globalBanner).toBeVisible();
      await expect(livePill).toHaveClass(/is-paused-warn/);
      const afterUndo = await page.evaluate(
        (k) => localStorage.getItem(k),
        HIDDEN_PAUSES_KEY,
      );
      expect(afterUndo).toBeNull();

      // Hide again from the Backlog notice, then reload to verify persistence.
      await backlogHideBtn.click();
      await expect(globalBanner).toBeHidden();
      await expect(backlogHidden).toBeVisible();

      await page.reload();
      await expect(backlogHidden).toBeVisible();
      await expect(globalBanner).toBeHidden();
      await expect(livePill).not.toHaveClass(/is-paused-warn/);

      // Open Next up popover and confirm pause note + Show button are present.
      const caret = page.getByTestId("next-up-caret");
      if (await caret.isVisible()) {
        await caret.click();
      } else {
        await page.getByTestId("next-up").click();
      }
      const nextUpNote = page.getByTestId("next-up-paused-note");
      await expect(nextUpNote).toBeVisible();
      await expect(nextUpNote).toContainText("warning hidden");
      const nextUpShow = page.getByTestId("next-up-show-pauses");
      await expect(nextUpShow).toBeVisible();

      // Clicking Show in Next up restores the global banner and Backlog notice.
      await nextUpShow.click();
      await expect(globalBanner).toBeVisible();
      await expect(backlogNotice).toBeVisible();
      await expect(livePill).toHaveClass(/is-paused-warn/);

      // Hide again and test Show from Backlog.
      await globalHideBtn.click();
      await expect(globalBanner).toBeHidden();
      await page.getByTestId("backlog-dispatch-show").click();
      await expect(globalBanner).toBeVisible();

      // Hide, then advance reset window beyond the 5m jitter tolerance -> reappears.
      await globalHideBtn.click();
      await expect(globalBanner).toBeHidden();
      const until2 = futureISO(300);
      configPatch = {
        agentPause: {
          paused: true,
          until: until2,
          reason: "HTTP 429 quota exceeded (new window)",
          pauses: [
            {
              connection: "claude-main",
              connectionName: "Claude Main",
              model: "claude-opus-4-6",
              team: "default",
              until: until2,
              reason: "HTTP 429 quota exceeded (new window)",
              secondsRemaining: 18000,
              canLift: true,
            },
          ],
        },
      };
      await page.reload();
      await expect(globalBanner).toBeVisible();
      await expect(globalBanner).toContainText("new window");

      // Hide the new window, then escalate to a connection-wide pause (no model)
      // -> banner reappears in error tone.
      await globalHideBtn.click();
      await expect(globalBanner).toBeHidden();
      configPatch = {
        agentPause: {
          paused: true,
          until: until2,
          reason: "Whole connection quota exhausted",
          pauses: [
            {
              connection: "claude-main",
              connectionName: "Claude Main",
              team: "default",
              until: until2,
              reason: "Whole connection quota exhausted",
              secondsRemaining: 18000,
              canLift: true,
            },
          ],
        },
      };
      await page.reload();
      await expect(globalBanner).toBeVisible();
      await expect(globalBanner).toHaveClass(/is-error/);
      await expect(livePill).toHaveClass(/is-paused-error/);

      expect(deletePauseCalls).toBe(0);
      expect(await axe()).toEqual([]);
    } finally {
      await page.unroute("**/api/pause**");
      await page.unroute("**/api/config");
      await page.unroute("**/api/usage");
      await page.evaluate((k) => localStorage.removeItem(k), HIDDEN_PAUSES_KEY);
    }
  });

  test("does not offer Hide until reset for non-hideable states (no fallback, deployment pause, reconciler down)", async ({
    page,
  }) => {
    test.setTimeout(90_000);
    await page.setViewportSize({ width: 1440, height: 900 });

    let configPatch: Record<string, unknown> = {};
    let usageOverride: Record<string, unknown> | null = null;

    await page.route("**/api/config", async (route) => {
      if (route.request().method() !== "GET") {
        await route.fallback();
        return;
      }
      const res = await route.fetch();
      const body = (await res.json()) as Record<string, unknown>;
      await route.fulfill({
        response: res,
        json: { ...body, ...configPatch },
      });
    });
    await page.route("**/api/usage", async (route) => {
      if (route.request().method() !== "GET" || !usageOverride) {
        await route.fallback();
        return;
      }
      await route.fulfill({
        status: 200,
        contentType: "application/json",
        body: JSON.stringify(usageOverride),
      });
    });

    try {
      // 1. No fallback model remaining.
      configPatch = {};
      usageOverride = {
        warnings: [
          "default model claude-opus-4-6 on claude-main is paused until 23:00 UTC; work falls back to nothing — last model",
        ],
        scopes: [
          {
            connection: "claude-main",
            connectionName: "Claude Main",
            model: "claude-opus-4-6",
            pausedUntil: futureISO(120),
          },
        ],
      };
      await page.goto("/next/tasks?tab=backlog");
      const globalBanner = page.getByTestId("global-dispatch-banner");
      await expect(globalBanner).toBeVisible();
      await expect(globalBanner).toContainText("no fallback models left");
      await expect(page.getByTestId("dispatch-banner-hide")).toHaveCount(0);
      await expect(page.getByTestId("backlog-dispatch-hide")).toHaveCount(0);

      // 2. Deployment / pipeline pause.
      usageOverride = null;
      configPatch = {
        pipelinePause: {
          paused: true,
          reason: "Planned maintenance window",
          runNowPasses: false,
        },
      };
      await page.reload();
      await expect(globalBanner).toBeVisible();
      await expect(globalBanner).toContainText("Pipeline paused");
      await expect(page.getByTestId("dispatch-banner-hide")).toHaveCount(0);
      await expect(page.getByTestId("backlog-dispatch-hide")).toHaveCount(0);

      // 3. Reconciler outage.
      configPatch = {
        reconcilerDown: true,
      };
      await page.reload();
      await expect(globalBanner).toBeVisible();
      await expect(globalBanner).toContainText("Reconciler unavailable");
      await expect(page.getByTestId("dispatch-banner-hide")).toHaveCount(0);
      await expect(page.getByTestId("backlog-dispatch-hide")).toHaveCount(0);
    } finally {
      await page.unroute("**/api/config");
      await page.unroute("**/api/usage");
    }
  });
});
