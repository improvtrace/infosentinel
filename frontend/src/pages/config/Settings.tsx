import { useEffect, useState } from 'react'
import { del, errMsg, get, post, mutationMessage, put } from '../../api'
import { IconKey, IconTrash } from '../../components/icons'
import { Section } from '../../components/ui'
import { useToast } from '../../components/Toast'
import type {
  EmailConfig,
  EmailPreset,
  InboxConfig,
  ImapConfig,
  MutationResult,
  ReplyConfig,
  SearchProviderConfig,
  Settings as SettingsT,
  SmtpConfig,
  StorageSpace,
  TestResult,
} from '../../types'

interface SettingsResp extends SettingsT {
  secrets?: string[]
}

type Section = keyof SettingsT

const LLM_KEY = 'llm.api_key'
const EMAIL_KEY = 'email.password'
// smtp.password is the name the mailbox code was saved under before delivery was
// split into channels; the backend still resolves it when email.password is absent.
const EMAIL_KEY_FALLBACKS = ['smtp.password']
const EMAIL_IMAP_KEY = 'email.imap.password'

const SECTION_LABEL: Record<Section, string> = {
  llm: '模型',
  inbox: '站内信',
  email: '邮箱',
  server: '界面',
  storage: '产物空间',
  search: '搜索服务',
  runtime: '运行参数',
}

// INBOX_DEFAULTS and EMAIL_DEFAULTS mirror the backend defaults of the delivery
// channels; they fill the form when a database has no such row yet.
const INBOX_DEFAULTS: InboxConfig = { enabled: true }
const EMAIL_DEFAULTS: EmailConfig = {
  enabled: false,
  address: '',
  smtp: { host: '', port: 465, ssl: null },
  imap: { host: '', port: 993, ssl: null },
  reply: { enabled: false, poll_interval_sec: 60, max_step: 30 },
}

// domainOf returns the lower-cased domain of an address, or an empty string.
const domainOf = (address: string) => address.slice(address.lastIndexOf('@') + 1).toLowerCase()

// spacePasswordName matches config.SpacePasswordName in the backend: the password name for each space.
const spacePasswordName = (space: string) => `storage.${space}.password`

// searchKeyName matches config.SearchAPIKeyName in the backend: the key name of one
// endpoint, derived from its identifier. An endpoint not saved yet has neither.
const searchKeyName = (provider: SearchProviderConfig) => `search.${provider.name}.api_key`

// sameHost 比较两个地址的主机是否相同(不区分大小写);与后端判断"能否复用模型密钥"的规则一致。
const sameHost = (a: string, b: string) => {
  const host = (u: string) => {
    try {
      return new URL(u).host.toLowerCase()
    } catch {
      return ''
    }
  }
  const ha = host(a)
  return ha !== '' && ha === host(b)
}

// 思考模式未显式配置时,界面按"关闭"处理并随保存写回:模型改名或服务端默认值变化
// 不会让执行器意外切换到耗时的思考模式。
const THINKING_DEFAULT = 'disabled'

// newSpace 返回一个空白产物空间(用于「添加空间」)。
const newSpace = (): StorageSpace => ({
  name: '',
  type: 'local',
  path: '',
  period_days: 1,
  max_dirs: 30,
  sftp: { host: '', port: 22, username: '', key_path: '', host_key: '', base_dir: '' },
  ftp: { host: '', port: 21, username: '', base_dir: '', tls: false },
})

// newProvider 返回一个空白的搜索服务提供方(用于「添加提供方」)。
const newProvider = (): SearchProviderConfig => ({ type: 'deepseek', base_url: '' })

export default function Settings() {
  const [s, setS] = useState<SettingsResp | null>(null)
  const [secrets, setSecrets] = useState<string[]>([])
  const [llmKey, setLlmKey] = useState('')
  const [emailCode, setEmailCode] = useState('')
  const [emailIMAPCode, setEmailIMAPCode] = useState('')
  const [searchKeys, setSearchKeys] = useState<Record<number, string>>({})
  const [spacePasses, setSpacePasses] = useState<Record<string, string>>({})
  const [presets, setPresets] = useState<Record<string, EmailPreset>>({})
  const [testTo, setTestTo] = useState('')
  const [saving, setSaving] = useState('')
  const [testing, setTesting] = useState('')
  const toast = useToast()

  const load = () => {
    get<SettingsResp>('/api/settings')
      .then((r) => {
        setS({
          ...r,
          llm: { ...r.llm, thinking: r.llm.thinking || THINKING_DEFAULT },
          search: r.search ?? { providers: [] },
          runtime: r.runtime ?? {},
          inbox: r.inbox ?? INBOX_DEFAULTS,
          email: r.email ?? EMAIL_DEFAULTS,
        })
        setSecrets(r.secrets ?? [])
      })
      .catch((e) => toast.err(errMsg(e)))
  }
  // The provider table is loaded once: the servers of an address are prefilled
  // from it as the address is typed. The backend holds the same table.
  useEffect(() => {
    get<Record<string, EmailPreset>>('/api/settings/email/presets')
      .then(setPresets)
      .catch(() => {})
  }, [])
  useEffect(load, []) // eslint-disable-line react-hooks/exhaustive-deps

  // save 保存分区设置;表单中输入的密钥随请求体一并提交,由后端加密落库
  const save = async (section: Section) => {
    if (!s) return false
    setSaving(section)
    try {
      let body: Record<string, unknown> = { ...s[section] }
      let submittedPasswords: string[] = []
      if (section === 'llm' && llmKey.trim() !== '') {
        body.secret = llmKey
        submittedPasswords = [llmKey]
      }
      if (section === 'email') {
        // The shared code of the account and, when the receiving mailbox is
        // another one, its own code; a field left empty keeps the stored value.
        if (emailCode.trim() !== '') {
          body.secret = emailCode
          submittedPasswords = [emailCode]
        }
        if (emailIMAPCode.trim() !== '') {
          body.imap_secret = emailIMAPCode
          submittedPasswords = [...submittedPasswords, emailIMAPCode]
        }
      }
      if (section === 'search') {
        // Keys belong to endpoints: each typed key is submitted by the position of
        // its endpoint (1-based, as the cards are numbered); endpoints without a
        // typed key keep their stored one.
        const entries = searchKeyEntries()
        if (entries.length > 0) body.secrets = Object.fromEntries(entries)
        submittedPasswords = entries.map(([, v]) => v)
      }
      if (section === 'storage') {
        // 逐空间密码:非空的随本次保存提交,空值不动已存密钥
        const passEntries = Object.entries(spacePasses).filter(([, v]) => v.trim() !== '')
        if (passEntries.length > 0) body.secrets = Object.fromEntries(passEntries)
        submittedPasswords = passEntries.map(([, v]) => v)
      }
      const r = await put<MutationResult>(`/api/settings/${section}`, body)
      const m = mutationMessage(r)
      if (m.err) {
        toast.err(m.err)
        return false
      }
      toast.ok(`${SECTION_LABEL[section]}设置已保存并生效${submittedPasswords.length > 0 ? ',密钥已加密保存' : ''}`)
      if (submittedPasswords.length > 0) {
        if (section === 'llm') setLlmKey('')
        if (section === 'email') {
          setEmailCode('')
          setEmailIMAPCode('')
        }
        if (section === 'search') setSearchKeys({})
        if (section === 'storage') setSpacePasses({})
        load() // 刷新"已配置"徽标
      }
      return true
    } catch (e) {
      toast.err(errMsg(e))
      return false
    } finally {
      setSaving('')
    }
  }

  // searchKeyEntries returns the typed search keys as [position, key] pairs; a position
  // is the 1-based index of the endpoint in the list, matching the card numbering.
  const searchKeyEntries = () =>
    Object.entries(searchKeys)
      .filter(([, v]) => v.trim() !== '')
      .map(([i, v]) => [String(Number(i) + 1), v] as const)

  // test 用表单当前值做同步测试(不落库):表单密钥非空时优先使用,空则回退已保存密钥。
  // The email channel has two tests: sending a mail and logging into the mailbox.
  const test = async (kind: 'llm' | 'email' | 'emailIMAP' | 'search') => {
    if (!s) return
    setTesting(kind)
    try {
      const searchEntries = searchKeyEntries()
      const emailForm = { config: s.email, secret: emailCode, imap_secret: emailIMAPCode }
      const body =
        kind === 'llm'
          ? { config: s.llm, secret: llmKey }
          : kind === 'search'
            ? { config: s.search, ...(searchEntries.length > 0 && { secrets: Object.fromEntries(searchEntries) }) }
            : kind === 'emailIMAP'
              ? emailForm
              : { ...emailForm, to: testTo.trim() }
      const path = kind === 'emailIMAP' ? 'email/imap' : kind
      const r = await post<TestResult>(`/api/settings/${path}/test`, body)
      if (r.ok) toast.ok(r.message)
      else toast.err(r.message)
    } catch (e) {
      toast.err(errMsg(e))
    } finally {
      setTesting('')
    }
  }

  const removeSecret = async (name: string) => {
    if (!window.confirm(`删除已保存的密钥 ${name}?`)) return
    try {
      await del<MutationResult>(`/api/secrets/${encodeURIComponent(name)}`)
      toast.ok('已删除')
      load()
    } catch (e) {
      toast.err(errMsg(e))
    }
  }

  // secretRow renders one encrypted field. fallbacks are the names earlier
  // versions saved the value under: the backend still resolves them, so the field
  // counts as configured while any of them is stored.
  const secretRow = (
    name: string,
    label: string,
    placeholder: string,
    value: string,
    setValue: (v: string) => void,
    fallbacks: string[] = [],
  ) => {
    const stored = [name, ...fallbacks].filter((n) => secrets.includes(n))
    const inputId = 'secret-' + name.replace(/\./g, '-')
    return (
      <>
        <div className="field-label flex items-center gap-1.5">
          <label htmlFor={inputId} className="flex items-center gap-1.5">
            <IconKey width={13} height={13} /> {label}(加密存储)
          </label>
          {stored.length > 0 && <span className="badge badge-success ml-1">已配置</span>}
        </div>
        <div className="flex gap-2">
          <input
            className="input"
            id={inputId}
            type="password"
            placeholder={stored.length > 0 ? '已保存;输入新值可覆盖' : placeholder}
            value={value}
            onChange={(e) => setValue(e.target.value)}
          />
          {stored.length > 0 && (
            <button className="btn btn-danger shrink-0" onClick={() => stored.forEach(removeSecret)}>
              <IconTrash width={13} height={13} />
            </button>
          )}
        </div>
        <p className="field-hint">输入后随下方保存按钮一并加密保存;留空则保持已保存值</p>
      </>
    )
  }

  // ---- 邮箱表单 ----
  const updateEmail = (patch: Partial<EmailConfig>) =>
    setS((prev) => (prev ? { ...prev, email: { ...prev.email, ...patch } } : prev))
  const updateSmtp = (patch: Partial<SmtpConfig>) =>
    setS((prev) => (prev ? { ...prev, email: { ...prev.email, smtp: { ...prev.email.smtp, ...patch } } } : prev))
  const updateImap = (patch: Partial<ImapConfig>) =>
    setS((prev) => (prev ? { ...prev, email: { ...prev.email, imap: { ...prev.email.imap, ...patch } } } : prev))
  const updateReply = (patch: Partial<ReplyConfig>) =>
    setS((prev) => (prev ? { ...prev, email: { ...prev.email, reply: { ...prev.email.reply, ...patch } } } : prev))

  // The preset of the provider of the address in the form, when it is recognized.
  const preset = presets[domainOf(s?.email.address ?? '')]

  // changeAddress sets the account address and, for a recognized provider,
  // prefills the servers that were left empty (the backend does the same on save).
  const changeAddress = (address: string) => {
    const p = presets[domainOf(address)]
    setS((prev) => {
      if (!prev) return prev
      const smtp = p && prev.email.smtp.host === '' ? { ...prev.email.smtp, host: p.smtp.host, port: p.smtp.port } : prev.email.smtp
      const imap = p && prev.email.imap.host === '' ? { ...prev.email.imap, host: p.imap.host, port: p.imap.port } : prev.email.imap
      return { ...prev, email: { ...prev.email, address, smtp, imap } }
    })
  }

  // changeReceiveMailbox sets the mailbox that receives replies when it is not
  // the account: it is the Reply-To address and the login name of IMAP.
  const changeReceiveMailbox = (mailbox: string) =>
    setS((prev) =>
      prev
        ? {
            ...prev,
            email: {
              ...prev.email,
              imap: { ...prev.email.imap, username: mailbox },
              reply: { ...prev.email.reply, reply_to: mailbox },
            },
          }
        : prev,
    )

  // ---- 产物空间列表编辑 ----
  const updateSpace = (i: number, patch: Partial<StorageSpace>) => {
    setS((prev) => {
      if (!prev) return prev
      const spaces = prev.storage.spaces.map((sp, j) => (j === i ? { ...sp, ...patch } : sp))
      return { ...prev, storage: { spaces } }
    })
  }

  const addSpace = () => {
    setS((prev) => {
      if (!prev) return prev
      return { ...prev, storage: { spaces: [...prev.storage.spaces, newSpace()] } }
    })
  }

  const removeSpace = (i: number) => {
    setS((prev) => {
      if (!prev) return prev
      const sp = prev.storage.spaces[i]
      if (!window.confirm(`删除产物空间 "${sp.name || '(未命名)'}"?已关联它的订阅保存时会校验失败`)) return prev
      return { ...prev, storage: { spaces: prev.storage.spaces.filter((_, j) => j !== i) } }
    })
  }

  // ---- 搜索服务提供方列表编辑 ----
  const updateProvider = (i: number, patch: Partial<SearchProviderConfig>) => {
    setS((prev) => {
      if (!prev) return prev
      const providers = prev.search.providers.map((p, j) => (j === i ? { ...p, ...patch } : p))
      return { ...prev, search: { providers } }
    })
  }

  const addProvider = () => {
    setS((prev) => (prev ? { ...prev, search: { providers: [...prev.search.providers, newProvider()] } } : prev))
  }

  const updateSearchKey = (i: number, value: string) => setSearchKeys((prev) => ({ ...prev, [i]: value }))

  const removeProvider = (i: number) => {
    if (!window.confirm(`删除搜索服务提供方 ${i + 1}?保存后它自己的密钥会一并删除`)) return
    setS((prev) => {
      if (!prev) return prev
      return { ...prev, search: { providers: prev.search.providers.filter((_, j) => j !== i) } }
    })
    // Typed keys follow their endpoint: the positions after the removed one shift up by one.
    setSearchKeys((prev) => {
      const next: Record<number, string> = {}
      Object.entries(prev).forEach(([k, v]) => {
        const idx = Number(k)
        if (idx < i) next[idx] = v
        else if (idx > i) next[idx - 1] = v
      })
      return next
    })
  }

  const spaceCard = (sp: StorageSpace, i: number) => (
    <div key={i} className="card p-5">
      <div className="flex items-center justify-between mb-3">
        <h3 className="m-0 text-[13.5px] font-semibold">
          空间 {i + 1}
          {sp.name && secrets.includes(spacePasswordName(sp.name)) && (
            <span className="badge badge-success ml-2">密码已配置</span>
          )}
        </h3>
        <button className="btn btn-danger btn-sm" onClick={() => removeSpace(i)}>
          <IconTrash width={12} height={12} /> 删除
        </button>
      </div>
      <div className="grid md:grid-cols-2 gap-x-5">
        <div>
          <label className="field-label">空间名称(唯一,订阅按名引用)</label>
          <input className="input" placeholder="如 默认空间 / 备份空间" value={sp.name} onChange={(e) => updateSpace(i, { name: e.target.value })} />
        </div>
        <div>
          <label className="field-label">存储类型</label>
          <select className="input" value={sp.type} onChange={(e) => updateSpace(i, { type: e.target.value })}>
            <option value="local">local(本地磁盘)</option>
            <option value="sftp">sftp</option>
            <option value="ftp">ftp</option>
          </select>
        </div>
        <div>
          <label className="field-label">产物路径(相对根目录)</label>
          <input className="input" placeholder="如 products,留空为根目录" value={sp.path} onChange={(e) => updateSpace(i, { path: e.target.value })} />
          <p className="field-hint">本地磁盘实际路径 = 配置文件 storage.base_dir(绝对路径) + 本路径</p>
        </div>
        <div>
          <label className="field-label">分桶周期(天)</label>
          <input className="input" type="number" min={1} value={sp.period_days} onChange={(e) => updateSpace(i, { period_days: Number(e.target.value) })} />
          <p className="field-hint">每 N 天的产物保存到同一个以起始日期命名的子目录</p>
        </div>
        <div>
          <label className="field-label">最多保留子目录数</label>
          <input className="input" type="number" min={1} value={sp.max_dirs} onChange={(e) => updateSpace(i, { max_dirs: Number(e.target.value) })} />
          <p className="field-hint">超出后自动删除最旧的子目录</p>
        </div>
      </div>

      {sp.type === 'sftp' && (
        <div className="mt-4 grid md:grid-cols-2 gap-x-5 border-t border-line pt-4">
          <div>
            <label className="field-label">SFTP Host</label>
            <input className="input" value={sp.sftp.host} onChange={(e) => updateSpace(i, { sftp: { ...sp.sftp, host: e.target.value } })} />
          </div>
          <div>
            <label className="field-label">SFTP 端口(默认 22)</label>
            <input className="input" type="number" value={sp.sftp.port} onChange={(e) => updateSpace(i, { sftp: { ...sp.sftp, port: Number(e.target.value) } })} />
          </div>
          <div>
            <label className="field-label">用户名</label>
            <input className="input" value={sp.sftp.username} onChange={(e) => updateSpace(i, { sftp: { ...sp.sftp, username: e.target.value } })} />
          </div>
          <div>
            <label className="field-label">远端基础目录(空为登录目录)</label>
            <input className="input" value={sp.sftp.base_dir} onChange={(e) => updateSpace(i, { sftp: { ...sp.sftp, base_dir: e.target.value } })} />
          </div>
          <div>
            <label className="field-label">私钥路径(可选)</label>
            <input className="input" placeholder="服务器上的私钥文件路径" value={sp.sftp.key_path} onChange={(e) => updateSpace(i, { sftp: { ...sp.sftp, key_path: e.target.value } })} />
          </div>
          <div>
            <label className="field-label">Host Key(可选)</label>
            <input className="input" placeholder="authorized_keys 单行格式;留空不校验指纹" value={sp.sftp.host_key} onChange={(e) => updateSpace(i, { sftp: { ...sp.sftp, host_key: e.target.value } })} />
          </div>
        </div>
      )}

      {sp.type === 'ftp' && (
        <div className="mt-4 grid md:grid-cols-2 gap-x-5 border-t border-line pt-4">
          <div>
            <label className="field-label">FTP Host</label>
            <input className="input" value={sp.ftp.host} onChange={(e) => updateSpace(i, { ftp: { ...sp.ftp, host: e.target.value } })} />
          </div>
          <div>
            <label className="field-label">FTP 端口(默认 21)</label>
            <input className="input" type="number" value={sp.ftp.port} onChange={(e) => updateSpace(i, { ftp: { ...sp.ftp, port: Number(e.target.value) } })} />
          </div>
          <div>
            <label className="field-label">用户名(空按匿名)</label>
            <input className="input" value={sp.ftp.username} onChange={(e) => updateSpace(i, { ftp: { ...sp.ftp, username: e.target.value } })} />
          </div>
          <div>
            <label className="field-label">远端基础目录(空为登录目录)</label>
            <input className="input" value={sp.ftp.base_dir} onChange={(e) => updateSpace(i, { ftp: { ...sp.ftp, base_dir: e.target.value } })} />
          </div>
          <div>
            <label className="field-label">FTPS(显式 TLS)</label>
            <select className="input" value={String(sp.ftp.tls)} onChange={(e) => updateSpace(i, { ftp: { ...sp.ftp, tls: e.target.value === 'true' } })}>
              <option value="false">false</option>
              <option value="true">true</option>
            </select>
          </div>
        </div>
      )}

      {sp.type !== 'local' && sp.name && (
        <div className="mt-4">
          {secretRow(spacePasswordName(sp.name), `SFTP/FTP 登录密码(${sp.name})`, '登录密码', spacePasses[sp.name] ?? '', (v) =>
            setSpacePasses((prev) => ({ ...prev, [sp.name]: v })),
          )}
        </div>
      )}
    </div>
  )

  if (!s) return <div className="empty mt-6">加载中…</div>

  return (
    <div>
      <Section title="模型(OpenAI 兼容协议)">
        <div className="card p-5">
          <div className="grid md:grid-cols-2 gap-x-5">
            <div>
              <label className="field-label">Base URL</label>
              <input className="input" value={s.llm.base_url} onChange={(e) => setS({ ...s, llm: { ...s.llm, base_url: e.target.value } })} />
            </div>
            <div>
              <label className="field-label">模型</label>
              <input className="input" value={s.llm.model} onChange={(e) => setS({ ...s, llm: { ...s.llm, model: e.target.value } })} />
            </div>
            <div>
              <label className="field-label">温度</label>
              <input className="input" type="number" step="0.1" value={s.llm.temperature} onChange={(e) => setS({ ...s, llm: { ...s.llm, temperature: Number(e.target.value) } })} />
            </div>
            <div>
              <label className="field-label">请求超时(秒)</label>
              <input className="input" type="number" value={s.llm.timeout_sec} onChange={(e) => setS({ ...s, llm: { ...s.llm, timeout_sec: Number(e.target.value) } })} />
            </div>
            <div>
              <label className="field-label">最大循环步数</label>
              <input className="input" type="number" value={s.llm.max_step} onChange={(e) => setS({ ...s, llm: { ...s.llm, max_step: Number(e.target.value) } })} />
            </div>
            <div>
              <label className="field-label">思考模式(thinking)</label>
              <select
                className="input"
                value={s.llm.thinking ?? THINKING_DEFAULT}
                onChange={(e) => {
                  const thinking = e.target.value
                  // 思考投入只对开启的思考模式有意义,关闭时一并清空
                  setS({
                    ...s,
                    llm: { ...s.llm, thinking, reasoning_effort: thinking === 'enabled' ? s.llm.reasoning_effort : undefined },
                  })
                }}
              >
                <option value="disabled">关闭</option>
                <option value="enabled">开启</option>
                <option value="">跟随服务端默认(不下发)</option>
              </select>
              <p className="field-hint">显式下发,不依赖服务端默认值;开启后温度参数不生效</p>
            </div>
            {s.llm.thinking === 'enabled' && (
              <div>
                <label className="field-label">思考投入(reasoning_effort)</label>
                <select
                  className="input"
                  value={s.llm.reasoning_effort ?? ''}
                  onChange={(e) => setS({ ...s, llm: { ...s.llm, reasoning_effort: e.target.value || undefined } })}
                >
                  <option value="">服务端默认</option>
                  <option value="low">low</option>
                  <option value="high">high</option>
                  <option value="max">max</option>
                </select>
                <p className="field-hint">投入越高推理越充分,单步耗时与费用也越高;工具循环的每一步都会思考</p>
              </div>
            )}
          </div>

          {secretRow(LLM_KEY, '模型 API Key', 'sk-...', llmKey, setLlmKey)}

          <div className="mt-5 flex gap-2">
            <button className="btn" disabled={saving === 'llm'} onClick={() => save('llm')}>保存模型设置</button>
            <button className="btn btn-ghost" disabled={testing === 'llm'} onClick={() => test('llm')}>
              {testing === 'llm' ? '测试中…' : '测试'}
            </button>
            <span className="text-[12px] text-slate-400 self-center">
              用当前表单值发送一次真实请求(不保存);API Key 留空时使用已保存密钥
            </span>
          </div>
        </div>
      </Section>

      <Section title="搜索服务(执行时联网检索的渠道)">
        <div className="flex flex-col gap-4">
          {s.search.providers.map((p, i) => (
            <div key={i} className="card p-5" role="group" aria-label={`提供方 ${i + 1}`}>
              <div className="flex items-center justify-between mb-3">
                <h3 className="m-0 text-[13.5px] font-semibold">提供方 {i + 1}</h3>
                {/* 后端要求至少保留一个提供方:只剩一个时不提供删除 */}
                {s.search.providers.length > 1 && (
                  <button className="btn btn-danger btn-sm" onClick={() => removeProvider(i)}>
                    <IconTrash width={12} height={12} /> 删除
                  </button>
                )}
              </div>
              <div className="grid md:grid-cols-2 gap-x-5">
                <div>
                  <label className="field-label">类型</label>
                  <select className="input" value={p.type} onChange={(e) => updateProvider(i, { type: e.target.value })}>
                    <option value="deepseek">deepseek(DeepSeek 搜索)</option>
                  </select>
                </div>
                <div>
                  <label className="field-label">Base URL(API 根地址)</label>
                  <input
                    className="input"
                    placeholder="https://api.deepseek.com"
                    value={p.base_url}
                    onChange={(e) => updateProvider(i, { base_url: e.target.value })}
                  />
                </div>
              </div>
              {/* The key belongs to the endpoint itself; when its address shares the host of
                  the model service, the model API key is the last resort without a saved key. */}
              <div className="mt-4">
                {secretRow(searchKeyName(p), 'API Key', 'sk-...', searchKeys[i] ?? '', (v) => updateSearchKey(i, v))}
                <p className="field-hint">
                  未单独保存密钥时回退同类型提供方的默认密钥;
                  {sameHost(p.base_url, s.llm.base_url)
                    ? '该地址与模型服务相同,再回退模型 API Key'
                    : '该地址与模型服务不同,需要单独填写'}
                </p>
              </div>
            </div>
          ))}

          {s.search.providers.length === 0 && <div className="empty">尚无搜索提供方,请先添加</div>}
        </div>
        <div className="mt-4 flex gap-2 items-center flex-wrap">
          <button className="btn btn-ghost" onClick={addProvider}>+ 添加提供方</button>
          <button className="btn" disabled={saving === 'search'} onClick={() => save('search')}>保存搜索设置</button>
          <button className="btn btn-ghost" disabled={testing === 'search'} onClick={() => test('search')}>
            {testing === 'search' ? '测试中…' : '测试'}
          </button>
          <span className="text-[12px] text-slate-400 self-center">
            用当前表单值发送一次最小查询(不保存);密钥留空时使用已保存密钥
          </span>
        </div>
        <p className="field-hint mt-2">至少保留一个提供方;有多个时按顺序尝试,前者不可用时顺延到下一个</p>
      </Section>

      <Section title="站内信">
        <div className="card p-5" role="group" aria-label="站内信">
          <div className="flex items-start gap-2 text-[13px]">
            <input
              id="inbox-enabled"
              type="checkbox"
              className="check mt-0.5"
              checked={s.inbox.enabled}
              onChange={(e) => setS({ ...s, inbox: { enabled: e.target.checked } })}
            />
            <div>
              <label htmlFor="inbox-enabled" className="cursor-pointer">启用站内信</label>
              <p className="mt-1 mb-0 text-[12px] leading-relaxed text-ghost">
                报告写入订阅关联的产物空间,在「产物空间」页在线查看;不需要服务器和账号。可与邮箱同时启用。
              </p>
            </div>
          </div>
          <div className="mt-5 flex gap-2 items-center">
            <button className="btn" disabled={saving === 'inbox'} onClick={() => save('inbox')}>保存站内信设置</button>
            {!s.inbox.enabled && !s.email.enabled && (
              <span className="text-[12px] text-bad">站内信与邮箱至少开启一个</span>
            )}
          </div>
        </div>
      </Section>

      <Section title="邮箱">
        <div className="card p-5" role="group" aria-label="邮箱">
          <div className="flex items-start gap-2 text-[13px]">
            <input
              id="email-enabled"
              type="checkbox"
              className="check mt-0.5"
              checked={s.email.enabled}
              onChange={(e) => updateEmail({ enabled: e.target.checked })}
            />
            <div>
              <label htmlFor="email-enabled" className="cursor-pointer">启用邮箱渠道</label>
              <p className="mt-1 mb-0 text-[12px] leading-relaxed text-ghost">
                开启后报告由这个邮箱账号发送给各订阅的推送目标;同一个账号也用来接收回信。
              </p>
            </div>
          </div>

          <div className="mt-4 grid md:grid-cols-2 gap-x-5 border-t border-line pt-4">
            <div>
              <label className="field-label" htmlFor="email-address">邮箱地址</label>
              <input
                id="email-address"
                className="input"
                placeholder="bot@qq.com"
                value={s.email.address}
                onChange={(e) => changeAddress(e.target.value)}
              />
              <p className="field-hint">
                {preset
                  ? `已识别为 ${preset.name},服务器地址已按常用配置填写,可修改`
                  : '发件地址,也是发信与收信的登录名;常见邮箱按地址自动填写服务器'}
              </p>
            </div>
            <div>{secretRow(EMAIL_KEY, '邮箱授权码', '邮箱授权码(发信与收信共用)', emailCode, setEmailCode, EMAIL_KEY_FALLBACKS)}</div>
          </div>

          <div className="mt-4 grid md:grid-cols-2 gap-x-5">
            <div>
              <label className="field-label" htmlFor="smtp-host">SMTP Host</label>
              <input
                id="smtp-host"
                className="input"
                placeholder="smtp.qq.com"
                value={s.email.smtp.host}
                onChange={(e) => updateSmtp({ host: e.target.value })}
              />
            </div>
            <div>
              <label className="field-label" htmlFor="smtp-port">SMTP 端口(465 隐式 TLS / 587 STARTTLS)</label>
              <input
                id="smtp-port"
                className="input"
                type="number"
                value={s.email.smtp.port}
                onChange={(e) => updateSmtp({ port: Number(e.target.value) })}
              />
            </div>
            <div>
              <label className="field-label" htmlFor="smtp-username">SMTP 登录名(可选)</label>
              <input
                id="smtp-username"
                className="input"
                placeholder="留空则使用邮箱地址"
                value={s.email.smtp.username ?? ''}
                onChange={(e) => updateSmtp({ username: e.target.value })}
              />
            </div>
            <div>
              <label className="field-label" htmlFor="smtp-ssl">SMTP 隐式 TLS(ssl)</label>
              <select
                id="smtp-ssl"
                className="input"
                value={s.email.smtp.ssl === null || s.email.smtp.ssl === undefined ? 'auto' : String(s.email.smtp.ssl)}
                onChange={(e) => {
                  const v = e.target.value
                  updateSmtp({ ssl: v === 'auto' ? null : v === 'true' })
                }}
              >
                <option value="auto">自动(按端口判断)</option>
                <option value="true">true</option>
                <option value="false">false</option>
              </select>
            </div>
          </div>

          <div className="mt-5 border-t border-line pt-4">
            <div className="flex items-start gap-2 text-[13px]">
              <input
                id="reply-enabled"
                type="checkbox"
                className="check mt-0.5"
                checked={s.email.reply.enabled}
                onChange={(e) => updateReply({ enabled: e.target.checked })}
              />
              <div>
                <label htmlFor="reply-enabled" className="cursor-pointer">启用邮件回信深研</label>
                <p className="mt-1 mb-0 text-[12px] leading-relaxed text-ghost">
                  收到推送邮件后,在原邮件会话里回信并写明想深入了解什么;InfoSentinel 轮询收件箱,
                  围绕你关注的内容深入调研,再在同一会话中回信。只处理推送目标收件人发来的回信。
                </p>
              </div>
            </div>
            {s.email.reply.enabled && !s.email.enabled && (
              <p className="mt-3 text-[12.5px] text-bad">回信深研需要真实邮件:请先启用邮箱渠道</p>
            )}
            {s.email.reply.enabled && (
              <>
                <div className="mt-4 grid md:grid-cols-2 gap-x-5">
                  <div>
                    <label className="field-label" htmlFor="imap-host">IMAP Host</label>
                    <input
                      id="imap-host"
                      className="input"
                      placeholder="imap.qq.com"
                      value={s.email.imap.host}
                      onChange={(e) => updateImap({ host: e.target.value })}
                    />
                  </div>
                  <div>
                    <label className="field-label" htmlFor="imap-port">IMAP 端口(993 隐式 TLS / 143 STARTTLS)</label>
                    <input
                      id="imap-port"
                      className="input"
                      type="number"
                      value={s.email.imap.port}
                      onChange={(e) => updateImap({ port: Number(e.target.value) })}
                    />
                  </div>
                  <div>
                    <label className="field-label" htmlFor="imap-ssl">IMAP 隐式 TLS(ssl)</label>
                    <select
                      id="imap-ssl"
                      className="input"
                      value={s.email.imap.ssl === null || s.email.imap.ssl === undefined ? 'auto' : String(s.email.imap.ssl)}
                      onChange={(e) => {
                        const v = e.target.value
                        updateImap({ ssl: v === 'auto' ? null : v === 'true' })
                      }}
                    >
                      <option value="auto">自动(按端口判断)</option>
                      <option value="true">true</option>
                      <option value="false">false</option>
                    </select>
                  </div>
                  <div>
                    <label className="field-label" htmlFor="reply-poll">轮询间隔(秒,最少 15)</label>
                    <input
                      id="reply-poll"
                      className="input"
                      type="number"
                      value={s.email.reply.poll_interval_sec}
                      onChange={(e) => updateReply({ poll_interval_sec: Number(e.target.value) })}
                    />
                  </div>
                  <div>
                    <label className="field-label" htmlFor="reply-max-step">深研步数上限</label>
                    <input
                      id="reply-max-step"
                      className="input"
                      type="number"
                      value={s.email.reply.max_step}
                      onChange={(e) => updateReply({ max_step: Number(e.target.value) })}
                    />
                    <p className="field-hint">一封回信最多允许模型调用多少步工具(搜索 / 深读);越大调研越深,耗时与花费也越高</p>
                  </div>
                </div>
                <details className="mt-4">
                  <summary className="text-[12.5px] cursor-pointer">收信邮箱与上面的账号不同(高级)</summary>
                  <div className="mt-3 grid md:grid-cols-2 gap-x-5">
                    <div>
                      <label className="field-label" htmlFor="reply-mailbox">收信邮箱地址</label>
                      <input
                        id="reply-mailbox"
                        className="input"
                        placeholder="留空则与上面的邮箱相同"
                        value={s.email.reply.reply_to ?? ''}
                        onChange={(e) => changeReceiveMailbox(e.target.value)}
                      />
                      <p className="field-hint">报告邮件会带上 Reply-To,回信发到这个地址;它同时作为收信的登录名</p>
                    </div>
                    <div>{secretRow(EMAIL_IMAP_KEY, '收信邮箱授权码', '仅当与上面的授权码不同时填写', emailIMAPCode, setEmailIMAPCode)}</div>
                  </div>
                </details>
              </>
            )}
          </div>

          <div className="mt-5 flex gap-2 items-center flex-wrap">
            <button className="btn" disabled={saving === 'email'} onClick={() => save('email')}>保存邮箱设置</button>
            <button className="btn btn-ghost" disabled={testing === 'email'} onClick={() => test('email')}>
              {testing === 'email' ? '测试中…' : '测试发信'}
            </button>
            <input
              className="input max-w-56"
              placeholder="测试收件人(可选)"
              value={testTo}
              onChange={(e) => setTestTo(e.target.value)}
            />
            <button className="btn btn-ghost" disabled={testing === 'emailIMAP'} onClick={() => test('emailIMAP')}>
              {testing === 'emailIMAP' ? '测试中…' : '测试收信'}
            </button>
            <span className="text-[12px] text-slate-400 self-center">
              用当前表单值同步测试(不保存):发信真实发送一封邮件,收信登录收件箱;授权码留空时使用已保存密钥
            </span>
          </div>
        </div>
      </Section>

      <Section title="产物空间(可配置多个;订阅按名关联其一)">
        <div className="flex flex-col gap-4">
          {s.storage.spaces.map((sp, i) => spaceCard(sp, i))}
        </div>
        <div className="mt-4 flex items-center gap-3">
          <button className="btn btn-ghost" onClick={addSpace}>+ 添加产物空间</button>
          <button className="btn" disabled={saving === 'storage'} onClick={() => save('storage')}>保存产物空间设置</button>
          <span className="text-[12px] text-ghost">全部空间一起保存;订阅在订阅管理中按名称关联其中一个空间</span>
        </div>
      </Section>

      <Section title="Web 管理界面">
        <div className="card p-5">
          <label className="flex items-center gap-2 text-[13px]">
            <input
              type="checkbox"
              className="check"
              checked={s.server.enabled !== false}
              onChange={(e) => setS({ ...s, server: { ...s.server, enabled: e.target.checked } })}
            />
            启用管理界面
          </label>
          <label className="field-label">监听地址</label>
          <input className="input max-w-sm" value={s.server.addr} onChange={(e) => setS({ ...s, server: { ...s.server, addr: e.target.value } })} />
          <p className="field-hint">默认仅监听本机;修改后需重启服务生效</p>
          <div className="mt-5">
            <button className="btn" disabled={saving === 'server'} onClick={() => save('server')}>保存界面设置</button>
          </div>
        </div>
      </Section>

      <Section title="运行参数">
        <div className="card p-5">
          <label className="field-label">调度时区(IANA 名称)</label>
          <input
            className="input max-w-sm"
            placeholder="留空使用服务所在机器的本地时区"
            value={s.runtime.timezone ?? ''}
            onChange={(e) => setS({ ...s, runtime: { ...s.runtime, timezone: e.target.value } })}
          />
          <p className="field-hint">订阅的 cron 表达式按该时区解释,如 Asia/Shanghai;保存后调度立即按新时区重建</p>
          <div className="mt-5">
            <button className="btn" disabled={saving === 'runtime'} onClick={() => save('runtime')}>保存运行参数</button>
          </div>
        </div>
      </Section>
    </div>
  )
}
