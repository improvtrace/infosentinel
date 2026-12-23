package scheduler

import (
	"context"
	"errors"
	"testing"
	"time"
)

// TestStopCancelsRunningJob 验证 Stop 取消在跑任务并等待其退出:
// 任务观察到 context.Canceled 后返回,Stop 的返回 context 随之关闭。
func TestStopCancelsRunningJob(t *testing.T) {
	s := New()

	started := make(chan struct{})
	observed := make(chan error, 1)
	job := s.runJob("test", func(ctx context.Context) error {
		close(started)
		<-ctx.Done()
		observed <- ctx.Err()
		return ctx.Err()
	})
	go job()
	<-started

	stopped := make(chan struct{})
	go func() {
		<-s.Stop().Done()
		close(stopped)
	}()

	select {
	case err := <-observed:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("任务应观察到 context.Canceled,得到 %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Stop 未取消在跑任务")
	}

	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("Stop 应在任务退出后返回")
	}
}

// TestStartRejectsInvalidCron 验证非法 cron 表达式整体拒绝启动。
func TestStartRejectsInvalidCron(t *testing.T) {
	s := New()
	if _, err := s.Start([]Job{{Name: "bad", Schedule: "not-a-cron", Run: func(context.Context) error { return nil }}}); err == nil {
		t.Error("非法 cron 表达式应报错")
	}
}
