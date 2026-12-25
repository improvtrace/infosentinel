// 只读导航与详情页:配置子页签路由、订阅详情渲染(依赖内置种子 情报日报)。
import { expect } from 'e2e';
import { test } from './helpers';

test.describe('导航与详情', () => {
  test('配置管理四个子页可打开', async ({ app, screen }) => {
    await app.open('/config');
    await expect(screen.getByRole('heading', { name: '配置' })).toBeVisible();
    await expect(screen.getByText('当前生效摘要')).toBeVisible();

    await app.open('/config/topics');
    await expect(screen.getByRole('button', { name: '新建' })).toBeVisible();

    await app.open('/config/targets');
    await expect(screen.getByText(/报告推送的通道/)).toBeVisible();

    await app.open('/config/settings');
    await expect(screen.getByText('模型(OpenAI 兼容协议)')).toBeVisible();
  });

  test('订阅详情展示标题与操作按钮', async ({ app, screen }) => {
    await app.open('/subscriptions/情报日报');

    await expect(screen.getByRole('heading', { name: /订阅 情报日报/ })).toBeVisible();
    await expect(screen.getByRole('button', { name: '立即运行' })).toBeVisible();
    await expect(screen.getByRole('link', { name: '编辑' })).toBeVisible();
  });
});
