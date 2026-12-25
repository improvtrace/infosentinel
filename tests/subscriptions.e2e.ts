// 订阅管理:CRUD、名称/cron/引用校验。
// 新建订阅需通过 MultiSelect 选择主题与推送目标;本文件复用内置种子
// 主题 ai-development 与推送目标 mailbox(不删除种子)。
import { expect } from 'e2e';
import { test, uid } from './helpers';

test.describe('订阅管理', () => {
  test('新建订阅后回列表可见', async ({ app, screen, subName: name }) => {
    await app.open('/subscriptions');
    await screen.getByRole('button', { name: '新建订阅' }).tap();
    await screen.getByPlaceholder('如 ai-agent-日报').fill(name);
    await screen.getByRole('button', { name: '选择要关联的主题' }).tap();
    await screen.getByRole('checkbox', { name: 'ai-development' }).check();
    await screen.getByRole('button', { name: '选择推送目标' }).tap();
    await screen.getByRole('checkbox', { name: 'mailbox' }).check();
    await screen.getByRole('button', { name: '保存' }).tap();

    await expect(screen.getByText(name)).toBeVisible();
  });

  test('编辑订阅 cron 持久化', async ({ app, screen, api }) => {
    const topic = await api.topic();
    const target = await api.target();
    const name = await api.subscription({ topics: [topic], targets: [target] });
    await app.open('/subscriptions');
    await screen.getByRole('row').filter({ hasText: name }).getByRole('button', { name: '编辑' }).tap();
    await screen.getByPlaceholder('0 8 * * *').fill('30 10 * * *');
    await screen.getByRole('button', { name: '保存' }).tap();

    await expect(screen.getByRole('row').filter({ hasText: name }).getByText('30 10 * * *')).toBeVisible();
  });

  test('删除订阅时第二个被移除而第一个保留', async ({ app, screen, browser, api }) => {
    const topic = await api.topic();
    const target = await api.target();
    const a = await api.subscription({ topics: [topic], targets: [target], name: uid('e2e-sub-a') });
    const b = await api.subscription({ topics: [topic], targets: [target], name: uid('e2e-sub-b') });
    await app.open('/subscriptions');

    await browser.onDialog('accept');
    await screen.getByRole('row').filter({ hasText: b }).getByRole('button', { name: '删除' }).tap();

    await expect(screen.getByText(b)).toHaveCount(0);
    await expect(screen.getByText(a)).toBeVisible();
  });

  test.each([
    { label: '空名称', name: '', msg: '名称不能为空' },
    { label: '保留字new', name: 'new', msg: '保留字' },
    { label: '保留字edit', name: 'edit', msg: '保留字' },
    { label: '非法字符', name: 'bad name!', msg: '名称只能包含' },
  ])('名称校验被拒绝:$label', async ({ name, msg }, { app, screen }) => {
    await app.open('/subscriptions');
    await screen.getByRole('button', { name: '新建订阅' }).tap();
    if (name) await screen.getByPlaceholder('如 ai-agent-日报').fill(name);
    await screen.getByRole('button', { name: '保存' }).tap();

    await expect(screen.getByText(new RegExp(msg))).toBeVisible();
  });

  test('非法 cron 被拒绝', async ({ app, screen }) => {
    await app.open('/subscriptions');
    await screen.getByRole('button', { name: '新建订阅' }).tap();
    await screen.getByPlaceholder('如 ai-agent-日报').fill(uid('e2e-sub'));
    await screen.getByPlaceholder('0 8 * * *').fill('bad cron');
    await screen.getByRole('button', { name: '选择要关联的主题' }).tap();
    await screen.getByRole('checkbox', { name: 'ai-development' }).check();
    await screen.getByRole('button', { name: '选择推送目标' }).tap();
    await screen.getByRole('checkbox', { name: 'mailbox' }).check();
    await screen.getByRole('button', { name: '保存' }).tap();

    await expect(screen.getByText(/cron 表达式/)).toBeVisible();
  });

  test('未关联主题被拒绝', async ({ app, screen }) => {
    await app.open('/subscriptions');
    await screen.getByRole('button', { name: '新建订阅' }).tap();
    await screen.getByPlaceholder('如 ai-agent-日报').fill(uid('e2e-sub'));
    await screen.getByRole('button', { name: '选择推送目标' }).tap();
    await screen.getByRole('checkbox', { name: 'mailbox' }).check();
    await screen.getByRole('button', { name: '保存' }).tap();

    await expect(screen.getByText(/未关联任何主题/)).toBeVisible();
  });

  test('未配置推送目标被拒绝', async ({ app, screen }) => {
    await app.open('/subscriptions');
    await screen.getByRole('button', { name: '新建订阅' }).tap();
    await screen.getByPlaceholder('如 ai-agent-日报').fill(uid('e2e-sub'));
    await screen.getByRole('button', { name: '选择要关联的主题' }).tap();
    await screen.getByRole('checkbox', { name: 'ai-development' }).check();
    await screen.getByRole('button', { name: '保存' }).tap();

    await expect(screen.getByText(/未配置任何 targets/)).toBeVisible();
  });
});
