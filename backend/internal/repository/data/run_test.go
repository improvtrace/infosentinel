package data

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/tomasgdl/infosentinel/backend/internal/repository"
)

// TestRunRecords 验证运行记录的生命周期:收尾写入实测时长与结果,
// 重启时残留的 running 记录被清理,已收尾的不受影响。
func TestRunRecords(t *testing.T) {
	start := func(t *testing.T, d *Data) int64 {
		t.Helper()
		id, err := d.StartRun(context.Background(), "情报日报", "manual")
		if err != nil {
			t.Fatalf("StartRun: %v", err)
		}
		return id
	}

	t.Run("成功收尾写入实测时长与报告", func(t *testing.T) {
		d := newTestData(t)
		ctx := context.Background()
		id := start(t, d)
		result := repository.RunResult{
			Subject:   "标题",
			Body:      "正文",
			Artifacts: []string{"local://默认空间/2026-12-23/a.html"},
			Duration:  5 * time.Second,
		}
		if err := d.FinishRun(ctx, id, result); err != nil {
			t.Fatalf("FinishRun: %v", err)
		}
		got, err := d.GetRun(ctx, id)
		if err != nil {
			t.Fatalf("GetRun: %v", err)
		}
		if got.Status != repository.RunStatusSuccess || got.Subject != "标题" || got.Body != "正文" {
			t.Errorf("成功记录不符: %+v", got)
		}
		if got.Duration != 5*time.Second {
			t.Errorf("时长应是调用方传入的实测值,得到 %v", got.Duration)
		}
		if got.FinishedAt.IsZero() || len(got.Artifacts) != 1 || got.Error != "" {
			t.Errorf("结束时间、产物与错误字段不符: %+v", got)
		}
	})

	t.Run("没有产物时写回空数组", func(t *testing.T) {
		d := newTestData(t)
		ctx := context.Background()
		id := start(t, d)
		if err := d.FinishRun(ctx, id, repository.RunResult{Duration: time.Second}); err != nil {
			t.Fatalf("FinishRun: %v", err)
		}
		got, err := d.GetRun(ctx, id)
		if err != nil {
			t.Fatalf("GetRun: %v", err)
		}
		if got.Artifacts == nil || len(got.Artifacts) != 0 {
			t.Errorf("产物应为空数组而不是 null,得到 %#v", got.Artifacts)
		}
	})

	t.Run("失败收尾写入错误信息", func(t *testing.T) {
		d := newTestData(t)
		ctx := context.Background()
		id := start(t, d)
		result := repository.RunResult{Err: errors.New("任务已取消(停机或配置重载)"), Duration: time.Second}
		if err := d.FinishRun(ctx, id, result); err != nil {
			t.Fatalf("FinishRun: %v", err)
		}
		got, err := d.GetRun(ctx, id)
		if err != nil {
			t.Fatalf("GetRun: %v", err)
		}
		if got.Status != repository.RunStatusFailed || got.Error != result.Err.Error() {
			t.Errorf("失败记录不符: %+v", got)
		}
	})

	t.Run("收尾不存在的记录静默返回", func(t *testing.T) {
		d := newTestData(t)
		if err := d.FinishRun(context.Background(), 99999, repository.RunResult{}); err != nil {
			t.Errorf("记录不存在应静默返回,得到 %v", err)
		}
	})

	t.Run("重启时清理残留的 running 记录", func(t *testing.T) {
		d := newTestData(t)
		ctx := context.Background()
		stale := start(t, d)
		const reason = "服务重启,运行中断"

		n, err := d.FailStaleRuns(ctx, reason)
		if err != nil {
			t.Fatalf("FailStaleRuns: %v", err)
		}
		if n != 1 {
			t.Errorf("应清理 1 条残留记录,得到 %d", n)
		}
		got, err := d.GetRun(ctx, stale)
		if err != nil {
			t.Fatalf("GetRun: %v", err)
		}
		if got.Status != repository.RunStatusFailed || got.Error != reason || got.FinishedAt.IsZero() {
			t.Errorf("残留记录应被标记为失败: %+v", got)
		}
	})

	t.Run("清理不影响已收尾的记录", func(t *testing.T) {
		d := newTestData(t)
		ctx := context.Background()
		done := start(t, d)
		if err := d.FinishRun(ctx, done, repository.RunResult{Subject: "已推送", Duration: time.Second}); err != nil {
			t.Fatalf("FinishRun: %v", err)
		}

		n, err := d.FailStaleRuns(ctx, "不应影响")
		if err != nil {
			t.Fatalf("FailStaleRuns: %v", err)
		}
		if n != 0 {
			t.Errorf("没有残留记录时不应有变更,得到 %d", n)
		}
		got, err := d.GetRun(ctx, done)
		if err != nil {
			t.Fatalf("GetRun: %v", err)
		}
		if got.Status != repository.RunStatusSuccess || got.Subject != "已推送" {
			t.Errorf("已收尾的记录不应被改写: %+v", got)
		}
	})
}
