// Global settings: timezone validation and persistence, artifact space validation,
// secret badges and encrypted storage.
//
// Secret notes: llm.api_key / smtp.password are real keys and only get read-only
// badge assertions. The write round trip uses the search keys, which belong to
// endpoints: tests address endpoints at dummy hosts and only add or remove
// search.deepseek.api_key / search.deepseek-2.api_key. Teardown restores the
// runtime and search sections and removes the search keys a test added.
import type { Locator, Screen } from '@e2e-dev/core';
import { expect } from 'e2e';
import { test } from './helpers';

interface SettingsResp {
  runtime?: { timezone?: string };
  search?: SearchConfig;
  secrets?: string[];
}

interface SearchConfig {
  providers: SearchProvider[];
}

interface SearchProvider {
  name?: string;
  type: string;
  base_url: string;
}

// Two endpoints of the same type at dummy hosts; the second carries the name the
// backend generates for it, so the API arrangement matches what the UI saves.
const FIRST: SearchProvider = { name: 'deepseek', type: 'deepseek', base_url: 'https://search-a.example.com' };
const SECOND: SearchProvider = { name: 'deepseek-2', type: 'deepseek', base_url: 'https://search-b.example.com' };

// The keys of the two endpoints, as the backend names them.
const FIRST_KEY = 'search.deepseek.api_key';
const SECOND_KEY = 'search.deepseek-2.api_key';
const SEARCH_KEYS = [FIRST_KEY, SECOND_KEY];

// Keys typed or stored by the tests; dummies.
const FIRST_SECRET = 'sk-e2e-first';
const SECOND_SECRET = 'sk-e2e-second';

// saveSearch stores the endpoint list through the API; keys maps a position
// (1-based) to the key stored with it. The request must succeed.
const saveSearch = async (
  request: { put(url: string, options: { json: unknown }): Promise<{ status: number }> },
  providers: SearchProvider[],
  keys: Record<string, string> = {},
) => {
  const saved = await request.put('/api/settings/search', { json: { providers, secrets: keys } });
  expect(saved.status).toBe(200);
};

// storedSecrets returns the names of the stored secrets.
const storedSecrets = async (request: { get(url: string): Promise<{ json(): Promise<unknown> }> }) =>
  ((await (await request.get('/api/secrets')).json()) as { items: string[] }).items;

// The provider card of one endpoint of the search section, by its group name.
const providerCard = (screen: Screen, position: number): Locator =>
  screen.getByRole('group', { name: `提供方 ${position}` });

const settingsTest = test.extend<{ _restore: void }>({
  // Records the runtime and search sections and the stored secrets before the
  // test; teardown restores both sections and removes the search keys the test added.
  _restore: async ({ request }, use) => {
    const before = (await (await request.get('/api/settings')).json()) as SettingsResp;
    const had = new Set(before.secrets ?? []);
    await use();
    await request.put('/api/settings/runtime', { json: before.runtime ?? {} }).catch(() => {});
    await request.put('/api/settings/search', { json: before.search ?? {} }).catch(() => {});
    for (const name of SEARCH_KEYS) {
      if (!had.has(name)) await request.delete(`/api/secrets/${name}`).catch(() => {});
    }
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

  settingsTest('saves the key typed for the first endpoint', async ({ app, screen, request, _restore }) => {
    await saveSearch(request, [FIRST]);
    await app.open('/config/settings');
    await providerCard(screen, 1).waitFor();
    await providerCard(screen, 1).getByPlaceholder('sk-...').fill('sk-e2e-test-key');
    await screen.getByRole('button', { name: '保存搜索设置' }).tap();

    await expect(screen.getByText('搜索服务设置已保存并生效,密钥已加密保存')).toBeVisible();
  });

  settingsTest('saves the key typed for the second endpoint only', async ({ app, screen, request, _restore }) => {
    // The first endpoint keeps its stored key; only the second one gets a new one.
    await saveSearch(request, [FIRST, SECOND], { '1': FIRST_SECRET });
    await app.open('/config/settings');
    await providerCard(screen, 2).waitFor();
    await providerCard(screen, 2).getByPlaceholder('sk-...').fill(SECOND_SECRET);
    await screen.getByRole('button', { name: '保存搜索设置' }).tap();
    await screen.getByText('搜索服务设置已保存并生效,密钥已加密保存').waitFor();

    const names = await storedSecrets(request);
    expect(names).toContain(SECOND_KEY);
    expect(names).toContain(FIRST_KEY);
  });

  settingsTest('shows the saved key of each endpoint after reopening', async ({ app, screen, request, _restore }) => {
    await saveSearch(request, [FIRST, SECOND], { '1': FIRST_SECRET, '2': SECOND_SECRET });
    await app.open('/config/settings');
    await providerCard(screen, 2).waitFor();

    await expect(providerCard(screen, 2).getByText('已配置')).toBeVisible();
    await expect(providerCard(screen, 1).getByText('已配置')).toBeVisible();
  });

  settingsTest('removes the key of a deleted endpoint and keeps the other', async ({ app, screen, request, browser, _restore }) => {
    await saveSearch(request, [FIRST, SECOND], { '1': FIRST_SECRET, '2': SECOND_SECRET });
    await app.open('/config/settings');
    await providerCard(screen, 2).waitFor();
    browser.onDialog('accept');
    await providerCard(screen, 2).getByRole('button', { name: '删除' }).tap();
    await screen.getByRole('button', { name: '保存搜索设置' }).tap();
    await screen.getByText('搜索服务设置已保存并生效').waitFor();

    const names = await storedSecrets(request);
    expect(names).not.toContain(SECOND_KEY);
    expect(names).toContain(FIRST_KEY);
  });
});
