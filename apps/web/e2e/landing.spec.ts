import { expect, test } from '@playwright/test';

test('landing page renders headline + CTAs + sections', async ({ page }) => {
  await page.goto('/');

  await expect(
    page.getByRole('heading', { name: /Payments that run in production, not in slides/i }),
  ).toBeVisible();

  await expect(page.getByRole('link', { name: /Start integrating/i }).first()).toBeVisible();
  await expect(page.getByRole('link', { name: /See how it fits/i })).toBeVisible();

  for (const id of ['integration', 'monitoring', 'reporting', 'testimonials']) {
    await expect(page.locator(`#${id}`)).toBeVisible();
  }
});

test('signed-out user is redirected from /dashboard to login and keeps next', async ({ page }) => {
  await page.goto('/dashboard');

  await expect(page).toHaveURL(/\/en\/login\?next=%2Fen%2Fdashboard$/);
  await expect(page.getByRole('heading', { name: /Sign in to the console/i })).toBeVisible();
});

test('login form asks for email and password', async ({ page }) => {
  await page.goto('/login');

  // The browser refuses to submit an empty required field.
  await expect(page.getByLabel('Email')).toHaveAttribute('required', '');
  await expect(page.getByLabel('Password')).toHaveAttribute('required', '');
});
