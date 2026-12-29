// Package runner 编排单个订阅的执行:整体意图分组 → 逐组加载去重状态并采集
// (每组一个子任务)→ 按合成提示词把各组报告合并为一份 → 推送到全部目标 → 持久化状态。
package runner

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	klog "github.com/go-kratos/kratos/v2/log"

	"github.com/tomasgdl/infosentinel/backend/internal/agent"
	"github.com/tomasgdl/infosentinel/backend/internal/artifact"
	"github.com/tomasgdl/infosentinel/backend/internal/config"
	"github.com/tomasgdl/infosentinel/backend/internal/pusher"
	"github.com/tomasgdl/infosentinel/backend/internal/repository"
	"github.com/tomasgdl/infosentinel/backend/pkg/logger"
	"github.com/tomasgdl/infosentinel/backend/pkg/tools"
)

// Runner 是订阅执行器,持有全局配置、敏感数据解析器、产物空间集合与日志。
type Runner struct {
	cfg      *repository.Config
	secrets  *config.Resolver
	spaces   *artifact.Spaces
	stateDir string // 去重状态目录(引导配置),每个主题一个 <topic>.json
	log      *klog.Helper

	// sendReply delivers the answer to an email reply; tests replace it. nil
	// means the built-in sender.
	sendReply replySender

	mu      sync.Mutex
	running map[string]struct{} // 正在执行的订阅与主题键(防并发守卫)
}

// New 创建订阅执行器;spaces 为产物空间集合(站内信投递依赖,可为空集合)。
func New(cfg *repository.Config, secrets *config.Resolver, spaces *artifact.Spaces, stateDir string, log *klog.Helper) *Runner {
	if log == nil {
		log = logger.NewDiscard()
	}
	return &Runner{cfg: cfg, secrets: secrets, spaces: spaces, stateDir: stateDir, log: log, running: make(map[string]struct{})}
}

// IsRunning 返回订阅是否正在执行。
func (r *Runner) IsRunning(name string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.running[name]
	return ok
}

// AnyRunning 返回是否有任何订阅正在执行。
// 配置热重载会用新的执行器替换当前的:在跑的任务对新执行器不可见,
// 并发守卫随之失效,所以有任务在跑时不应重载。
func (r *Runner) AnyRunning() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.running) > 0
}

// withSlot 占用全部键对应的执行槽位后运行 fn;任一键已有实例在跑时直接报错。
// 键 = 订阅名 + 关联主题名:同订阅防重入,同主题跨订阅互斥(去重状态文件共享)。
func (r *Runner) withSlot(keys []string, fn func() error) error {
	r.mu.Lock()
	for _, k := range keys {
		if _, ok := r.running[k]; ok {
			r.mu.Unlock()
			return fmt.Errorf("%q 正在运行中,请稍后再试", k)
		}
	}
	for _, k := range keys {
		r.running[k] = struct{}{}
	}
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		for _, k := range keys {
			delete(r.running, k)
		}
		r.mu.Unlock()
	}()
	return fn()
}

// recordCtxTimeout 是运行记录读写的独立超时:与运行 context 解耦,
// 运行被取消/超时后记录仍能收尾,不留僵尸 running。
const recordCtxTimeout = 10 * time.Second

// recordCtx 返回运行记录读写用的独立 context。
func recordCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), recordCtxTimeout)
}

// RecordedJob 返回带防并发守卫与运行记录的订阅执行函数,
// 供 scheduler 定时触发与 web 手动触发共用。
// runs 为 nil 时只做防并发守卫,不记录运行历史。
func (r *Runner) RecordedJob(sub repository.Subscription, runs repository.RunRepository, trigger string) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		return r.withSlot(slotKeys(sub), func() error {
			return r.recorded(ctx, sub.Name, trigger, runs, func(ctx context.Context, runID int64) (*agent.Digest, []string, error) {
				// The Message-ID encodes the record, so a reply to the report can be matched to it.
				return r.RunTask(ctx, sub, pusher.MintMessageID(runID, r.cfg.Email.Address))
			})
		})
	}
}

// recorded runs fn with a run record around it and returns fn's error. The
// record is read and written with a detached context, so a cancelled run still
// closes its record instead of leaving a stale running row. fn receives the ID
// of the record, or 0 when there is none.
func (r *Runner) recorded(ctx context.Context, subscription, trigger string, runs repository.RunRepository, fn func(ctx context.Context, runID int64) (*agent.Digest, []string, error)) error {
	start := time.Now()
	var runID int64
	if runs != nil {
		rctx, cancel := recordCtx()
		id, err := runs.StartRun(rctx, subscription, trigger)
		cancel()
		if err != nil {
			r.log.Warnw("run record start failed, execution unaffected",
				"subscription", subscription, "error", err)
		} else {
			runID = id
		}
	}
	digest, artifacts, err := fn(ctx, runID)
	if runs != nil && runID > 0 {
		// 独立 context 收尾:运行 ctx 可能已取消/超时
		result := repository.RunResult{Artifacts: artifacts, Duration: time.Since(start)}
		if err != nil {
			result.Err = runError(err)
		} else if digest != nil {
			result.Subject, result.Body = digest.Subject, digest.Body
		}
		rctx, cancel := recordCtx()
		ferr := runs.FinishRun(rctx, runID, result)
		cancel()
		if ferr != nil {
			r.log.Warnw("run record finish failed",
				"subscription", subscription, "error", ferr)
		}
	}
	return err
}

// runError 转译运行失败的记录文案:运行被取消/超时时给出可读原因。
func runError(err error) error {
	switch {
	case errors.Is(err, context.Canceled):
		return fmt.Errorf("任务已取消(停机或配置重载): %w", err)
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("任务超时: %w", err)
	}
	return err
}

// slotKeys 返回订阅执行的防并发键:订阅名 + 全部关联主题名。
func slotKeys(sub repository.Subscription) []string {
	keys := make([]string, 0, len(sub.Topics)+1)
	keys = append(keys, sub.Name)
	keys = append(keys, sub.Topics...)
	return keys
}

// RunTask 执行一个订阅:整体意图分组 → 逐组采集 → 合成 → 推送到全部目标,
// 返回最终报告与写入的产物路径(DSN 列表)。
// messageID 是出站邮件的 Message-ID;为空时由邮件通道生成(没有运行记录的执行,如 CLI)。
func (r *Runner) RunTask(ctx context.Context, sub repository.Subscription, messageID string) (*agent.Digest, []string, error) {
	start := time.Now()

	apiKey, err := r.secrets.LLMAPIKey(ctx)
	if err != nil {
		return nil, nil, err
	}
	// 授权码在采集前解析:邮箱渠道开启时缺授权码应当立即失败,而不是采集完才发现
	var emailPassword string
	if r.cfg.Email.Enabled {
		if emailPassword, err = r.secrets.EmailPassword(ctx, "", true); err != nil {
			return nil, nil, fmt.Errorf("解析邮箱授权码: %w", err)
		}
	}
	// 搜索服务每次运行重新构建:熔断按运行计,上一轮的失败不影响这一轮
	searchChain, err := BuildSearchChain(ctx, SearchDeps{Cfg: r.cfg, Secrets: r.secrets, Log: r.log})
	if err != nil {
		return nil, nil, err
	}

	// 解析订阅引用的全部主题(引用不完整直接失败)
	topics := make([]repository.Topic, 0, len(sub.Topics))
	for _, ref := range sub.Topics {
		topic := r.cfg.TopicByName(ref)
		if topic == nil {
			return nil, nil, fmt.Errorf("订阅引用的主题 %q 不存在", ref)
		}
		topics = append(topics, *topic)
	}

	// 意图分组:按采集意图相近程度把主题划为若干子任务组;分析不可用时
	// 回退为一主题一组(逐主题采集),保证流程总能走通
	groups, err := agent.PlanGroups(ctx, r.cfg, apiKey, topics)
	if err != nil {
		r.log.Warnw("intent planning failed, falling back to per-topic collection",
			"subscription", sub.Name, "error", err)
		groups = singleTopicGroups(topics)
	}
	for _, g := range groups {
		r.log.Infow("intent group planned",
			"subscription", sub.Name,
			"group", g.Name,
			"topics", strings.Join(topicNamesOf(g), ","),
		)
	}

	// 逐组采集(子任务):组内主题共享一次采集与合并的去重状态,
	// 一组失败则本轮失败(重跑不会漏内容)
	stores := make([]*tools.SeenStore, 0, len(groups))
	parts := make([]*agent.Digest, 0, len(groups))
	for _, g := range groups {
		groupStart := time.Now()

		// 组级去重状态:合并组内全部主题的状态文件,同一主题跨订阅共享
		store, err := tools.NewSeenStoreMulti(groupStatePaths(r.stateDir, g), tools.DedupDays)
		if err != nil {
			return nil, nil, fmt.Errorf("加载去重状态: %w", err)
		}

		toolList, err := agent.BuildTools(store, searchChain, r.log)
		if err != nil {
			return nil, nil, fmt.Errorf("构建工具集: %w", err)
		}
		group := g
		a, err := agent.New(ctx, r.cfg, agent.Options{
			Group:  &group,
			APIKey: apiKey,
			Tools:  toolList,
			Log:    r.log,
		})
		if err != nil {
			return nil, nil, fmt.Errorf("创建 agent: %w", err)
		}
		digest, err := a.Run(ctx)
		if err != nil {
			return nil, nil, fmt.Errorf("分组 %q(主题:%s)采集失败: %w",
				g.Name, strings.Join(topicNamesOf(g), ","), err)
		}
		stores = append(stores, store)
		parts = append(parts, digest)
		r.log.Infow(
			"group collection completed",
			"subscription", sub.Name,
			"group", g.Name,
			"topics", len(g.Topics),
			"duration", time.Since(groupStart).Round(time.Millisecond).String(),
		)
	}

	// 按订阅的合成提示词把各组报告合并为一份(单组时原样返回)
	digest, err := agent.Synthesize(ctx, r.cfg, apiKey, sub.Synthesis, parts)
	if err != nil {
		return nil, nil, err
	}

	artifacts, err := r.deliver(ctx, &sub, &pusher.Message{
		Subscription: sub.Name,
		Subject:      digest.Subject,
		Body:         digest.Body,
		MessageID:    messageID,
		ReplyTo:      r.replyTo(),
	}, emailPassword)
	// 全部推送成功才持久化去重状态:失败重跑不会漏内容
	if err != nil {
		return digest, artifacts, err
	}
	for _, store := range stores {
		if err := store.Save(time.Now()); err != nil {
			r.log.Warnw("dedup state save failed, next run may repeat items", "error", err)
		}
	}
	r.log.Infow(
		"subscription run completed",
		"subscription", sub.Name,
		"targets", len(sub.Targets),
		"duration", time.Since(start).Round(time.Millisecond).String(),
	)
	return digest, artifacts, nil
}

// deliver hands a report to the delivery channels and returns the artifacts it
// wrote. The inbox channel writes one copy to the artifact space of the
// subscription; the email channel sends to every push target of it. Each channel
// delivers on its own: a failing target does not stop the others, and the
// errors are joined at the end. A report that reached nobody is an error: that
// is a configuration problem (the inbox channel is on but the subscription has
// no space, and email is off), not a success.
func (r *Runner) deliver(ctx context.Context, sub *repository.Subscription, msg *pusher.Message, emailPassword string) ([]string, error) {
	var errs []error
	var artifacts []string
	attempted := 0
	if r.cfg.Inbox.Enabled && sub.Space != "" {
		attempted++
		res, err := pusher.NewInbox(r.spaces, sub.Space).Push(ctx, msg)
		if err != nil {
			errs = append(errs, fmt.Errorf("inbox copy in space %q: %w", sub.Space, err))
		} else {
			r.log.Infow("push completed", "subscription", sub.Name, "channel", "inbox", "detail", res.Detail)
			artifacts = append(artifacts, res.Artifacts...)
		}
	}
	if r.cfg.Email.Enabled {
		for _, ref := range sub.Targets {
			attempted++
			target := r.cfg.TargetByName(ref)
			if target == nil {
				errs = append(errs, fmt.Errorf("push target %q does not exist", ref))
				continue
			}
			p, err := pusher.NewEmail(target, &r.cfg.Email, emailPassword)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			res, err := p.Push(ctx, msg)
			if err != nil {
				errs = append(errs, fmt.Errorf("push to %q: %w", ref, err))
				continue
			}
			r.log.Infow("push completed",
				"subscription", sub.Name, "channel", "email", "target", ref, "detail", res.Detail)
		}
	}
	if attempted == 0 {
		errs = append(errs, errors.New("the report was delivered to no channel: the inbox channel needs an artifact space on the subscription, or the email channel must be on"))
	}
	if len(errs) > 0 {
		return artifacts, fmt.Errorf("subscription %q was not fully delivered: %w", sub.Name, joinErrors(errs))
	}
	return artifacts, nil
}

// groupStatePaths 返回组内全部主题的去重状态文件路径(主题级,跨订阅共享)。
func groupStatePaths(stateDir string, g agent.Group) []string {
	paths := make([]string, 0, len(g.Topics))
	for _, t := range g.Topics {
		paths = append(paths, filepath.Join(stateDir, t.Name+".json"))
	}
	return paths
}

// singleTopicGroups 回退分组:一主题一组(意图分析不可用时的逐主题采集)。
func singleTopicGroups(topics []repository.Topic) []agent.Group {
	groups := make([]agent.Group, 0, len(topics))
	for _, t := range topics {
		groups = append(groups, agent.Group{Name: t.Name, Topics: []repository.Topic{t}})
	}
	return groups
}

// topicNamesOf 返回组内主题名列表(日志与错误信息用)。
func topicNamesOf(g agent.Group) []string {
	names := make([]string, 0, len(g.Topics))
	for _, t := range g.Topics {
		names = append(names, t.Name)
	}
	return names
}

// joinErrors 合并多个错误。
func joinErrors(errs []error) error {
	if len(errs) == 1 {
		return errs[0]
	}
	msg := ""
	for i, e := range errs {
		if i > 0 {
			msg += "; "
		}
		msg += e.Error()
	}
	return fmt.Errorf("%s", msg)
}
