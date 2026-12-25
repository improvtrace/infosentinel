// Package scheduler 按 cron 表达式调度订阅(一订阅一表达式),停机取消在跑任务。
//
// 任务时长不设整轮超时:由执行器自身封顶(agent 步数上限 × 单次模型请求超时);
// cron 每个 job 独立 goroutine,慢任务不阻塞其他订阅与后续调度,
// 同订阅重入由 runner 的防并发守卫拦截;调度时区取自配置(未配置为系统本地时区)。
// Stop 取消在跑任务并等待退出,
// 供进程停机与配置热重载快速收尾。
package scheduler

import (
	"context"
	"fmt"
	"log"
	"time"

	klog "github.com/go-kratos/kratos/v2/log"

	"github.com/robfig/cron/v3"
)

// Job 是一个可调度的订阅任务。
type Job struct {
	// Name 是订阅名称(仅用于日志)。
	Name string
	// Schedule 是 cron 表达式(五段)。
	Schedule string
	// Run 是订阅执行函数,使用调度器的可取消 context(Stop 时取消)。
	Run func(ctx context.Context) error
}

// NextRun 描述某个订阅的下次触发时间。
type NextRun struct {
	Subscription string    `json:"subscription"`
	Cron         string    `json:"cron"`
	Next         time.Time `json:"next"`
}

// Scheduler 包装 robfig/cron。
type Scheduler struct {
	c       *cron.Cron
	baseCtx context.Context    // 在跑任务的运行 context,Stop 时取消
	cancel  context.CancelFunc // 取消 baseCtx
	regs    []regEntry         // 已注册的订阅条目
	log     *klog.Helper       // 任务失败日志;WithLogger 注入,缺省走标准 log
}

type regEntry struct {
	nr NextRun
	id cron.EntryID
}

// New 创建调度器。timezone 是 IANA 时区名(如 Asia/Shanghai),空表示系统本地时区;
// 非法名称返回错误(正常情况下已由配置校验拦截)。
func New(timezone string) (*Scheduler, error) {
	loc := time.Local
	if timezone != "" {
		loaded, err := time.LoadLocation(timezone)
		if err != nil {
			return nil, fmt.Errorf("加载调度时区 %q: %w", timezone, err)
		}
		loc = loaded
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Scheduler{
		// 标准五段表达式;按配置的时区调度(未配置时为系统本地时区)
		c:       cron.New(cron.WithLocation(loc)),
		baseCtx: ctx,
		cancel:  cancel,
	}, nil
}

// Start 注册全部订阅并启动调度,返回各订阅的下次触发时间。
// 任一表达式非法即返回错误(不会部分启动)。
func (s *Scheduler) Start(jobs []Job) ([]NextRun, error) {
	s.regs = s.regs[:0]

	for _, j := range jobs {
		wrapped := s.runJob(j.Name, j.Run)
		id, err := s.c.AddFunc(j.Schedule, wrapped)
		if err != nil {
			s.c.Stop()
			return nil, fmt.Errorf("订阅 %s 的 cron 表达式 %q 不合法: %w", j.Name, j.Schedule, err)
		}
		s.regs = append(s.regs, regEntry{nr: NextRun{Subscription: j.Name, Cron: j.Schedule}, id: id})
	}

	s.c.Start()
	return s.NextRuns(), nil
}

// WithLogger 注入日志 Helper,任务失败以统一文本格式记录(供 provider 组装时传入)。
func (s *Scheduler) WithLogger(lg *klog.Helper) *Scheduler {
	s.log = lg
	return s
}

// runJob 包装单次任务执行:统一使用调度器的可取消 context,
// 失败仅记日志(cron 不感知执行结果)。
func (s *Scheduler) runJob(name string, run func(ctx context.Context) error) func() {
	return func() {
		if err := run(s.baseCtx); err != nil {
			if s.log != nil {
				s.log.Warnw("subscription run failed", "subscription", name, "error", err)
			} else {
				log.Printf("[scheduler] subscription %s run failed: %v", name, err)
			}
		}
	}
}

// NextRuns 返回全部订阅的下次触发时间(每次运行后自动更新)。
func (s *Scheduler) NextRuns() []NextRun {
	out := make([]NextRun, 0, len(s.regs))
	for _, r := range s.regs {
		nr := r.nr
		nr.Next = s.c.Entry(r.id).Next
		out = append(out, nr)
	}
	return out
}

// Stop 取消在跑任务并停止调度,返回的 context 在全部任务退出后关闭。
func (s *Scheduler) Stop() context.Context {
	s.cancel()
	return s.c.Stop()
}
