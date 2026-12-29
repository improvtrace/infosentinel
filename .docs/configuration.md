# InfoSentinel 配置参考

## 两种配置,各司其职

| | 位置 | 内容 | 修改方式 |
|---|---|---|---|
| 引导配置 | `config.yaml`(安装后为 `<PREFIX>/config/config.yaml`) | `database.path`、`log.path`、`log.level`、`storage.base_dir`、`state_dir` | 编辑文件后重启 |
| 业务配置 | SQLite(`database.path`) | topics / targets / subscriptions / llm / inbox / email / server / storage / search / runtime | **Web 管理界面**,保存即生效 |

分层原则:**引导配置只放部署路径,业务配置只放业务语义**。
业务配置不读环境变量,Web 界面是唯一修改入口;唯一的例外是加密主密钥
`INFOSENTINEL_ENCRYPT_KEY`(见下文敏感数据)。

> 数据库首次初始化(`infosentinel migrate` 或首次启动执行迁移)时写入**内置默认配置**
> (4 个内置主题、1 个 email 目标、1 条关联全部主题的每日订阅「情报日报」,投递类型为站内信)。
> 默认值集中在 init 迁移 SQL(`backend/internal/repository/migrate/migrations/`)中,
> 业务配置的类型定义在 `backend/internal/repository/model.go` —— `config` 包只有引导配置。

## 引导配置(config.yaml)

路径相对工作目录,默认统一收在 `.tests/` 下(运行时依赖与输出);部署环境按需修改:

```yaml
database:
  path: ".tests/data/infosentinel.db"   # SQLite 文件,业务配置唯一事实源
log:
  path: ".tests/logs/infosentinel.log"  # 文本日志(一行一条,同步输出到 stdout)
  level: "INFO"                         # DEBUG / INFO / WARN / ERROR
storage:
  base_dir: ".tests/artifacts"          # 产物空间本地磁盘根目录(推荐绝对路径)
state_dir: ".tests/data/state"          # 运行时状态(采集去重记录,<topic>.json)
```

## 业务配置字段(均在 Web 界面维护)

### 采集工具(无全局配置)

采集信息源没有全局配置:五个内置工具常驻,由模型按主题指令调用,
RSS 地址、筛选阈值等直接写在主题 prompt 里、经工具参数传入:

| 工具 | 参数 | 内置默认 |
|---|---|---|
| `fetch_rss` | `url`(RSS/Atom 源地址) | 时间窗 48h,单次 ≤15 条 |
| `fetch_webpage` | `url`(网页地址)、`max_chars`(可选) | 正文截断 4000 字符;`max_chars` 最高 20000,供深读长文 |
| `fetch_hackernews` | `min_points` / `top_n`(可选) | 50 分 / 15 条 |
| `fetch_github_trending` | `language`(可选) | 前 10 个仓库 |
| `search_web` | `query`、`time_range`(d/w/m/a) | 区域 cn-zh,≤8 条;`a` 不限时间,查背景资料时用 |

采集通用参数(HTTP 超时 20s、URL 去重保留 7 天等)为
`backend/pkg/tools` 的内置常量,不提供配置。

> 历史版本的 `sources` 设置段(公用数据源池)已移除,旧库中残留的该设置行
> 启动时自动删除;去重状态目录 `state_dir` 此前也已移到引导配置 `config.yaml`。

### topics — 主题

`name`(唯一标识)+ `prompt`(agent 指令:关注什么、如何取舍、报告怎么写)。

### targets — 推送目标

`name`、`type`(当前仅 `email`)、`to`(收件邮箱)、`subject_prefix`(默认 `[InfoSentinel]`)。

### subscriptions — 订阅

`name`(订阅的唯一标识,产物文件与运行记录按它命名)、`topics[]`(引用主题,**可多个**,
订阅与主题多对多:一个主题可被多个订阅引用)、`synthesis`(合成提示词:多主题各自采集后
按它合并为一份报告,新建为空时回填内置默认值 —— 默认要求输出 HTML 正文片段;
正文为 Markdown 时推送前自动转换,HTML 片段则直通渲染)、`cron`(单个 cron 五段表达式)、
`targets[]`(引用目标,可多选)、`space`(引用产物空间,**单个**;空 = 不写产物空间)。
订阅 = 名称 + 多主题(合并为一份报告)+ cron + 推送目标 + 产物空间,在侧边栏「订阅管理」维护。

### llm — 模型(OpenAI 兼容)

| 字段 | 默认值 | 说明 |
|---|---|---|
| `base_url` | `https://api.deepseek.com` | 智谱 `https://open.bigmodel.cn/api/paas/v4`、OpenAI `https://api.openai.com/v1`、方舟 `https://ark.cn-beijing.volces.com/api/v3` |
| `model` | `deepseek-flash` | 模型名;`deepseek-chat` / `deepseek-reasoner` 是已停用的旧名(2026-04-24 公告) |
| `reasoning_effort` | `high` | 思考强度:`low` / `high` / `max`;思考模式始终开启并显式下发,旧库空值加载时补默认值 |
| `timeout_sec` / `max_step` | 300 / 25 | 单次模型请求超时(秒,仅作用于单次请求,整轮任务无额外总超时)/ agent 最大循环步数:一步 = 一个图节点,每轮工具调用占 2 步(模型 + 工具),25 ≈ 12 轮;预算耗尽时自动收尾产出报告,不会失败 |

不暴露 `temperature` 与 `thinking` 开关:思考模式下温度不生效,而思考对工具循环质量的影响远大于采样温度;
两者由程序固定(`thinking: enabled`),只保留思考强度一个调节项。代价是 OpenAI 官方端点不认识 `thinking`
字段(请求会被拒绝),该端点本就不支持这套参数。思考开启后每一步都会推理,耗时与费用明显高于关闭状态;
日常采集可把强度调到 `low`。

结构化输出(索引计划、意图分组)通过 `response_format: json_object`(JSON Output)取得;服务端不认识
该参数时自动退回纯提示词。旧名模型 `deepseek-chat` 的种子库升级到新版后需要在「全局设置」里把模型改为
`deepseek-flash`。

API Key 不在模型配置里:在「配置 → 全局设置」中填写并加密保存(名称 `llm.api_key`)。

### search — 搜索服务(执行时联网检索的渠道)

`search_web` 工具背后的能力,配置为一条有序的**接入点**列表:前一个出错时顺延到下一个,每次运行重新构建
(熔断按运行计)。一个接入点 = 类型 + 地址 + 密钥,密钥属于接入点自己。

| 字段 | 默认值 | 说明 |
|---|---|---|
| `providers[].type` | `deepseek` | 接入点类型,只决定协议实现;当前仅支持 DeepSeek 搜索 API |
| `providers[].base_url` | `https://api.deepseek.com` | 该接入点的 API 根地址 |
| `providers[].name` | 系统生成 | 接入点的稳定标识,保存时由服务生成(`<类型>`、`<类型>-2`…),界面不展示;密钥按它命名 |

规则:

- **密钥按接入点保存**,名称 `search.<标识>.api_key`,在「全局设置 → 搜索服务」每个提供方卡片里填写。
  删除提供方时它自己的密钥一并删除。
- **解析顺序**:接入点自己的密钥 → 同类型的默认密钥 `search.<类型>.api_key` → 接入点与模型服务同主机时回退 `llm.api_key`。
  第一个接入点的标识就是类型名,所以旧版按类型保存的密钥不用重新录入;同类型的其他接入点在没填密钥时仍共用它。
- **缺密钥的接入点**在构建搜索链时被跳过并记入日志,不阻止运行;全部被跳过时 `search_web` 返回错误,模型会换其他渠道。
- 旧库没有 `search` 设置段或提供方列表为空时补内置默认值(一个 DeepSeek 接入点)。
- 现在的链只在出错时才顺延:第二个接入点的作用是容灾,以及主力失败时的索引替换。

### inbox — 站内信

站内信渠道:报告写入订阅关联的产物空间,在「产物空间」页在线查看;不需要服务器和账号。

| 字段 | 默认值 | 说明 |
|---|---|---|
| `enabled` | `true` | 渠道开关。订阅关联了产物空间时,每次运行写一份(不再按推送目标数重复写) |

### email — 邮箱

邮箱渠道:一个邮箱账号,经 SMTP 把报告发给各订阅的推送目标;同一账号也用来接收回信、做回信深研。

| 字段 | 默认值 | 说明 |
|---|---|---|
| `enabled` | `false` | 渠道开关。开启后报告发给订阅的每个 email 推送目标;可与站内信同时开启,两者至少开一个 |
| `address` | — | 邮箱账号:发件地址,也是 SMTP / IMAP 的默认登录名;必须是单个地址 |
| `smtp.host` / `port` | — / 465 | 发信服务器;启用邮箱时 host 必填(常见邮箱按地址自动填写) |
| `smtp.ssl` | 按端口 | 465 隐式 TLS;587 配 `false`(STARTTLS) |
| `smtp.username` | — | 发信登录名,留空即 `address`(登录名与地址不同的企业邮箱才需要) |
| `imap.host` / `port` | — / 993 | 收信服务器;启用回信深研时 host 必填(常见邮箱按地址自动填写) |
| `imap.ssl` | 按端口 | 993 隐式 TLS;143 配 `false`(STARTTLS)。服务器不支持 STARTTLS 时拒绝登录,不发送明文密码 |
| `imap.username` | — | 收信登录名,留空即 `address`;收信邮箱是另一个账号时填写 |
| `reply.enabled` | `false` | 回信深研开关。要求邮箱渠道已开启 |
| `reply.poll_interval_sec` | 60 | 收件箱轮询间隔(秒,最少 15) |
| `reply.max_step` | 30 | 一封回信的调研步数上限(1–100),口径同 `llm.max_step`(30 ≈ 15 轮工具调用);越大调研越深,耗时与花费也越高;预算耗尽时自动收尾产出报告,不会失败 |
| `reply.reply_to` | — | 回信接收地址;仅当收信邮箱与发件邮箱不同时填写,报告邮件会带上 `Reply-To` |

常见路径只填两项:邮箱地址 + 授权码。服务按下表的域名识别服务商并预填 SMTP / IMAP 服务器,只填空字段,
预填值可以改;识别不到的域名手填服务器。预填表在 `backend/pkg/mailbox/presets.go`,经
`GET /api/settings/email/presets` 提供给界面:QQ / foxmail、网易 163 / 126 / yeah / 188、腾讯企业邮、
阿里云邮箱、移动 139、电信 189、新浪、Gmail、iCloud。企业自定义域名无法按域名识别;
Microsoft 账号(Outlook / Microsoft 365)已停用密码登录,不在表内。

收到推送邮件后,直接在原邮件会话里回信并写明想深入了解什么:InfoSentinel 轮询收件箱,
把回信关联到它所回答的那份报告,围绕你关注的内容做一次深入调研,再在同一会话里回信。
回信开头复述你的问题,正文是调研报告;对调研回信再次回信可以继续追问。

规则:

- **投递**:站内信开启且订阅关联了产物空间 → 每次运行写一份;邮箱开启 → 向每个推送目标发信。
  一次运行两者都没发生投递时(站内信开着但订阅没有关联空间,邮箱也关着)按失败处理。
- **谁能触发回信深研**:只处理发件地址等于某个 email 推送目标收件人的回信;其他来信保持未读、不做任何处理。
  收信邮箱可以就是你自己收报告的邮箱,无关邮件的已读状态不会被改动。
- **关联方式**:只认回信的 `In-Reply-To`,且必须对应 InfoSentinel 发出的某封邮件;关联不上的来信忽略。
  升级前发出的旧报告邮件没有 `Message-ID` 编码,对它们的回信无法关联(重新推送一份即可)。
- **处理时机**:调研完成(成功或失败)后才把回信标记为已读;服务中途重启时未完成的回信在下次启动后重新处理。
- **记录**:调研在原订阅的运行历史里新增一条触发方式为「回信」的记录,含你的提问与报告;
  订阅关联了产物空间时同时归档一份。
- **空回信**:没有写任何内容的回信,按「对整份报告做进一步调研」处理。
- **不支持**:POP3;已禁用密码登录的邮箱(如 Microsoft 365)。QQ 邮箱的 IMAP 要求客户端先发送 ID 命令,已内置处理。

> 授权码不在渠道配置里:在「配置 → 全局设置 → 邮箱」中填写并加密保存(名称 `email.password`,发信与收信共用;
> 收信邮箱是另一个账号时可另填 `email.imap.password`)。

### storage — 产物空间(可配置多个)

`spaces[]` 为产物空间列表,可同时配置多个;订阅按 `name` 引用其中一个,站内信报告
写入订阅关联的那个空间。产物引用路径采用 DSN 格式:`类型://空间名/分桶/文件名`
(如 `local://默认空间/2026-11-11/world-situation-20261111-080000.html`),记入运行记录的
产物路径列。每个空间的字段:

| 字段 | 默认值 | 说明 |
|---|---|---|
| `name` | — | 空间唯一标识,订阅按名引用 |
| `type` | `local` | `local`(本地磁盘)/ `sftp` / `ftp`,驱动实现见 `backend/pkg/storage` |
| `path` | `""` | 产物路径(相对根目录;本地实际路径 = `storage.base_dir` + 本路径) |
| `period_days` / `max_dirs` | 1 / 30 | 每 m 天的产物存入同一分桶子目录(以起始日期命名),最多保留 n 个,超出删最旧 |
| `sftp.host/port/username` | — | SFTP 连接;`key_path` 私钥可选,`host_key` 指纹校验可选,`base_dir` 远端基础目录 |
| `ftp.host/port/username` | — | FTP 连接;`base_dir` 远端基础目录,`tls` 启用 FTPS(显式 TLS) |

SFTP/FTP 登录密码在「配置 → 全局设置」逐空间填写并加密保存(名称 `storage.<空间名>.password`;
本地驱动或私钥登录无需密码)。旧库只有全局 `storage.password` 时自动回退,升级无需重录。
旧版单空间扁平 storage 配置在升级后首次加载时自动包装为单空间列表,无需手工处理。

### server — 管理界面

`enabled`(默认 true)、`addr`(默认 `127.0.0.1:8080`,修改需重启)。

## 敏感数据(加密存储)

以下敏感数据在 Web 界面「配置 → 全局设置」填写,数据库中以 **AES-256-GCM 密文**保存,
**数据库密文是唯一来源**(不读环境变量):

| 名称 | 用途 | 何时必需 |
|---|---|---|
| `llm.api_key` | 模型 API Key | 运行订阅必需 |
| `email.password` | 邮箱账号的授权码,发信与收信共用 | `email.enabled` 时必需 |
| `email.imap.password` | 收信邮箱自己的授权码 | 收信邮箱与发件邮箱不同、且授权码也不同时 |
| `search.<标识>.api_key` | 某个搜索接入点的 API Key | 该接入点不与模型服务同主机、且不沿用同类型默认密钥时 |
| `storage.<空间名>.password` | 逐空间 SFTP/FTP 登录密码 | 空间走 sftp/ftp 且用密码登录时(缺失回退旧版 `storage.password`) |

- 启用加密存储需设置主密钥:`INFOSENTINEL_ENCRYPT_KEY=<任意强随机串>`
  (经 SHA-256 派生出 AES-256 密钥;**丢失主密钥将无法解密已存数据**)
- 界面接口只回传密钥名称,不回传明文;「测试」端点可用表单值临时验证,不落库

## 环境变量汇总

业务配置不读环境变量。唯一的例外是加密基础设施的主密钥:

| 变量 | 必需性 | 说明 |
|---|---|---|
| `INFOSENTINEL_ENCRYPT_KEY` | 使用加密存储时必需 | 加密主密钥(引导层,不能存进它加密的数据库) |

## 重置与迁移

- **重置配置**:停止服务 → 删除数据库文件 → `infosentinel migrate` 或重启(重新写入内置默认配置)
- **升级**:替换二进制即可;启动时自动执行版本化迁移(不删除已有数据)。
  也可先单独执行 `infosentinel migrate`(或 `make migrate`)再启动。
  历史配置兼容:旧库的 `mailer` 设置行在加载时映射到两个渠道——`type=smtp` 即邮箱渠道开启、账号沿用,
  两种旧投递类型都置站内信开启(旧版都会在产物空间留副本);旧密钥 `smtp.password` 作为 `email.password` 的回退,
  升级后无需重填;
  旧库残留的 `sources` 设置段(公用数据源池)启动时自动删除;
  旧的环境变量密钥(`api_key_env` / `password_env` 字段)不再读取,
  请升级后在「全局设置」中重新填写并加密保存
- **回滚限制**:数据库被更高版本程序迁移后,旧程序拒绝启动;请恢复数据库备份
- **迁移部署**:复制整个安装目录(主要是 `.tests/` 与 `config/`)
