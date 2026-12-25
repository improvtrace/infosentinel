package scheduler

import (
	"context"
	"errors"
	"testing"
	"time"
)

// newScheduler 返回使用系统本地时区的调度器(测试用)。
func newScheduler(t *testing.T) *Scheduler {
	t.Helper()
	s, err := New("")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return s
}

// TestStopCancelsRunningJob 验证 Stop 取消在跑任务并等待其退出:
// 任务观察到 context.Canceled 后返回,Stop 的返回 context 随之关闭。
func TestStopCancelsRunningJob(t *testing.T) {
	s := newScheduler(t)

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
	s := newScheduler(t)
	if _, err := s.Start([]Job{{Name: "bad", Schedule: "not-a-cron", Run: func(context.Context) error { return nil }}}); err == nil {
		t.Error("非法 cron 表达式应报错")
	}
}

// TestNewTimezone 验证调度时区:cron 按配置的时区解释,而不是部署机器的系统时区。
func TestNewTimezone(t *testing.T) {
	t.Run("非法时区报错", func(t *testing.T) {
		if _, err := New("Mars/Olympus"); err == nil {
			t.Fatal("非法时区应报错")
		}
	})

	t.Run("按配置的时区计算下次触发", func(t *testing.T) {
		tokyo, err := time.LoadLocation("Asia/Tokyo")
		if err != nil {
			t.Fatalf("加载时区: %v", err)
		}
		s, err := New("Asia/Tokyo")
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		nexts, err := s.Start([]Job{{Name: "t", Schedule: "0 8 * * *", Run: func(context.Context) error { return nil }}})
		defer func() { <-s.Stop().Done() }()
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		next := nexts[0].Next
		if h := next.In(tokyo).Hour(); h != 8 {
			t.Errorf("下次触发在东京时间 %d 点,期望 8 点", h)
		}
		if _, offset := next.Zone(); offset != 9*60*60 {
			t.Errorf("下次触发应带东京时区(UTC+9),得到偏移 %d 秒", offset)
		}
	})

	t.Run("空时区使用系统本地时区", func(t *testing.T) {
		s, err := New("")
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if loc := s.c.Location(); loc != time.Local {
			t.Errorf("未配置时区应为系统本地时区,得到 %v", loc)
		}
	})
}
