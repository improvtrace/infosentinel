// 主题管理(配置 → 主题):CRUD、名称/prompt 校验、删除保护。
// 列表按名称字典序;删除类用例遵循「加两个、删第二个、断言第一个未变」。
import { expect } from 'e2e';
import { test, uid } from './helpers';

test.describe('主题管理', () => {
  test.beforeEach(async ({ app }) => {
    await app.open('/config/topics');
  });

  test('新建主题后回列表可见', async ({ screen, topicName: name }) => {
    await screen.getByRole('button', { name: '新建' }).tap();
    await screen.getByPlaceholder('如 ai-agent').fill(name);
    await screen.getByPlaceholder(/关注 LLM/).fill('e2e 新建主题的 prompt');
    await screen.getByRole('button', { name: '保存' }).tap();

    await expect(screen.getByText(name)).toBeVisible();
    await expect(screen.getByRole('row').filter({ hasText: name }).getByText('0 个订阅')).toBeVisible();
  });

  test('编辑主题 prompt 持久化', async ({ app, screen, api }) => {
    const name = await api.topic({ prompt: '原始 prompt' });
    await app.open('/config/topics');
    await screen.getByRole('row').filter({ hasText: name }).getByRole('button', { name: '编辑' }).tap();
    await screen.getByPlaceholder(/关注 LLM/).fill('更新后的 prompt');
    await screen.getByRole('button', { name: '保存' }).tap();

    await expect(screen.getByRole('row').filter({ hasText: name }).getByText('更新后的 prompt')).toBeVisible();
  });

  test('删除未引用主题时第二个被移除而第一个保留', async ({ app, screen, browser, api }) => {
    const a = await api.topic({ name: uid('e2e-topic-a') });
    const b = await api.topic({ name: uid('e2e-topic-b') });
    await app.open('/config/topics');

    await browser.onDialog('accept');
    await screen.getByRole('row').filter({ hasText: b }).getByRole('button', { name: '删除' }).tap();

    await expect(screen.getByText(b)).toHaveCount(0);
    await expect(screen.getByText(a)).toBeVisible();
  });

  test('删除被订阅引用的主题被拒绝', async ({ app, screen, browser, api }) => {
    const topic = await api.topic();
    const target = await api.target();
    await api.subscription({ topics: [topic], targets: [target] });
    await app.open('/config/topics');

    await browser.onDialog('accept');
    await screen.getByRole('row').filter({ hasText: topic }).getByRole('button', { name: '删除' }).tap();

    await expect(screen.getByText(/已被订阅引用/)).toBeVisible();
    await expect(screen.getByText(topic)).toBeVisible();
  });

  test.each([
    { name: '', msg: '名称不能为空' },
    { name: 'new', msg: '保留字' },
    { name: 'bad name!', msg: '名称只能包含' },
  ])('名称校验被拒绝:$msg', async ({ name, msg }, { screen }) => {
    await screen.getByRole('button', { name: '新建' }).tap();
    if (name) await screen.getByPlaceholder('如 ai-agent').fill(name);
    await screen.getByPlaceholder(/关注 LLM/).fill('e2e prompt');
    await screen.getByRole('button', { name: '保存' }).tap();

    await expect(screen.getByText(new RegExp(msg))).toBeVisible();
  });

  test('prompt 为空被拒绝', async ({ screen }) => {
    await screen.getByRole('button', { name: '新建' }).tap();
    await screen.getByPlaceholder('如 ai-agent').fill(uid('e2e-topic'));
    await screen.getByRole('button', { name: '保存' }).tap();

    await expect(screen.getByText(/prompt 不能为空/)).toBeVisible();
  });
});
