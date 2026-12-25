// 全局设置:时区校验与持久化、产物空间校验、敏感数据(密钥)徽标与加密保存。
//
// 密钥测试说明:llm.api_key / smtp.password 是真实密钥,只做只读徽标断言,不覆盖、
// 不删除;写入闭环用隔离的 search.deepseek.api_key(与模型同主机时后端会回退到
// llm.api_key,增删该密钥不影响真实模型/SMTP 密钥),teardown 用 API 删除它并还原
// 运行时(runtime)配置。
import { expect } from 'e2e';
import { test } from './helpers';

// 夹具:记录原始 runtime 配置,teardown 还原 runtime 并删除 e2e 写入的搜索密钥。
const settingsTest = test.extend<{ _restore: void }>({
  _restore: async ({ request }, use) => {
    const before = await request.get('/api/settings');
    const orig = (await before.json()) as { runtime?: { timezone?: string } };
    await use();
    await request.put('/api/settings/runtime', { json: orig.runtime ?? {} }).catch(() => {});
    await request.delete('/api/secrets/search.deepseek.api_key').catch(() => {});
  },
});

settingsTest.describe('全局设置', () => {
  settingsTest('非法时区保存被拒绝', async ({ app, screen }) => {
    await app.open('/config/settings');
    await screen.getByPlaceholder('留空使用服务所在机器的本地时区').fill('Not/AZone');
    await screen.getByRole('button', { name: '保存运行参数' }).tap();

    await expect(screen.getByText(/不是合法的时区名称/)).toBeVisible();
  });

  settingsTest('合法时区保存后回读', async ({ app, screen, _restore }) => {
    await app.open('/config/settings');
    await screen.getByPlaceholder('留空使用服务所在机器的本地时区').fill('Asia/Shanghai');
    await screen.getByRole('button', { name: '保存运行参数' }).tap();
    await expect(screen.getByText('运行参数设置已保存并生效')).toBeVisible();

    await app.open('/config/settings');
    await expect(screen.getByDisplayValue('Asia/Shanghai')).toBeVisible();
  });

  settingsTest('产物空间名为空被拒绝', async ({ app, screen }) => {
    await app.open('/config/settings');
    await screen.getByRole('button', { name: '+ 添加产物空间' }).tap();
    await screen.getByRole('button', { name: '保存产物空间设置' }).tap();

    await expect(screen.getByText(/space\.name 不能为空/)).toBeVisible();
  });

  settingsTest('已配置密钥显示「已配置」徽标', async ({ app, screen }) => {
    await app.open('/config/settings');

    // llm.api_key 与 smtp.password 均已配置,各显示一个「已配置」徽标
    await expect(screen.getByText('已配置')).toHaveCount(2);
  });

  settingsTest('保存搜索服务 API Key 提示加密保存', async ({ app, screen, _restore }) => {
    await app.open('/config/settings');
    // 搜索密钥与模型同主机时未单独配置,输入框占位为 "sk-..."(llm/smtp 已配置,占位不同)
    await screen.getByPlaceholder('sk-...').fill('sk-e2e-test-key');
    await screen.getByRole('button', { name: '保存搜索设置' }).tap();

    await expect(screen.getByText('搜索服务设置已保存并生效,密钥已加密保存')).toBeVisible();
  });
});
