// 订阅「立即运行」:触发真实 ReAct 采集(需真实 LLM Key + 网络),默认跳过。
// 启用方式:E2E_RUN_EXTERNAL=1 npx e2e run tests/run-trigger.e2e.ts
import { expect } from 'e2e';
import { test } from './helpers';

const enabled = process.env.E2E_RUN_EXTERNAL === '1';

test.describe('订阅运行(需真实 LLM Key + 网络)', () => {
  test.skipIf(!enabled)('立即运行订阅触发后台执行', async ({ app, screen }) => {
    await app.open('/subscriptions/情报日报');
    await screen.getByRole('button', { name: '立即运行' }).tap();

    // 触发后详情页提示后台执行中(不等待真实采集完成)
    await expect(screen.getByText(/已触发/)).toBeVisible();
  });
});
