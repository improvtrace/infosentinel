// run.go 定义订阅运行记录仓库:持久化的运行历史(替代旧内存 history.Store)。
package repository

import (
	"context"
	"time"
)

// RunStatus 是运行记录状态。
type RunStatus string

// 运行状态取值(与前端 RunStatus 一致)。
const (
	RunStatusRunning RunStatus = "running"
	RunStatusSuccess RunStatus = "success"
	RunStatusFailed  RunStatus = "failed"
)

// 运行触发方式取值。
const (
	RunTriggerSchedule = "schedule" // 定时调度触发
	RunTriggerManual   = "manual"   // Web 界面手动触发
	// RunTriggerReply marks a run that was triggered by an email reply to a pushed report
	// (reply-driven deep research).
	RunTriggerReply = "reply"
)

// RunRecord 是一条订阅运行记录。
// JSON 字段名与前端 RunRecord 类型一一对应。
type RunRecord struct {
	ID           int64         `json:"id"`
	Subscription string        `json:"subscription"` // 订阅名称(订阅身份)
	Trigger      string        `json:"trigger"`
	Status       RunStatus     `json:"status"`
	StartedAt    time.Time     `json:"started_at"`
	FinishedAt   time.Time     `json:"finished_at"`
	Duration     time.Duration `json:"duration"`
	Error        string        `json:"error"`
	Subject      string        `json:"subject"`
	Body         string        `json:"body"`
	// Artifacts 是本次运行产物路径(DSN 格式:类型://空间名/分桶/文件名),
	// 站内信模式下每个写入的产物一条;失败或未写产物时为空。
	Artifacts []string `json:"artifacts"`
}

// RunResult 是一次运行的收尾结果。
type RunResult struct {
	// Err 是运行错误;nil 表示成功。
	Err error
	// Subject 与 Body 是报告的标题与正文(成功时写入)。
	Subject string
	Body    string
	// Artifacts 是本次写入的产物路径(DSN 格式)。
	Artifacts []string
	// Duration 是实测耗时(单调时钟)。不用记录上的时间戳相减:
	// 系统时钟被校正时两者会不一致。
	Duration time.Duration
}

// RunRepository 是订阅运行记录仓库。
type RunRepository interface {
	// StartRun 创建一条 running 状态的记录,返回记录 ID。
	StartRun(ctx context.Context, subscription, trigger string) (int64, error)
	// FinishRun 收尾一条记录:成功时写入 subject/body/artifacts,失败时写入错误信息;
	// 记录不存在时静默返回(与旧内存历史行为一致)。
	FinishRun(ctx context.Context, id int64, result RunResult) error
	// FailStaleRuns 把所有仍处于 running 状态的记录标记为失败,返回受影响的条数。
	// 服务启动时调用:进程退出时在跑的任务不会自己收尾,这些记录会一直停在 running。
	FailStaleRuns(ctx context.Context, reason string) (int, error)
	// ListRuns 按开始时间倒序列出运行记录;subscription 非空时按订阅过滤;
	// limit <= 0 时不限制。
	ListRuns(ctx context.Context, subscription string, limit int) ([]RunRecord, error)
	// GetRun 按 ID 查询单条记录,不存在返回 ErrNotFound。
	GetRun(ctx context.Context, id int64) (RunRecord, error)
	// CountRuns 返回记录总数。
	CountRuns(ctx context.Context) (int, error)
}
