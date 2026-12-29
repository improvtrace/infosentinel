# InfoSentinel 执行计划(二):回信深研、搜索接入点与投递渠道

- 日期:2026-12-29
- 依据:与前一份[执行计划](execution-plan.md)并行推进的小周期。本文只写做什么、什么顺序、怎么验证;各阶段开头记录已确认的定义与决定。
- 范围:从工作区现状(提交 `5df504e` 加未提交的回信功能)到两个优化点落地。
- 约定:规模与检查沿用前一份(S 约半天到一天,M 约两到三天,L 约五到七天;每个任务结束前 `make check` 通过)。文档中文;代码注释、日志、错误与测试英文(见 AGENTS.md)。

## 0. 总览

| 阶段 | 目标 | 完成后的可见变化 | 规模 | 门禁 |
|---|---|---|---|---|
| 0 准备 | 分支、基线提交、修数据竞争 | `make test` 不再偶发失败 | S | 无 |
| 1 搜索服务按接入点配置 | 每个接入点各自的密钥 | 每个提供方卡片有自己的密钥框 | S 到 M | 无 |
| 2 投递配置按渠道重组 | 站内信 / 邮箱两个配置块 | 设置页两个分区;填地址和授权码即可用邮箱 | L | 邮箱往返(需你的邮箱) |
| 3 搜索备用类型 | 门禁后接入一个备用类型 | 主类型失败时自动顺延 | M(门禁后) | 搜索门禁(需你的密钥) |

排序上的三个取舍:

1. **数据竞争最先修。** 后面每个阶段的验证都要跑 `make test`,先让它稳定。
2. **搜索密钥先于投递重组。** 改动小且自包含,先落地一个可验证的小阶段。
3. **备用类型放最后。** 选谁取决于门禁测试,需要你的密钥,与前两阶段解耦。

任务依赖:

```
阶段 0 ─ 阶段 1 ─ 阶段 2 ─ 邮箱往返验证(需你配合)
                └─────────────── 阶段 3 ─ 搜索门禁(需你配合)
```

分支与提交:一个分支 `stage2-reply-channels`(沿用 `stage1-search-backend` 的命名惯例)。回信功能和两个优化点依赖同一批未提交改动,所以放一个分支,每个阶段一次提交,共 4 次:

1. `feat: 新增邮件回信深研`(回信功能现状,附带本计划)
2. `fix: 修复 fetchStories 的数据竞争`
3. `feat: 搜索服务密钥按接入点配置`
4. `feat!: 投递配置按渠道重组为站内信 / 邮箱`

是否合并、何时合并由你决定。

## 1. 阶段 0:准备(S)

| 编号 | 任务 | 主要改动位置 | 验证方式 |
|---|---|---|---|
| 0.1 | 建分支并提交回信功能现状 | git | 提交后工作区干净 |
| 0.2 | 修复 `fetchStories` 的数据竞争 | `backend/pkg/tools/trending.go`,循环内的判断加锁 | 150 次压力运行不再报 race |
| 0.3 | 把本计划写入文档 | `.docs/execution-plan-2.md` | — |

## 2. 阶段 1:搜索服务按接入点配置(S 到 M)

已确认的定义:

- **搜索服务**是一个能力(`search_web` 工具),配置为一条有序的接入点列表,前者失败顺延。
- **接入点** = 类型 + 地址 + 密钥,三者构成一个完整条目;密钥属于接入点,不属于类型。
- **类型**只决定协议实现。新增类型是代码级扩展,不是配置项;同一类型可以配多个接入点。
- **复用模型密钥**只是便利:接入点没填密钥、且地址与模型服务同主机时,才回退到 `llm.api_key`。
- 现在的链只在出错时才顺延;第二个类型的作用是容灾,以及主力失败时的索引替换。

| 编号 | 任务 | 主要改动位置 | 验证方式 |
|---|---|---|---|
| 1.1 | 接入点标识与校验 | `repository/model.go`:`SearchProviderConfig.Name`,系统生成、不展示(`<类型>`、`<类型>-2`…),唯一且字符集受限 | `model_test.go` |
| 1.2 | 密钥三级回退 | `config/resolver.go`:专属 `search.<标识>.api_key` → 同类型默认 `search.<类型>.api_key`(旧库密钥零迁移) → 同主机 `llm.api_key` | `resolver_test.go` |
| 1.3 | 保存与测试接口 | `server/server.go`:`PUT /api/settings/search` 附 `secrets{序号: 密钥}`(兼容旧 `secret`),落库补全标识后的配置,清理被删接入点的专属密钥;`POST /api/settings/search/test` 附 `secrets` | 假仓库单测 |
| 1.4 | 搜索链与预检 | `runner/search.go` 改为按序号覆盖密钥;`preflight.go` 检查项按接入点标识命名 | `search_test.go`、`preflight_test.go` |
| 1.5 | 界面 | `Settings.tsx`:每个提供方卡片内密钥框,徽标按接入点;删除确认提示密钥一并删除 | e2e `tests/settings.e2e.ts`(改写 1 条、新增 1 条) |
| 1.6 | 文档 | `configuration.md` 新增 search 小节与密钥表一行;`development.md`;`architecture.md` | — |

## 3. 阶段 2:投递配置按渠道重组(L)

已确认的决定:两个渠道独立开关、可同时开启;一个授权码共用,收信邮箱不同时才单独填;按邮箱域名预填服务器;订阅模型本次不动。

新结构:

```
站内信 inbox  { enabled }
邮箱   email  { enabled, address,
                smtp  { host, port, ssl, username? },
                imap  { host, port, ssl, username? },
                reply { enabled, poll_interval_sec, max_step, reply_to? } }
```

- 常见路径只填两项:邮箱地址 + 授权码。`smtp.username` / `imap.username` 留空即用 `address`;`reply.reply_to`、`imap.username` 和单独的 IMAP 授权码只在收信邮箱与发件邮箱不同时填。
- 密钥:`email.password`(发信收信共用)、`email.imap.password`(可选覆盖)。解析顺序:表单值 → `email.imap.password`(仅收信) → `email.password` → 旧版 `smtp.password`。
- 投递规则:`inbox.enabled` 且订阅关联了产物空间 → 每次运行写一份;`email.enabled` → 向每个推送目标发信。两者可同时生效;至少开启一个,一次运行两者都没发生投递时报错。
- 回信深研:`email.reply.enabled` 要求 `email.enabled`。
- 服务器预填:`pkg/mailbox/presets.go` 一张表,按邮箱域名匹配,只填空字段,可改;识别不到就手填。表的唯一来源在 Go,前端经 `GET /api/settings/email/presets` 取用做实时预填。
- 旧库兼容:没有 `email` 行但有旧 `mailer` 行时映射(`smtp` → `email.enabled`,`address` = `smtp.from`;两种旧模式都置 `inbox.enabled = true`,保持归档行为)。`inbound` 块从未发布,直接被新结构取代。

| 编号 | 任务 | 主要改动位置 | 验证方式 |
|---|---|---|---|
| 2.1 | 模型与旧库兼容 | `model.go`:`InboxConfig`、`EmailConfig`、`ReplyConfig`,`finalize` 补端口 / 轮询 / 步数并套用预填,校验加交叉规则;`data/config.go` 读 `inbox` / `email`,没有 `email` 行时映射旧 `mailer` 行 | `model_test.go`;data 包回读测试 |
| 2.2 | 密钥 | `resolver.go`:`EmailPassword` / `EmailIMAPPassword`,回退旧 `smtp.password` | `resolver_test.go` |
| 2.3 | 服务器预填表 | `pkg/mailbox/presets.go`:按邮箱域名匹配,只填空字段;逐条核对官方帮助页 | `presets_test.go` |
| 2.4 | 投递 | `pusher/pusher.go` 去掉 `Mode` 分支,站内信写入与 SMTP 发信拆开;`runner/runner.go`:站内信每次运行写一份 + 邮箱逐目标发,两者都没投递时报错 | `pusher_test.go`、runner 测试 |
| 2.5 | 收信与深研 | `inbound/receiver.go`、`agent/research.go`、`runner/reply.go`、`preflight.go`(检查项改名「邮箱(收信)」)改用 `Email` | 各包既有测试迁移 |
| 2.6 | API | `server.go`、`provider.go`:`PUT /api/settings/inbox`、`PUT /api/settings/email`(附 `secret` / `imap_secret`)、`POST /api/settings/email/test`、`POST /api/settings/email/imap/test`、`GET /api/settings/email/presets`;概览的 `mailer_type` 改为 `channels` | `probe` 输出;curl 冒烟 |
| 2.7 | 界面 | `types.ts`、`Settings.tsx`(「站内信」「邮箱」两个分区)、「Console.tsx」、「Dashboard.tsx」;`make frontend` | e2e `tests/email.e2e.ts`(替换 `inbound.e2e.ts`) |
| 2.8 | 文档 | `configuration.md`、`architecture.md`、`development.md`、`README.md` | — |

## 4. 阶段 3:搜索备用类型(M,门禁后)

选型结论:主力保留 DeepSeek;国内备用在元宝搜索与百度 AI 搜索之间由门禁决定;海外补充先测 Keenable(免费额度大,支持时间过滤),不过关再看 Tavily 或 Brave。

| 编号 | 任务 | 主要改动位置 | 验证方式 |
|---|---|---|---|
| 3.1 | 门禁脚本 | 临时脚本,不入库:用现有主题各生成 20 条查询,对候选(元宝搜索、百度 AI 搜索、Keenable)各跑一遍,输出结果供你判断相关性和可达性;密钥从环境变量读 | 需要你的密钥和网络 |
| 3.2 | 实现选定的类型 | `pkg/search/` 新增实现:REST 客户端、参数映射(query、条数、`time_range`)、结果归一化;设置页类型下拉加选项 | httptest;预检和「测试」自动覆盖 |

## 5. 不在本次范围

- 链的合并模式(并行查询后去重),即让备用类型的独家内容平时也能搜到。
- 对话内形态的类型(百炼 `enable_search`、方舟插件、OpenRouter、OpenAI / Anthropic / Gemini 内置工具)。
- 订阅免关联推送目标(纯站内信的订阅仍必须关联至少一个推送目标)。
- 纵向搜索(知乎开放平台)。

## 6. 验证

- 每个任务结束前 `make check`;基线上已红的包(`cmd/infosentinel`、`pkg/page`、`pkg/search`)保持原样,它们的测试断言仍是旧中文文案。
- 阶段 1、2:Go 单测加 `-race`;`make frontend`;e2e 在隔离临时库上跑,每条按 `file:line` 单跑两遍。
- 旧库兼容:临时库写入旧 `mailer` 行和 `smtp.password`,启动后映射正确、发信解析到旧密钥。
- 两处门禁需要你配合:阶段 2 结束后的真实邮箱往返;阶段 3 的搜索门禁。

## 7. 需要你配合的点

- 自动化验证一律用隔离临时库和临时主密钥,不动开发库。
- 阶段 2 完成后,开发库里旧的 `inbound` 行和 `imap.password` 不再读取,需要在「邮箱」里重填一次。
- 阶段 3 需要候选平台的密钥。
