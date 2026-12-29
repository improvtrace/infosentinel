// provider.go 提供 wire 依赖注入的应用组装 Provider:
// newConfig 从数据库加载生效配置,newApp 组装 serve 常驻应用(kratos app)。
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cloudwego/eino/schema"
	"github.com/go-kratos/kratos/v2"
	klog "github.com/go-kratos/kratos/v2/log"
	"github.com/google/wire"

	"github.com/tomasgdl/infosentinel/backend/internal/agent"
	"github.com/tomasgdl/infosentinel/backend/internal/artifact"
	"github.com/tomasgdl/infosentinel/backend/internal/config"
	"github.com/tomasgdl/infosentinel/backend/internal/inbound"
	"github.com/tomasgdl/infosentinel/backend/internal/pusher"
	"github.com/tomasgdl/infosentinel/backend/internal/repository"
	"github.com/tomasgdl/infosentinel/backend/internal/repository/data"
	"github.com/tomasgdl/infosentinel/backend/internal/runner"
	"github.com/tomasgdl/infosentinel/backend/internal/scheduler"
	"github.com/tomasgdl/infosentinel/backend/internal/server"
	"github.com/tomasgdl/infosentinel/backend/pkg/crypto"
	"github.com/tomasgdl/infosentinel/backend/pkg/mailbox"
	"github.com/tomasgdl/infosentinel/backend/pkg/search"
)

// cliProviderSet 是 CLI 子命令的 wire ProviderSet。
var cliProviderSet = wire.NewSet(newCLIApp)

// appProviderSet 是 serve 应用的 wire ProviderSet。
var appProviderSet = wire.NewSet(newConfig, newApp)

// newCLIApp 聚合 CLI 子命令(run/list/migrate)所需依赖。
func newCLIApp(boot *config.Bootstrap, d *data.Data, lg *klog.Helper, secrets *config.Resolver) *cliApp {
	return &cliApp{Boot: boot, Data: d, Log: lg, Secrets: secrets}
}

// newConfig 从数据库加载当前生效配置(初始快照;热更新走 Deps.Apply)。
func newConfig(repo repository.ConfigRepository) (*repository.Config, error) {
	return repo.LoadConfig(context.Background())
}

// newApp 组装 serve 常驻应用(kratos app 生命周期):
//   - kratos HTTP server 提供 Web 管理界面与 REST API
//   - cron 调度在 app 启动前注册、退出时优雅停止
//   - 配置变更(界面保存)→ Apply():从数据库重载并重建调度
//
// runner/scheduler/产物空间/pusher 随配置重建,属动态依赖,不进静态 wire 图。
func newApp(
	boot *config.Bootstrap,
	d *data.Data,
	repo repository.Repository,
	cfg *repository.Config,
	secrets *config.Resolver,
	lg *klog.Helper,
) (*kratos.App, func(), error) {
	lg.Infow("server started",
		"version", version,
		"db", boot.Database.Path,
		"log", boot.Log.Path,
		"storage", boot.Storage.BaseDir,
		"subscriptions", len(cfg.Subscriptions),
		"schema", d.MigrationResult().To,
	)

	// 启动即校验主密钥:库里有加密数据却缺主密钥时直接失败。
	// 否则服务照常启动,直到第一次执行任务才报"解密失败"。
	if err := checkMasterKey(context.Background(), repo); err != nil {
		return nil, nil, err
	}
	// 上次退出时在跑的任务不会自己收尾:把残留的运行记录标记为失败
	n, err := repo.FailStaleRuns(context.Background(), staleRunReason)
	if err != nil {
		lg.Warnw("stale run records cleanup failed", "error", err)
	} else if n > 0 {
		lg.Infow("stale run records marked failed", "count", n)
	}

	// buildArtifacts 按配置构建产物空间集合(逐空间;热重载时随配置重建)。
	buildArtifacts := func(c *repository.Config) (*artifact.Spaces, error) {
		spaces := artifact.NewSpaces()
		for i := range c.Storage.Spaces {
			space := &c.Storage.Spaces[i]
			pass, err := secrets.StoragePassword(context.Background(), space.Name, "")
			if err != nil {
				lg.Warnw("storage space password resolve failed, accessing without password", "space", space.Name, "error", err)
				pass = ""
			}
			mgr, err := artifact.Build(space, boot.Storage.BaseDir, pass)
			if err != nil {
				return nil, fmt.Errorf("初始化产物空间 %q 失败: %w", space.Name, err)
			}
			spaces.Add(space, mgr)
		}
		return spaces, nil
	}

	arts, err := buildArtifacts(cfg)
	if err != nil {
		return nil, nil, fmt.Errorf("初始化产物空间失败: %w", err)
	}

	var (
		mu         sync.Mutex
		curCfg     = cfg
		curArts    = arts
		curRun     = runner.New(cfg, secrets, arts, boot.StateDir, lg)
		sched      *scheduler.Scheduler
		curInbound *inbound.Receiver // 收信组件;未启用收信时为 nil(随配置热重载重建)
		runCtx     context.Context
		cancelRuns context.CancelFunc
		// manualRuns 登记手动触发的在跑任务:运行 context 挂在应用生命周期上,
		// 停机时取消并等待收尾,而不是随进程退出静默丢失(调度触发的任务由调度器负责)
		manualRuns sync.WaitGroup
		// lastPreflight 是最近一轮预检的报告,通过界面接口暴露
		lastPreflight atomic.Pointer[runner.PreflightReport]
		// preflightSeq 是预检轮次:报告只保留最新一轮的结果
		preflightSeq atomic.Int64
	)
	runCtx, cancelRuns = context.WithCancel(context.Background())

	// runPreflight 在后台对给定执行器做一轮预检并更新报告,不阻塞调用方:
	// 启动时执行一次,配置重载后再执行,报告反映的始终是当前配置。
	// 执行器指针由调用方传入:热重载会改写 curRun,goroutine 里不能直接读它
	runPreflight := func(rn *runner.Runner) {
		seq := preflightSeq.Add(1)
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), preflightTimeout)
			defer cancel()
			report := rn.Preflight(ctx)
			// 较早开始的一轮可能较晚结束,不能覆盖更新一轮的结果
			if seq == preflightSeq.Load() {
				lastPreflight.Store(report)
			}
			for _, c := range report.Checks {
				switch {
				case c.OK:
					lg.Infow("preflight check", "check", c.Name, "result", "ok", "duration", c.Duration)
				case c.Skipped:
					lg.Infow("preflight check", "check", c.Name, "result", "skipped", "reason", c.Message)
				default:
					lg.Warnw("preflight check", "check", c.Name, "result", "failed", "error", c.Message)
				}
			}
		}()
	}
	runPreflight(curRun)

	logNexts := func(nexts []scheduler.NextRun) {
		for _, nr := range nexts {
			lg.Infow("subscription scheduled",
				"subscription", nr.Subscription,
				"cron", nr.Cron,
				"next", nr.Next.Format(time.DateTime),
			)
		}
	}

	startScheduler := func(c *repository.Config, rn *runner.Runner) (*scheduler.Scheduler, []scheduler.NextRun, error) {
		s, err := scheduler.New(c.Runtime.Timezone)
		if err != nil {
			return nil, nil, err
		}
		s.WithLogger(lg)
		jobs := make([]scheduler.Job, 0, len(c.Subscriptions))
		for _, sub := range c.Subscriptions {
			jobs = append(jobs, scheduler.Job{
				Name:     sub.Name,
				Schedule: sub.Cron,
				Run:      rn.RecordedJob(sub, repo, repository.RunTriggerSchedule),
			})
		}
		nexts, err := s.Start(jobs)
		if err != nil {
			return nil, nil, err
		}
		return s, nexts, nil
	}

	stopScheduler := func() {
		if sched != nil {
			<-sched.Stop().Done()
		}
	}

	// startInbound builds and starts the reply receiver from the config; with
	// the feature off there is nothing to run and nil is returned.
	startInbound := func(c *repository.Config, rn *runner.Runner) (*inbound.Receiver, error) {
		if !c.Email.Reply.Enabled {
			return nil, nil
		}
		rcv, err := inbound.New(inbound.Options{
			Cfg:     c,
			Secrets: secrets,
			Handle: func(ctx context.Context, msg mailbox.Message) error {
				return rn.ReplyJob(msg, repo)(ctx)
			},
			Log: lg,
		})
		if err != nil {
			return nil, err
		}
		rcv.Start()
		lg.Infow("inbound receiver started",
			"mailbox", c.Email.Imap.LoginName(c.Email.Address),
			"poll_interval_sec", c.Email.Reply.PollIntervalSec)
		return rcv, nil
	}

	// stopInbound stops a receiver and waits for it, within a bound: a reply
	// being researched is cancelled and left for the next start.
	stopInbound := func(rcv *inbound.Receiver) {
		if rcv == nil {
			return
		}
		select {
		case <-rcv.Stop().Done():
		case <-time.After(inboundStopTimeout):
			lg.Warnw("inbound receiver did not stop in time", "timeout", inboundStopTimeout.String())
		}
	}

	// stopManualRuns 取消手动触发的在跑任务并等待收尾(运行记录以"已取消"落库)。
	// 等待有上限:停机超时到了进程就会退出,这里只保证不早于调度器停止
	stopManualRuns := func() {
		cancelRuns()
		done := make(chan struct{})
		go func() {
			manualRuns.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(manualRunStopTimeout):
			lg.Warnw("manual run did not stop in time", "timeout", manualRunStopTimeout.String())
		}
	}

	s0, nexts, err := startScheduler(cfg, curRun)
	if err != nil {
		return nil, nil, fmt.Errorf("启动调度失败: %w", err)
	}
	sched = s0
	lg.Infow("scheduler started", "subscriptions", len(cfg.Subscriptions))
	logNexts(nexts)

	rcv0, err := startInbound(cfg, curRun)
	if err != nil {
		stopScheduler()
		return nil, nil, fmt.Errorf("start inbound receiver: %w", err)
	}
	curInbound = rcv0

	// 监听地址取当前生效配置(来自数据库);变更后需重启进程生效
	addr := cfg.Server.Addr
	webEnabled := cfg.Server.IsEnabled()
	if webEnabled && addr == "" {
		stopScheduler()
		return nil, nil, fmt.Errorf("server.addr 未配置:请在 Web 界面全局设置中填写监听地址")
	}

	deps := server.Deps{
		Version:   version,
		StartedAt: time.Now(),
		Config:    func() *repository.Config { mu.Lock(); defer mu.Unlock(); return curCfg },
		NextRuns: func() []scheduler.NextRun {
			mu.Lock()
			defer mu.Unlock()
			if sched == nil {
				return nil
			}
			return sched.NextRuns()
		},
		Artifacts: func() *artifact.Spaces { mu.Lock(); defer mu.Unlock(); return curArts },
		CheckIdle: func() error {
			mu.Lock()
			defer mu.Unlock()
			if curRun != nil && curRun.AnyRunning() {
				return errSubscriptionsBusy()
			}
			return nil
		},
		Preflight: func() *runner.PreflightReport { return lastPreflight.Load() },
		TestSearch: func(ctx context.Context, scfg repository.SearchConfig, keys map[int]string) (string, error) {
			mu.Lock()
			c := curCfg
			mu.Unlock()
			// The form values are not persisted: the chain is built from a temporary
			// config, and each key typed in the form replaces the stored key of its
			// endpoint.
			probe := *c
			probe.Search = scfg
			dep := runner.SearchDeps{Cfg: &probe, Secrets: secrets, SecretOverrides: keys}
			chain, err := runner.BuildSearchChain(ctx, dep)
			if err != nil {
				return "", err
			}
			if chain.Len() == 0 {
				return "", fmt.Errorf("搜索服务不可用:请检查提供方地址与密钥")
			}
			ctx, cancel := context.WithTimeout(ctx, searchTestTimeout)
			defer cancel()
			start := time.Now()
			results, err := chain.Search(ctx, search.Query{Text: "InfoSentinel 连通性测试", Count: 3})
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("搜索连通正常,返回 %d 条结果,耗时 %s",
				len(results), time.Since(start).Round(time.Millisecond)), nil
		},
		IsRunning: func(name string) bool { mu.Lock(); defer mu.Unlock(); return curRun.IsRunning(name) },
		Trigger: func(name string) error {
			mu.Lock()
			c, rn := curCfg, curRun
			mu.Unlock()
			sub := c.SubscriptionByName(name)
			if sub == nil {
				return errSubscriptionNotFound(name)
			}
			if rn.IsRunning(name) {
				return errSubscriptionRunning(name)
			}
			// 后台执行:立即返回,进度通过运行记录与订阅页查看
			manualRuns.Add(1)
			go func() {
				defer manualRuns.Done()
				if err := rn.RecordedJob(*sub, repo, repository.RunTriggerManual)(runCtx); err != nil {
					lg.Warnw("subscription run failed", "subscription", name, "trigger", "manual", "error", err)
				}
			}()
			return nil
		},
		TestTarget: func(name string) error {
			mu.Lock()
			c, arts := curCfg, curArts
			mu.Unlock()
			t := c.TargetByName(name)
			if t == nil {
				return errTargetNotFound(name)
			}
			var p pusher.Pusher
			if c.Email.Enabled {
				pass, err := secrets.EmailPassword(context.Background(), "", true)
				if err != nil {
					return fmt.Errorf("解析邮箱授权码: %w", err)
				}
				p, err = pusher.NewEmail(t, &c.Email, pass)
				if err != nil {
					return err
				}
			} else {
				// Without the email channel the sample is written to an artifact space.
				p = pusher.NewInbox(arts, testSpaceName(arts))
			}
			_, err := p.Push(context.Background(), &pusher.Message{
				Subscription: "test",
				Subject:      "InfoSentinel 测试邮件",
				Body:         "这是一封来自 InfoSentinel Web 管理界面的测试邮件。\n\n收到它说明该推送目标配置正确。",
			})
			return err
		},
		TestLLM: func(ctx context.Context, llm repository.LLMConfig, apiKey string) (string, error) {
			// 表单值不落库:用临时配置构建 ChatModel 并发送一次最小请求
			if llm.TimeoutSec <= 0 {
				llm.TimeoutSec = 120
			}
			key, err := secrets.ResolveWith(ctx, config.NameLLMAPIKey, "模型 API Key", apiKey, true)
			if err != nil {
				return "", err
			}
			cm, err := agent.NewChatModel(ctx, &repository.Config{LLM: llm}, key)
			if err != nil {
				return "", err
			}
			ctx, cancel := context.WithTimeout(ctx, time.Duration(llm.TimeoutSec)*time.Second)
			defer cancel()
			reply, err := cm.Generate(ctx, []*schema.Message{
				{Role: schema.User, Content: "这是连通性测试,请只回复:OK"},
			})
			if err != nil {
				return "", fmt.Errorf("模型请求失败: %w", err)
			}
			if reply == nil {
				return "", fmt.Errorf("模型未返回内容")
			}
			text := strings.TrimSpace(reply.Content)
			if runed := []rune(text); len(runed) > 120 {
				text = string(runed[:120]) + "…"
			}
			return fmt.Sprintf("模型连通正常,回复:%s", text), nil
		},
		TestEmail: func(ctx context.Context, ecfg repository.EmailConfig, password, to string) (string, error) {
			// The form may be tested before the channel is switched on, so the
			// account and its server are checked here rather than through the
			// config validation. The defaults fill the servers of a known provider.
			ecfg.FillDefaults()
			if ecfg.Address == "" || ecfg.Smtp.Host == "" {
				return "", errors.New("the mailbox address and the SMTP server are required")
			}
			mu.Lock()
			c := curCfg
			mu.Unlock()
			if to == "" {
				for _, tg := range c.Targets {
					if tg.Type == "email" {
						to = tg.To
						break
					}
				}
			}
			if to == "" {
				return "", fmt.Errorf("未指定测试收件人:请填写收件邮箱或先配置一个 email 推送目标")
			}
			// 表单授权码优先,其次已保存密文
			pass, err := secrets.EmailPassword(ctx, password, true)
			if err != nil {
				return "", err
			}
			p, err := pusher.NewEmail(&repository.Target{Name: "test", Type: "email", To: to}, &ecfg, pass)
			if err != nil {
				return "", err
			}
			res, err := p.Push(ctx, &pusher.Message{
				Subscription: "test",
				Subject:      "InfoSentinel 邮箱测试邮件",
				Body:         "这是一封来自 InfoSentinel Web 管理界面的**邮箱测试邮件**。\n\n收到它说明邮箱渠道配置正确。",
			})
			if err != nil {
				return "", err
			}
			return "测试邮件已发送:" + res.Detail, nil
		},
		TestEmailIMAP: func(ctx context.Context, ecfg repository.EmailConfig, sharedCode, imapCode string) (string, error) {
			// The form may be tested before reply research is switched on, so the
			// fields are checked here rather than through the config validation.
			ecfg.FillDefaults()
			if ecfg.Address == "" || ecfg.Imap.Host == "" {
				return "", errors.New("the mailbox address and the IMAP server are required")
			}
			// A separate code of the receiving mailbox wins over the shared one typed in the form.
			override := imapCode
			if override == "" {
				override = sharedCode
			}
			// Requests carry a one-second deadline: the test runs detached, with a bound of its own.
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), inboundTestTimeout)
			defer cancel()
			pass, err := secrets.EmailIMAPPassword(ctx, override, true)
			if err != nil {
				return "", err
			}
			unseen, err := mailbox.Check(ctx, ecfg.Imap.MailboxConfig(ecfg.Address, pass))
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("收信邮箱连接正常,未读 %d 封", unseen), nil
		},
		Apply: func() error {
			mu.Lock()
			busy := curRun.AnyRunning()
			mu.Unlock()
			// 有订阅在执行时不重载:重载会换掉执行器,在跑的任务对新执行器不可见
			if busy {
				return errSubscriptionsBusy()
			}
			c, err := repo.LoadConfig(context.Background())
			if err != nil {
				return err
			}
			arts, err := buildArtifacts(c)
			if err != nil {
				return fmt.Errorf("初始化产物空间失败: %w", err)
			}
			mu.Lock()
			old := sched
			oldInbound := curInbound
			mu.Unlock()
			if old != nil {
				<-old.Stop().Done() // 等待运行中的任务结束
			}
			stopInbound(oldInbound)
			rn := runner.New(c, secrets, arts, boot.StateDir, lg)
			newS, nx, err := startScheduler(c, rn)
			if err != nil {
				return err
			}
			newInbound, err := startInbound(c, rn)
			if err != nil {
				<-newS.Stop().Done()
				return err
			}
			// 构建期间可能有任务开始:替换前再确认一次
			mu.Lock()
			busy = curRun.AnyRunning()
			if !busy {
				curCfg, curRun, curArts, sched, curInbound = c, rn, arts, newS, newInbound
			}
			mu.Unlock()
			if busy {
				<-newS.Stop().Done()
				stopInbound(newInbound)
				return errSubscriptionsBusy()
			}
			lg.Infow("config reloaded, scheduler rebuilt", "subscriptions", len(c.Subscriptions))
			logNexts(nx)
			runPreflight(rn)
			return nil
		},
		Repo: repo,
		Log:  lg,
	}

	opts := []kratos.Option{
		kratos.Name("infosentinel"),
		kratos.Version(version),
		kratos.Logger(lg.Logger()),
		kratos.AfterStop(func(context.Context) error {
			stopInbound(curInbound) // 先停收信,不再有新的回信任务进入
			stopScheduler()
			stopManualRuns()
			lg.Infow("server stopped")
			return nil
		}),
	}
	if webEnabled {
		opts = append(opts, kratos.Server(server.New(deps, addr)))
		lg.Infow("web UI started", "addr", addr)
	} else {
		// 无 HTTP 界面时仍保持进程常驻,仅调度任务;kratos 自带信号等待
		lg.Infow("web UI disabled, schedule-only mode")
	}

	return kratos.New(opts...), func() {}, nil
}

// 启动与停机相关的常量。
const (
	// staleRunReason 写入被清理的残留运行记录。
	staleRunReason = "服务重启,运行中断"
	// preflightTimeout 限制启动预检的总时长(在后台执行,不阻塞启动)。
	preflightTimeout = 30 * time.Second
	// manualRunStopTimeout 是停机时等待手动触发任务收尾的上限。
	manualRunStopTimeout = 20 * time.Second
	// searchTestTimeout 是设置页搜索连通性测试的单次上限。
	searchTestTimeout = 15 * time.Second
	// inboundTestTimeout bounds the settings-page test of the reply mailbox.
	inboundTestTimeout = 15 * time.Second
	// inboundStopTimeout is how long shutdown waits for the reply receiver to stop.
	inboundStopTimeout = 20 * time.Second
)

// checkMasterKey 在库中存在加密数据时要求主密钥已设置。
// 只看名称清单,不解密:没有主密钥时解密必然失败,无法据此区分"未录入"和"密钥不对"。
func checkMasterKey(ctx context.Context, repo repository.SecretRepository) error {
	names, err := repo.ListSecrets(ctx)
	if err != nil {
		return fmt.Errorf("读取敏感数据清单: %w", err)
	}
	if len(names) == 0 || os.Getenv(crypto.EnvKey) != "" {
		return nil
	}
	return fmt.Errorf("数据库中有 %d 项加密数据,但未设置环境变量 %s:请设置后重启(须与加密时使用的主密钥一致)",
		len(names), crypto.EnvKey)
}
