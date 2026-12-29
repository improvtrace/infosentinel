// Delivery channels on the global settings page: the in-app message channel
// (inbox) and the email channel (one mailbox account for sending and replies).
//
// The suite shares one SQLite database, so a fixture puts both sections back and
// removes the two mailbox codes after every test. The email channel is arranged
// through the API: no test ever connects to a mail server.
import type { Locator, Screen } from '@e2e-dev/core';
import { expect } from 'e2e';
import { test } from './helpers';

interface EmailSettings {
  enabled: boolean;
  address: string;
  smtp: { host: string; port: number; ssl: boolean | null };
  imap: { host: string; port: number; ssl: boolean | null };
  reply: { enabled: boolean; poll_interval_sec: number; max_step: number };
}

interface SettingsResp {
  inbox?: { enabled: boolean };
  email?: EmailSettings;
  secrets?: string[];
}

interface RequestLike {
  get(url: string): Promise<{ status: number; json(): Promise<unknown> }>;
  put(url: string, options: { json: unknown }): Promise<{ status: number }>;
  delete(url: string): Promise<{ status: number }>;
}

const emailTest = test.extend<{ _restore: void }>({
  // Records both channels and the stored codes before the test; teardown
  // restores the channels (the one the other depends on goes first) and removes
  // the codes the test added.
  _restore: async ({ request }, use) => {
    const before = (await (await request.get('/api/settings')).json()) as SettingsResp;
    const had = new Set(before.secrets ?? []);
    await use();
    // Restoring must never leave both channels off: the one that was on goes
    // first, so the other can take any state after it.
    const order: ('inbox' | 'email')[] = before.inbox?.enabled ? ['inbox', 'email'] : ['email', 'inbox'];
    for (const section of order) {
      await request.put(`/api/settings/${section}`, { json: before[section] ?? (section === 'inbox' ? { enabled: true } : disabledEmail()) }).catch(() => {});
    }
    for (const name of [EMAIL_KEY, IMAP_KEY]) {
      if (!had.has(name)) await request.delete(`/api/secrets/${name}`).catch(() => {});
    }
  },
});

// A QQ address: its servers come from the preset table, so no test types them.
const ADDRESS = 'e2e-bot@qq.com';
const SMTP_HOST = 'smtp.qq.com';
const IMAP_HOST = 'imap.qq.com';

// Values no other settings field holds, so display-value locators stay unambiguous.
const POLL_SECONDS = '123';
const MAX_STEP = '46';

// The two codes typed in the tests; dummies, removed in teardown.
const CODE = 'e2e-mail-code';
const IMAP_CODE = 'e2e-imap-code';
const EMAIL_KEY = 'email.password';
const IMAP_KEY = 'email.imap.password';

// disabledEmail returns the email channel, off, with no account.
const disabledEmail = (): EmailSettings => ({
  enabled: false,
  address: '',
  smtp: { host: '', port: 465, ssl: null },
  imap: { host: '', port: 993, ssl: null },
  reply: { enabled: false, poll_interval_sec: 60, max_step: 30 },
});

// enabledEmail returns the email channel, on, with the QQ account; reply
// research follows the argument.
const enabledEmail = (reply: boolean): EmailSettings => ({
  enabled: true,
  address: ADDRESS,
  smtp: { host: SMTP_HOST, port: 465, ssl: null },
  imap: { host: IMAP_HOST, port: 993, ssl: null },
  reply: { enabled: reply, poll_interval_sec: Number(POLL_SECONDS), max_step: Number(MAX_STEP) },
});

// saveSection saves a settings section through the API; the request must succeed.
const saveSection = async (request: RequestLike, section: string, json: unknown) => {
  const saved = await request.put(`/api/settings/${section}`, { json });
  expect(saved.status).toBe(200);
};

// The form controls of the email section, by their labels.
const field = {
  emailOn: '启用邮箱渠道',
  replyOn: '启用邮件回信深研',
  address: '邮箱地址',
  code: '邮箱授权码(加密存储)',
  smtpHost: 'SMTP Host',
  imapHost: 'IMAP Host',
  poll: '轮询间隔(秒,最少 15)',
  maxStep: '深研步数上限',
  save: '保存邮箱设置',
};

// The email card, for assertions that another card could satisfy.
const emailCard = (screen: Screen): Locator => screen.getByRole('group', { name: '邮箱' });

emailTest.describe('投递渠道(站内信 / 邮箱)', () => {
  emailTest('shows the default channels of a fresh setup', async ({ app, screen, request, _restore }) => {
    await saveSection(request, 'inbox', { enabled: true });
    await saveSection(request, 'email', disabledEmail());
    await app.open('/config/settings');
    await screen.getByRole('heading', '站内信').waitFor();

    await expect(screen.getByRole('checkbox', { name: '启用站内信' })).toBeChecked();
    await expect(screen.getByRole('checkbox', field.emailOn)).not.toBeChecked();
  });

  emailTest('rejects turning both channels off', async ({ app, screen, request, _restore }) => {
    await saveSection(request, 'inbox', { enabled: true });
    await saveSection(request, 'email', disabledEmail());
    await app.open('/config/settings');
    await screen.getByRole('checkbox', { name: '启用站内信' }).waitFor();
    await screen.getByRole('checkbox', { name: '启用站内信' }).uncheck();
    await screen.getByRole('button', { name: '保存站内信设置' }).tap();

    await expect(screen.getByText(/at least one delivery channel/)).toBeVisible();
  });

  emailTest('rejects reply research without the email channel', async ({ app, screen, request, _restore }) => {
    await saveSection(request, 'inbox', { enabled: true });
    await saveSection(request, 'email', { ...disabledEmail(), address: ADDRESS, smtp: enabledEmail(false).smtp, imap: enabledEmail(false).imap });
    await app.open('/config/settings');
    await screen.getByRole('checkbox', field.replyOn).waitFor();
    await screen.getByRole('checkbox', field.replyOn).check();
    await screen.getByRole('button', field.save).tap();

    await expect(screen.getByText(/email\.reply\.enabled requires email\.enabled/)).toBeVisible();
  });

  emailTest('prefills the servers from a recognized address', async ({ app, screen, request, _restore }) => {
    await saveSection(request, 'inbox', { enabled: true });
    await saveSection(request, 'email', disabledEmail());
    await app.open('/config/settings');
    await screen.getByRole('checkbox', field.replyOn).waitFor();
    // The IMAP server is shown only while reply research is on.
    await screen.getByRole('checkbox', field.replyOn).check();
    await screen.getByLabel(field.address).fill(ADDRESS);

    await expect(screen.getByLabel(field.smtpHost)).toHaveValue(SMTP_HOST);
    await expect(screen.getByLabel(field.imapHost)).toHaveValue(IMAP_HOST);
    await expect(emailCard(screen).getByText(/已识别为 QQ 邮箱/)).toBeVisible();
  });

  emailTest('saves the email channel with the shared code', async ({ app, screen, request, _restore }) => {
    await saveSection(request, 'inbox', { enabled: true });
    await saveSection(request, 'email', disabledEmail());
    await app.open('/config/settings');
    await screen.getByRole('checkbox', field.emailOn).waitFor();
    await screen.getByRole('checkbox', field.emailOn).check();
    await screen.getByLabel(field.address).fill(ADDRESS);
    await screen.getByLabel(field.code).fill(CODE);
    await screen.getByRole('button', field.save).tap();

    await expect(screen.getByText('邮箱设置已保存并生效,密钥已加密保存')).toBeVisible();
  });

  emailTest('shows the saved email channel after reopening', async ({ app, screen, request, _restore }) => {
    await saveSection(request, 'email', { ...enabledEmail(true), secret: CODE });
    await app.open('/config/settings');
    await screen.getByRole('checkbox', field.emailOn).waitFor();

    await expect(screen.getByRole('checkbox', field.emailOn)).toBeChecked();
    await expect(screen.getByRole('checkbox', field.replyOn)).toBeChecked();
    await expect(screen.getByLabel(field.address)).toHaveValue(ADDRESS);
    await expect(screen.getByLabel(field.poll)).toHaveValue(POLL_SECONDS);
    await expect(screen.getByLabel(field.maxStep)).toHaveValue(MAX_STEP);
    await expect(emailCard(screen).getByText('已配置')).toBeVisible();
  });

  emailTest('turns the email channel off again', async ({ app, screen, request, _restore }) => {
    await saveSection(request, 'inbox', { enabled: true });
    await saveSection(request, 'email', enabledEmail(false));
    await app.open('/config/settings');
    await screen.getByRole('checkbox', { name: field.emailOn, checked: true }).waitFor();
    await screen.getByRole('checkbox', field.emailOn).uncheck();
    await screen.getByRole('button', field.save).tap();
    await screen.getByText('邮箱设置已保存并生效').waitFor();
    await app.open('/config/settings');
    await screen.getByRole('checkbox', field.emailOn).waitFor();
    const after = (await (await request.get('/api/settings')).json()) as SettingsResp;

    await expect(screen.getByRole('checkbox', field.emailOn)).not.toBeChecked();
    expect(after.email?.enabled).toBe(false);
  });
});
