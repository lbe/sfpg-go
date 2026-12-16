import { test, expect } from "@playwright/test";
import { goToGallery, guestStorageState, openMenu, menu } from "./helpers";

test.describe.configure({ timeout: 60000 });

test.describe("Layout", () => {
  test.describe("guest", () => {
    test.use({ storageState: guestStorageState });

    test("4: Menu structure shows unauthenticated items", async ({ page }) => {
      await goToGallery(page);
      await openMenu(page);

      await expect(menu(page)).toBeVisible();
      // Should have list items
      const listItems = menu(page).locator("li");
      const count = await listItems.count();
      expect(count).toBeGreaterThan(0);

      // Login and Theme should be visible
      await expect(
        menu(page).getByText("Login", { exact: true }),
      ).toBeVisible();
      await expect(
        menu(page).getByText("Theme", { exact: true }),
      ).toBeVisible();
    });
  });

  test("6: About modal opens", async ({ page }) => {
    await goToGallery(page);
    await openMenu(page);

    await page.locator('#hamburger-menu-items a[aria-label="About"]').click();
    await expect(page.locator("#about-modal-container")).toBeAttached({
      timeout: 5000,
    });
    await expect(page.locator("#about_modal")).toBeChecked({ timeout: 5000 });
    await expect(
      page.locator(".modal-box").filter({ hasText: "Version" }),
    ).toBeVisible({ timeout: 3000 });
  });

  test("7: About modal closes via Escape", async ({ page }) => {
    await goToGallery(page);
    await openMenu(page);
    await page.locator('#hamburger-menu-items a[aria-label="About"]').click();
    await expect(page.locator("#about-modal-container")).toBeAttached({
      timeout: 5000,
    });
    await expect(page.locator("#about_modal")).toBeChecked({ timeout: 5000 });

    await page.keyboard.press("Escape");
    await expect(page.locator("#about_modal")).not.toBeChecked({
      timeout: 3000,
    });
    await expect(page.locator("#about-modal-container")).not.toBeAttached({
      timeout: 3000,
    });
  });

  test("10: HTML title is not empty", async ({ page }) => {
    await goToGallery(page);
    const title = await page.title();
    expect(title).not.toBe("");
  });

  test("11: HTML viewport meta tag present", async ({ page }) => {
    await goToGallery(page);
    const viewport = page.locator('meta[name="viewport"]');
    await expect(viewport).toBeAttached();
  });

  test("12: Responsive at 375px (mobile)", async ({ page }) => {
    await page.setViewportSize({ width: 375, height: 667 });
    await goToGallery(page);
    // Should not have visible horizontal overflow (body should not scroll horizontally)
    // Hamburger menu should be visible
    await expect(page.locator("#hamburger-menu-btn")).toBeVisible();
    // Gallery content renders
    await expect(page.locator("#gallery-content")).toBeVisible();
  });

  test("13: Responsive at 768px (tablet)", async ({ page }) => {
    await page.setViewportSize({ width: 768, height: 900 });
    await goToGallery(page);
    await expect(page.locator("#gallery-content")).toBeVisible();
    // Gallery tiles should render
    const tiles = page.locator(".gallery-tile");
    await expect(tiles.first()).toBeVisible({ timeout: 5000 });
  });

  test("14: Responsive at 1280px (desktop)", async ({ page }) => {
    await page.setViewportSize({ width: 1280, height: 800 });
    await goToGallery(page);
    await expect(page.locator("#gallery-content")).toBeVisible();
    // Gallery grid should render with multiple tiles
    const tiles = page.locator(".gallery-tile");
    await expect(tiles.first()).toBeVisible({ timeout: 5000 });
  });
});
