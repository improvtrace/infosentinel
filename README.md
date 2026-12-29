# InfoSentinel

基于 [CloudWeGo Eino](https://github.com/cloudwego/eino) 的兴趣资讯收集 Agent。

用一段提示词描述一个关注的主题,把若干主题组成一条**订阅**,再指定 cron 时间、推送目标和产物空间。到点后 InfoSentinel 把主题按共同意图分组,由模型自主决定调用哪些渠道、深读哪些网页,逐组采集、筛选并成稿;各组报告按合成提示词合并为一份,以站内信存入产物空间,或通过 SMTP 发到邮箱。对推送到邮箱的报告,直接回信写明想深入了解什么,InfoSentinel 会收信、围绕你关注的内容深入调研,再在同一会话里回信。

![InfoSentinel 概览:定义订阅 → 定时触发 → 采集与筛选 → 合成报告 → 推送与归档](.docs/images/overview.svg)

**技术栈**:Eino(Agent) · kratos(HTTP / 应用生命周期 / 日志) · google/wire(依赖注入) · ent + SQLite(ORM 与版本化迁移) · React 18 + TypeScript + Tailwind(Vite 构建,内嵌进二进制)。

## 特性

- **Eino ReAct Agent**:`react.Agent` 循环,模型自主决定调用哪些采集工具、何时深读网页、如何取舍;单次运行受步数上限(`llm.max_step`)约束,预算耗尽时自动收尾产出报告,不会因步数失败。
- **订阅与意图分组**:一条订阅关联多个主题。运行时先用一次不带工具的模型调用把主题按共同意图分成若干组(分组失败时退回一主题一组),每组作为一个子任务采集,再按订阅的合成提示词合并成一份报告。
- **五个内置采集工具 + 可配置搜索服务**:`fetch_rss`、`search_web`、`fetch_hackernews`、`fetch_github_trending`、`fetch_webpage`;`search_web` 背后是按顺序回退的搜索提供方链(内置 DeepSeek),每个接入点可配自己的 API Key,一次运行内连续失败即熔断,工具返回 error 时模型会换其他渠道。
- **定时与手动触发**:每条订阅一个 cron 表达式,时区由 `runtime.timezone` 指定;界面可随时手动触发;同一个订阅或同一个主题同一时刻只运行一个。
- **配置以 SQLite 为唯一事实源**:`config.yaml` 只保留部署路径;主题、推送目标、订阅、模型、搜索、站内信与邮箱、产物空间、界面与运行参数全部在 Web 界面维护,保存即校验并热生效,有订阅正在执行时拒绝写入。
- **运行历史与产物空间**:每次运行的状态、耗时、报告正文与产物路径入库;报告以独立 HTML 文件存入产物空间,按周期分桶、按分桶数保留,界面可在线查看;产物空间支持本地磁盘 / SFTP / FTP。
- **邮件回信深研**:回复推送邮件并写明想深入了解什么,InfoSentinel 轮询 IMAP 收件箱,把回信关联到原报告,用更大的步数预算做一次深入调研,再以 `Re:` 在同一会话里回信;可以继续追问。只处理推送目标收件人发来的回信,无关邮件的已读状态不改动。
- **启动预检**:启动和配置生效后检查模型服务、各搜索提供方与收信邮箱的连通性,未通过时在界面顶部提示;`probe` 子命令可单独执行。
- **两个投递渠道**:站内信把报告写入产物空间,邮箱经 SMTP 发送真实邮件,可同时开启;邮箱只填地址和授权码,常见邮箱自动填写服务器,回信深研也挂在同一个账号上。
- **敏感数据加密**:模型 API Key、邮箱授权码、存储密码在界面填写,AES-256-GCM 加密入库,主密钥取自环境变量 `INFOSENTINEL_ENCRYPT_KEY`。
- **工程基础**:wire 依赖注入;ent + Atlas 版本化迁移,迁移目录内嵌进二进制、启动时自动执行;文本行日志含逐次工具调用轨迹;一键打包与 systemd 安装脚本。

## 快速开始

需要 Go 1.26.4+(见 `go.mod`)。仓库已提交 `frontend/dist/`,没有 Node.js 也能直接构建;改了前端源码再执行 `make frontend`。

```bash
cp config.example.yaml config.yaml                          # 引导配置:数据库、日志、产物根目录与去重状态放在哪里
export INFOSENTINEL_ENCRYPT_KEY="$(openssl rand -hex 32)"   # 加密主密钥:保存 API Key 之前必须设置
make serve                                                  # 编译并启动;首次启动自动建库并写入内置默认配置
```

浏览器打开 <http://127.0.0.1:8080>:

1. 「配置管理 → 全局设置」填写模型 API Key(OpenAI 兼容协议)和搜索服务密钥。
2. 内置已有一条示例订阅「情报日报」(四个示例主题,每天 08:00,站内信投递到「默认空间」)。在「订阅管理」点它所在行的「运行」(或进入订阅详情点「立即运行」),然后到「运行历史」看结果、到「产物空间」读报告。

主密钥要妥善保管:更换或丢失后,已加密的数据无法再解密,只能在界面重新填写。

### 命令行

```text
infosentinel [flags] <run|serve|list|migrate|probe|plan>
```

| 子命令 | 作用 |
|---|---|
| `serve` | 启动 Web 管理界面与 cron 调度 |
| `run` | 立即执行订阅;`-topic` 只跑包含该主题的订阅。不写运行记录,有订阅失败则退出码为 1 |
| `list` | 列出主题、推送目标、产物空间与订阅 |
| `plan [订阅名]` | 打印订阅的索引计划(意图识别的结果),不采集、不写库;只有一个订阅时可省略名称,`-json` 输出 JSON |
| `probe` | 只读检查模型服务与搜索服务的连通性,有检查项未通过则退出码为 1 |
| `migrate` | 执行数据库迁移并打印结果(`serve` 启动时已自动执行) |

全局 flag:`-c` 指定引导配置文件(默认 `config.yaml`)、`-version` 打印版本。**flag 必须写在子命令之前**,例如 `infosentinel -c /opt/x/config.yaml serve`、`infosentinel -json plan 情报日报`。

## 目录约定

- `artifacts/`:全部编译产物 —— 本地二进制 `artifacts/bin/`、安装包 `artifacts/dist/`(`make clean` 清理)。
- `.tests/`:全部运行时数据与输出(默认路径,由 `config.yaml` 决定)—— 数据库 `.tests/data/`、去重状态 `.tests/data/state/`、日志 `.tests/logs/`、产物空间 `.tests/artifacts/`、覆盖率 `.tests/out/`(`make clean` 保留)。
- `frontend/dist/`:前端构建产物,是 `go:embed` 的输入,随仓库提交。
- `config.yaml`:引导配置,由 `config.example.yaml` 复制而来,不提交到仓库。

## 生产安装

```bash
make package
# 产物:artifacts/dist/infosentinel-<version>-<os>-<arch>.tar.gz

sudo tar -xzf artifacts/dist/infosentinel-*.tar.gz -C /tmp
cd /tmp/infosentinel-*/
sudo ./scripts/install.sh            # 默认安装到 /usr/local/infosentinel,注册 systemd 服务(不自动启动)
sudo systemctl start infosentinel
sudo ./scripts/uninstall.sh          # 卸载(保留 config/ 与 .tests/);--purge 连同整个安装目录一起删
```

安装目录布局(运行时路径由 `config.yaml` 决定):

```
/usr/local/infosentinel/
├── bin/infosentinel          二进制
├── config/config.yaml        引导配置(数据库 / 日志 / 产物根目录 / 去重状态;按需修改)
├── config/env                systemd 环境变量文件:安装脚本不创建,需要自己写入 INFOSENTINEL_ENCRYPT_KEY=…
└── .tests/                   运行时数据与输出(config.yaml 默认指向)
    ├── data/infosentinel.db  SQLite 配置数据库
    ├── data/state/           链接去重状态(<topic>.json)
    ├── logs/infosentinel.log 文本日志(一行一条)
    └── artifacts/            产物空间(本地磁盘根目录,storage.base_dir)
```

服务以系统用户 `infosentinel` 运行,监听 `127.0.0.1:8080`(仅本机)。数据库里已有加密数据而主密钥缺失时,`serve` 会在启动时直接报错退出。

## 文档

| 文档 | 内容 |
|---|---|
| [架构设计](.docs/architecture.md) | 分层与依赖方向、wire 装配、配置热生效、数据模型与迁移、一轮订阅的执行流程、邮件回信深研的执行流程、ReAct 循环、搜索服务 |
| [配置参考](.docs/configuration.md) | 引导配置、业务配置字段、站内信与邮箱(含回信深研)、产物空间、敏感数据、内置默认配置 |
| [开发指南](.docs/development.md) | 构建与测试、目录约定、迁移与生成代码、前端开发、界面地图、REST API、日志、端到端测试、部署与运维 |

## 项目结构

```
frontend/                 Vite + React + TypeScript + Tailwind 界面工程(构建产物 dist/ 内嵌进二进制)
backend/
  cmd/infosentinel/       入口:run / serve / list / migrate / probe / plan(kratos app 生命周期)
    provider.go           应用组装 Provider(newConfig / newApp / newCLIApp):启动校验、调度、配置热生效
    wire.go / wire_gen.go wire 注入器声明与生成代码(initApp / initCLI)
  cmd/migrate-diff/       生成版本化迁移文件(内存库重放求差;-hash 重算 atlas.sum)
  internal/
    server/               kratos HTTP:REST API(/api/*)+ SPA 托管 + 访问日志
    repository/           业务配置模型(model.go)+ 每表操作接口(repository.go / run.go)
      data/               ent 实现:每表一文件(ent 生成代码位于 data/ent)
      schema/             ent schema:表结构唯一事实源(手写)
      migrate/            版本化迁移执行器(atlas Executor)
        migrations/       迁移目录(<时间戳>_<描述>.sql + atlas.sum,内嵌进二进制)
    config/               引导配置(Bootstrap)+ 敏感数据解析(Resolver)
    agent/                Eino ReAct Agent、意图分组、索引计划(plan)、多组报告合成、回信深研 Agent
    artifact/             产物空间(分桶 + 保留策略)
    runner/               订阅执行编排(防并发守卫、运行记录、启动预检、搜索链、回信调研任务)
    inbound/              回信收件轮询(发件人白名单、处理后才标记已读)
    pusher/               投递通道(站内信:产物落盘 / 邮箱:SMTP HTML 邮件;线程头与 Message-ID 编解码)
    scheduler/            cron 调度(一订阅一表达式)
  pkg/
    mailbox/              IMAP 客户端 + MIME 解析 + 引用拆分 + 常见邮箱服务商预填表
    tools/                Agent 可调用的采集工具 + 链接去重状态 + 调用轨迹
    search/               搜索服务(提供方接口、按序回退链、熔断;DeepSeek 实现)
    feed/ page/           通用采集能力:批量读订阅源、读网页并抽取正文
    htmltext/ urlnorm/    HTML 转纯文本、链接规范化
    crypto/               AES-256-GCM 敏感数据加密
    logger/               文本行日志(写文件并同步 stdout)
    storage/              产物存储接口与驱动(local / sftp / ftp)
    render/               报告正文 → 独立 HTML 文档(邮件与产物共用)
hack/                     构建与部署脚本(gen / wire / build / test / package / deploy)
tests/                    端到端测试(e2e)
```
