package main

import (
	"strings"
	"testing"
	"time"

	"github.com/tomasgdl/infosentinel/backend/internal/runner"
)

func TestDisplayWidth(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want int
	}{
		{"空串", "", 0},
		{"纯 ASCII", "deepseek", 8},
		{"中文按 2 列", "模型服务", 8},
		{"中英文混排", "搜索服务(deepseek)", 18},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := displayWidth(tc.in); got != tc.want {
				t.Errorf("displayWidth(%q) = %d,期望 %d", tc.in, got, tc.want)
			}
		})
	}
}

func TestFormatProbe(t *testing.T) {
	report := &runner.PreflightReport{
		At: time.Date(2026, 12, 23, 15, 29, 27, 0, time.Local),
		Checks: []runner.Check{
			{Name: runner.CheckLLM, OK: true, Message: "连通正常", Duration: "11ms"},
			{Name: "搜索服务(deepseek)", Message: `Post "https://x.example.com": connection refused`, Duration: "2s"},
			{Name: "搜索服务(tavily)", Skipped: true, Message: "未配置密钥"},
		},
	}

	lines := strings.Split(strings.TrimSuffix(formatProbe(report), "\n"), "\n")
	if len(lines) != 7 {
		t.Fatalf("应有 7 行(标题 1 + 检查项 3 + 空行 1 + 未通过明细 2),得到 %d:\n%s", len(lines), strings.Join(lines, "\n"))
	}

	if !strings.HasPrefix(lines[0], "环境探测 2026-12-23 15:29:27") {
		t.Errorf("首行应是带时间的标题,得到 %q", lines[0])
	}

	// 三种结果各自的行:结果、名称、耗时、说明
	want := []string{"通过", "未通过", "跳过"}
	for i, w := range want {
		if !strings.HasPrefix(lines[i+1], "  "+w) {
			t.Errorf("第 %d 行应以 %q 开头,得到 %q", i+2, w, lines[i+1])
		}
	}
	if !strings.Contains(lines[1], "11ms") {
		t.Errorf("通过的项应有耗时,得到 %q", lines[1])
	}
	if strings.Contains(lines[1], "连通正常") {
		t.Errorf("通过的项不重复固定说明,得到 %q", lines[1])
	}
	if !strings.Contains(lines[3], "未配置密钥") {
		t.Errorf("跳过的项应在行尾注明原因,得到 %q", lines[3])
	}
	if strings.Contains(lines[2], "connection refused") {
		t.Errorf("未通过项的错误信息不应挤在表格行里,得到 %q", lines[2])
	}

	// 各栏按显示宽度对齐:名称一栏的起始列在所有行相同
	col := func(line, name string) int { return displayWidth(line[:strings.Index(line, name)]) }
	if col(lines[1], "模型服务") != col(lines[2], "搜索服务(deepseek)") || col(lines[1], "模型服务") != col(lines[3], "搜索服务(tavily)") {
		t.Errorf("名称一栏未对齐:\n%s", strings.Join(lines[1:4], "\n"))
	}
	// 耗时一栏同理
	if col(lines[1], "11ms") != col(lines[2], "2s") {
		t.Errorf("耗时一栏未对齐:\n%s", strings.Join(lines[1:3], "\n"))
	}

	if lines[4] != "" || lines[5] != "未通过 1 项:" {
		t.Errorf("未通过明细应有空行与计数标题,得到 %q / %q", lines[4], lines[5])
	}
	if lines[6] != `  搜索服务(deepseek): Post "https://x.example.com": connection refused` {
		t.Errorf("未通过明细应带名称与错误信息,得到 %q", lines[6])
	}
}

func TestFormatProbeAllPassed(t *testing.T) {
	report := &runner.PreflightReport{
		At:     time.Date(2026, 12, 23, 15, 29, 27, 0, time.Local),
		Checks: []runner.Check{{Name: runner.CheckLLM, OK: true, Duration: "9ms"}},
	}

	out := formatProbe(report)
	if strings.Contains(out, "未通过") {
		t.Errorf("全部通过时不应出现未通过段落,得到:\n%s", out)
	}
	if lines := strings.Count(strings.TrimSuffix(out, "\n"), "\n") + 1; lines != 2 {
		t.Errorf("应有标题与 1 个检查项共 2 行,得到 %d:\n%s", lines, out)
	}
}

func TestFailedChecks(t *testing.T) {
	report := &runner.PreflightReport{Checks: []runner.Check{
		{Name: "a", OK: true},
		{Name: "b", Skipped: true},
		{Name: "c", Message: "x"},
	}}

	failed := failedChecks(report)
	if len(failed) != 1 || failed[0].Name != "c" {
		t.Errorf("只应返回未通过的 c,得到 %+v", failed)
	}
}
