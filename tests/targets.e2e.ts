// 推送目标(配置 → 推送目标):CRUD、to/名称校验、删除保护。
import { expect } from 'e2e';
import { test, uid } from './helpers';

test.describe('推送目标', () => {
  test.beforeEach(async ({ app }) => {
    await app.open('/config/targets');
  });

  test('新建推送目标后回列表可见', async ({ screen, targetName: name }) => {
    await screen.getByRole('button', { name: '新建' }).tap();
    await screen.getByPlaceholder('如 mailbox').fill(name);
    await screen.getByPlaceholder('me@example.com').fill('e2e@example.com');
    await screen.getByRole('button', { name: '保存' }).tap();

    await expect(screen.getByText(name)).toBeVisible();
    await expect(screen.getByRole('row').filter({ hasText: name }).getByText('0 个订阅')).toBeVisible();
  });

  test('编辑推送目标收件地址持久化', async ({ app, screen, api }) => {
    const name = await api.target({ to: 'old@example.com' });
    await app.open('/config/targets');
    await screen.getByRole('row').filter({ hasText: name }).getByRole('button', { name: '编辑' }).tap();
    await screen.getByPlaceholder('me@example.com').fill('new@example.com');
    await screen.getByRole('button', { name: '保存' }).tap();

    await expect(screen.getByRole('row').filter({ hasText: name }).getByText('new@example.com')).toBeVisible();
  });

  test('删除未引用目标时第二个被移除而第一个保留', async ({ app, screen, browser, api }) => {
    const a = await api.target({ name: uid('e2e-target-a') });
    const b = await api.target({ name: uid('e2e-target-b') });
    await app.open('/config/targets');

    await browser.onDialog('accept');
    await screen.getByRole('row').filter({ hasText: b }).getByRole('button', { name: '删除' }).tap();

    await expect(screen.getByText(b)).toHaveCount(0);
    await expect(screen.getByText(a)).toBeVisible();
  });

  test('删除被订阅引用的目标被拒绝', async ({ app, screen, browser, api }) => {
    const topic = await api.topic();
    const target = await api.target();
    await api.subscription({ topics: [topic], targets: [target] });
    await app.open('/config/targets');

    await browser.onDialog('accept');
    await screen.getByRole('row').filter({ hasText: target }).getByRole('button', { name: '删除' }).tap();

    await expect(screen.getByText(/仍被订阅引用/)).toBeVisible();
    await expect(screen.getByText(target)).toBeVisible();
  });

  test.each([
    { name: '', msg: '名称不能为空' },
    { name: 'new', msg: '保留字' },
    { name: 'bad name!', msg: '名称只能包含' },
  ])('名称校验被拒绝:$msg', async ({ name, msg }, { screen }) => {
    await screen.getByRole('button', { name: '新建' }).tap();
    if (name) await screen.getByPlaceholder('如 mailbox').fill(name);
    await screen.getByPlaceholder('me@example.com').fill('e2e@example.com');
    await screen.getByRole('button', { name: '保存' }).tap();

    await expect(screen.getByText(new RegExp(msg))).toBeVisible();
  });

  test('收件邮箱为空被拒绝', async ({ screen }) => {
    await screen.getByRole('button', { name: '新建' }).tap();
    await screen.getByPlaceholder('如 mailbox').fill(uid('e2e-target'));
    await screen.getByRole('button', { name: '保存' }).tap();

    await expect(screen.getByText(/收件邮箱\(to\)不能为空/)).toBeVisible();
  });
});
