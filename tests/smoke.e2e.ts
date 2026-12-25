import { test } from '@e2e-dev/web';
import { expect } from 'e2e';

// 纯定位器用例：不调用模型、无需 API Key，适合作为回归门禁

test('概览页展示统计卡片与调度计划', async ({ app, screen }) => {
  await app.open('/');
  await expect(screen.getByRole('heading', '概览')).toBeVisible();
  await expect(screen.getByText('订阅总数')).toBeVisible();
  await expect(screen.getByText('调度计划')).toBeVisible();
});

test('侧边栏可导航到订阅管理', async ({ app, screen, browser }) => {
  await app.open('/');
  await screen.getByRole('link', '订阅管理').tap();
  await expect(browser).toHaveURL('/subscriptions');
  await expect(screen.getByRole('heading', '订阅管理')).toBeVisible();
  await expect(screen.getByRole('button', '新建订阅')).toBeVisible();
});

test('运行历史与产物空间页面可打开', async ({ app, screen, browser }) => {
  await app.open('/runs');
  await expect(screen.getByRole('heading', '运行历史')).toBeVisible();
  await screen.getByRole('link', '产物空间').tap();
  await expect(browser).toHaveURL('/artifacts');
  await expect(screen.getByRole('heading', '产物空间')).toBeVisible();
});

test('未知路由展示 404', async ({ app, screen }) => {
  await app.open('/not-exist-xyz');
  await expect(screen.getByText('404 页面不存在')).toBeVisible();
});