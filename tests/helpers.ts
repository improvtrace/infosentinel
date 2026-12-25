// 共享夹具与工具:run-unique 名称 + API 建/删业务记录(自带清理)。
//
// 本应用无鉴权、SQLite 为唯一事实源,测试通过 `request` 直接调用 /api/* 建/删
// 数据,保证每个测试拥有自己的起始状态且不污染共享库。所有记录在夹具 teardown
// 中按依赖顺序清理(先删订阅,再删推送目标/主题),并容忍已删除(404/500 不抛)。
import { randomUUID } from 'node:crypto';
import { test as base } from '@e2e-dev/web';
import { expect } from 'e2e';

/** 生成 run-unique 名称。前缀可带上排序键(如 `e2e-topic-a` / `e2e-topic-b`)。 */
export const uid = (prefix: string) => `${prefix}-${randomUUID()}`;

/** 合成提示词(订阅 Finalize 要求非空)。 */
export const SYNTHESIS = 'e2e 合成提示词:把多份主题报告合并为一份。';

/** 新建主题/目标时用的默认值。 */
export const DEFAULT_PROMPT = 'e2e 主题 prompt:关注测试主题';
export const DEFAULT_TO = 'e2e@example.com';

export interface Api {
  /** 通过 API 新建主题,返回名称;teardown 自动删除。 */
  topic: (opts?: { prompt?: string; name?: string }) => Promise<string>;
  /** 通过 API 新建推送目标,返回名称;teardown 自动删除。 */
  target: (opts?: { to?: string; name?: string }) => Promise<string>;
  /** 通过 API 新建订阅(引用给定主题/目标),返回名称;teardown 自动删除。 */
  subscription: (opts: { topics: string[]; targets: string[]; name?: string }) => Promise<string>;
}

const withApi = base.extend<{ api: Api }>({
  api: async ({ request }, use) => {
    const topics: string[] = [];
    const targets: string[] = [];
    const subs: string[] = [];

    const api: Api = {
      topic: async (opts = {}) => {
        const name = opts.name ?? uid('e2e-topic');
        const r = await request.post('/api/topics', {
          json: { name, prompt: opts.prompt ?? DEFAULT_PROMPT },
        });
        expect(r.status).toBe(200);
        topics.push(name);
        return name;
      },
      target: async (opts = {}) => {
        const name = opts.name ?? uid('e2e-target');
        const r = await request.post('/api/targets', {
          json: { name, type: 'email', to: opts.to ?? DEFAULT_TO, subject_prefix: '[E2E]' },
        });
        expect(r.status).toBe(200);
        targets.push(name);
        return name;
      },
      subscription: async (opts) => {
        const name = opts.name ?? uid('e2e-sub');
        const r = await request.post('/api/subscriptions', {
          json: {
            name,
            topics: opts.topics,
            synthesis: SYNTHESIS,
            cron: '0 8 * * *',
            targets: opts.targets,
            space: '',
          },
        });
        expect(r.status).toBe(200);
        subs.push(name);
        return name;
      },
    };

    await use(api);

    // teardown:按依赖顺序清理,忽略网络错误(记录不存在时后端返回非 2xx,不抛)。
    for (const n of subs) await request.delete(`/api/subscriptions/${encodeURIComponent(n)}`).catch(() => {});
    for (const n of targets) await request.delete(`/api/targets/${encodeURIComponent(n)}`).catch(() => {});
    for (const n of topics) await request.delete(`/api/topics/${encodeURIComponent(n)}`).catch(() => {});
  },
});

/**
 * 共享 `test`:注入 `api` 夹具(API 建数据 + teardown 清理),以及三个「通过 UI
 * 新建」用的名称夹具(topicName / targetName / subName,teardown 自动删除)。
 */
export const test = withApi.extend<{ topicName: string; targetName: string; subName: string }>({
  topicName: async ({ request }, use) => {
    const n = uid('e2e-topic-ui');
    await use(n);
    await request.delete(`/api/topics/${encodeURIComponent(n)}`).catch(() => {});
  },
  targetName: async ({ request }, use) => {
    const n = uid('e2e-target-ui');
    await use(n);
    await request.delete(`/api/targets/${encodeURIComponent(n)}`).catch(() => {});
  },
  subName: async ({ request }, use) => {
    const n = uid('e2e-sub-ui');
    await use(n);
    await request.delete(`/api/subscriptions/${encodeURIComponent(n)}`).catch(() => {});
  },
});
