// Inbound (email reply research) section on the global settings page.
//
// The suite shares one SQLite database, so a fixture puts the mailer and inbound
// sections back and removes the imap.password secret after every test. Enabling
// the section requires the mailer to send real email, so every test arranges the
// mailer mode through the API instead of relying on the seeded value.
import { expect } from 'e2e';
import { test } from './helpers';

interface SmtpSettings {
  host: string;
  port: number;
  username: string;
  from: string;
  ssl: boolean | null;
}

interface MailerSettings {
  type: string;
  smtp: SmtpSettings;
}

interface InboundSettings {
  enabled: boolean;
  imap: { host: string; port: number; username: string; ssl: boolean | null };
  poll_interval_sec: number;
  reply_to?: string;
  research: { max_step: number };
}

interface SettingsResp {
  mailer: MailerSettings;
  inbound?: InboundSettings;
  secrets?: string[];
}

// The slices of the API the tests use, so helpers do not depend on the runner's types.
interface RequestLike {
  get(url: string): Promise<{ status: number; json(): Promise<unknown> }>;
  put(url: string, options: { json: unknown }): Promise<{ status: number }>;
  delete(url: string): Promise<{ status: number }>;
}

const inboundTest = test.extend<{ _restore: void }>({
  // Restores the mailer and inbound sections, and removes the IMAP
  // authorization code unless it was stored before the test.
  _restore: async ({ request }, use) => {
    const before = (await (await request.get('/api/settings')).json()) as SettingsResp;
    const hadSecret = before.secrets?.includes('imap.password') ?? false;
    await use();
    // The section that is the prerequisite of the other goes first: an enabled
    // inbound section needs the SMTP mailer, and the in-app mailer needs inbound
    // disabled. The other order is rejected by the validation and restores nothing.
    const sections: ('mailer' | 'inbound')[] = before.inbound?.enabled
      ? ['mailer', 'inbound']
      : ['inbound', 'mailer'];
    for (const section of sections) {
      await request.put(`/api/settings/${section}`, { json: before[section] }).catch(() => {});
    }
    if (!hadSecret) await request.delete('/api/secrets/imap.password').catch(() => {});
  },
});

// A mailbox that passes validation; no test ever connects to it.
const MAILBOX = { host: 'imap.example.com', port: 993, username: 'inbound-bot@example.com', ssl: null };

// Values no other settings field holds, so display-value locators stay unambiguous.
const POLL_SECONDS = '123';
const MAX_STEP = '46';

// The IMAP authorization code typed in the test; a dummy, removed in teardown.
const IMAP_CODE = 'e2e-imap-code';

const disabledInbound = () => ({
  enabled: false,
  imap: MAILBOX,
  poll_interval_sec: Number(POLL_SECONDS),
  reply_to: '',
  research: { max_step: Number(MAX_STEP) },
});

const enabledInbound = () => ({ ...disabledInbound(), enabled: true });

// A mailer that sends no real email, and one that passes SMTP validation.
const MAILER_IN_APP = { type: '站内信', smtp: { port: 465 } };
const MAILER_SMTP = {
  type: 'smtp',
  smtp: { host: 'smtp.example.com', port: 465, username: '', from: 'bot@example.com', ssl: null },
};

// saveSection saves a settings section through the API; the request must succeed.
const saveSection = async (request: RequestLike, section: string, json: unknown) => {
  const saved = await request.put(`/api/settings/${section}`, { json });
  expect(saved.status).toBe(200);
};

// The form controls of the section, by their labels.
const section = {
  enable: '启用邮件回信深研',
  host: 'IMAP Host',
  username: 'IMAP 用户名',
  poll: '轮询间隔(秒,最少 15)',
  maxStep: '深研步数上限',
  save: '保存收信设置',
};

inboundTest.describe('收信(邮件回信深研)', () => {
  inboundTest('shows the stored settings of a disabled section', async ({ app, screen, request, _restore }) => {
    await saveSection(request, 'inbound', disabledInbound());
    await app.open('/config/settings');
    await screen.getByRole('heading', '收信(邮件回信深研)').waitFor();

    await expect(screen.getByRole('checkbox', section.enable)).not.toBeChecked();
    await expect(screen.getByLabel(section.host)).toHaveValue(MAILBOX.host);
    await expect(screen.getByLabel(section.username)).toHaveValue(MAILBOX.username);
    await expect(screen.getByLabel(section.poll)).toHaveValue(POLL_SECONDS);
    await expect(screen.getByLabel(section.maxStep)).toHaveValue(MAX_STEP);
  });

  inboundTest('rejects enabling in in-app message mode', async ({ app, screen, request, _restore }) => {
    await saveSection(request, 'mailer', MAILER_IN_APP);
    await saveSection(request, 'inbound', disabledInbound());
    await app.open('/config/settings');
    await screen.getByRole('checkbox', section.enable).waitFor();
    await screen.getByRole('checkbox', section.enable).check();
    await screen.getByRole('button', section.save).tap();

    await expect(screen.getByText(/inbound\.enabled requires mailer\.type/)).toBeVisible();
  });

  inboundTest('keeps the section disabled after a rejected save', async ({ app, screen, request, _restore }) => {
    await saveSection(request, 'mailer', MAILER_IN_APP);
    await saveSection(request, 'inbound', disabledInbound());
    await app.open('/config/settings');
    await screen.getByRole('checkbox', section.enable).waitFor();
    await screen.getByRole('checkbox', section.enable).check();
    await screen.getByRole('button', section.save).tap();
    await screen.getByText(/inbound\.enabled requires mailer\.type/).waitFor();
    await app.open('/config/settings');
    await screen.getByRole('checkbox', section.enable).waitFor();
    const after = (await (await request.get('/api/settings')).json()) as SettingsResp;

    await expect(screen.getByRole('checkbox', section.enable)).not.toBeChecked();
    expect(after.inbound?.enabled).toBe(false);
  });

  inboundTest('rejects enabling without the mailbox host', async ({ app, screen, request, _restore }) => {
    await saveSection(request, 'mailer', MAILER_SMTP);
    await saveSection(request, 'inbound', { ...disabledInbound(), imap: { ...MAILBOX, host: '', username: '' } });
    await app.open('/config/settings');
    await screen.getByRole('checkbox', section.enable).waitFor();
    await screen.getByRole('checkbox', section.enable).check();
    await screen.getByRole('button', section.save).tap();

    await expect(screen.getByText(/inbound\.imap\.host and inbound\.imap\.username are required/)).toBeVisible();
  });

  inboundTest('saves the section with the IMAP authorization code', async ({ app, screen, request, _restore }) => {
    await saveSection(request, 'mailer', MAILER_SMTP);
    await saveSection(request, 'inbound', { ...disabledInbound(), imap: { ...MAILBOX, host: '', username: '' } });
    await app.open('/config/settings');
    await screen.getByRole('checkbox', section.enable).waitFor();
    await screen.getByRole('checkbox', section.enable).check();
    await screen.getByLabel(section.host).fill(MAILBOX.host);
    await screen.getByLabel(section.username).fill(MAILBOX.username);
    await screen.getByPlaceholder('邮箱 IMAP 授权码').fill(IMAP_CODE);
    await screen.getByRole('button', section.save).tap();

    await expect(screen.getByText('收信设置已保存并生效,密钥已加密保存')).toBeVisible();
  });

  inboundTest('shows the enabled section after reopening', async ({ app, screen, request, _restore }) => {
    await saveSection(request, 'mailer', MAILER_SMTP);
    await saveSection(request, 'inbound', { ...disabledInbound(), imap: { ...MAILBOX, host: '', username: '' } });
    await app.open('/config/settings');
    await screen.getByRole('checkbox', section.enable).waitFor();
    await screen.getByRole('checkbox', section.enable).check();
    await screen.getByLabel(section.host).fill(MAILBOX.host);
    await screen.getByLabel(section.username).fill(MAILBOX.username);
    await screen.getByRole('button', section.save).tap();
    await screen.getByText('收信设置已保存并生效').waitFor();
    await app.open('/config/settings');
    await screen.getByRole('checkbox', section.enable).waitFor();

    await expect(screen.getByRole('checkbox', section.enable)).toBeChecked();
    await expect(screen.getByLabel(section.host)).toHaveValue(MAILBOX.host);
    await expect(screen.getByLabel(section.username)).toHaveValue(MAILBOX.username);
  });

  inboundTest('turns the section off again', async ({ app, screen, request, _restore }) => {
    await saveSection(request, 'mailer', MAILER_SMTP);
    await saveSection(request, 'inbound', enabledInbound());
    await app.open('/config/settings');
    await screen.getByRole('checkbox', { name: section.enable, checked: true }).waitFor();
    await screen.getByRole('checkbox', section.enable).uncheck();
    await screen.getByRole('button', section.save).tap();
    await screen.getByText('收信设置已保存并生效').waitFor();
    await app.open('/config/settings');
    await screen.getByRole('checkbox', section.enable).waitFor();
    const after = (await (await request.get('/api/settings')).json()) as SettingsResp;

    await expect(screen.getByRole('checkbox', section.enable)).not.toBeChecked();
    await expect(screen.getByLabel(section.host)).toHaveValue(MAILBOX.host);
    expect(after.inbound?.enabled).toBe(false);
  });
});
