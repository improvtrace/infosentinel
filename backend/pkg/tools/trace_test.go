package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	klog "github.com/go-kratos/kratos/v2/log"

	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/schema"
)

// captureLogger 收集日志行,供断言。解析规则与项目文本日志一致:
// 奇数个参数时首参是消息,其余两两成对。
type captureLogger struct {
	mu    sync.Mutex
	lines []string
}

func (c *captureLogger) Log(level klog.Level, keyvals ...any) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	parts := make([]string, 0, len(keyvals)/2+2)
	parts = append(parts, level.String())
	fields := keyvals
	if len(keyvals)%2 == 1 {
		parts = append(parts, fmt.Sprint(keyvals[0]))
		fields = keyvals[1:]
	}
	for i := 0; i+1 < len(fields); i += 2 {
		parts = append(parts, fmt.Sprintf("%v=%v", fields[i], fields[i+1]))
	}
	c.lines = append(c.lines, strings.Join(parts, " "))
	return nil
}

func (c *captureLogger) snapshot() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string{}, c.lines...)
}

// stubTool 是固定输出的工具。
type stubTool struct {
	name string
	out  string
	err  error
}

func (s *stubTool) Info(_ context.Context) (*schema.ToolInfo, error) {
	return &schema.ToolInfo{Name: s.name}, nil
}

func (s *stubTool) InvokableRun(_ context.Context, _ string, _ ...tool.Option) (string, error) {
	return s.out, s.err
}

func TestTraced(t *testing.T) {
	t.Run("没有日志时原样返回", func(t *testing.T) {
		inner := &stubTool{name: "t"}
		if got := Traced(inner, nil); got != tool.InvokableTool(inner) {
			t.Error("log 为 nil 时应返回原工具")
		}
	})

	cases := []struct {
		name       string
		toolName   string
		out        string
		err        error
		wantLevel  string
		wantFields []string
		notWant    []string
	}{
		{
			name:       "正常调用记录条数",
			toolName:   "fetch_rss",
			out:        `{"items":[{},{},{}]}`,
			wantLevel:  "INFO",
			wantFields: []string{"tool=fetch_rss", "items=3", "args={\"url\":\"https://a.com\"}"},
			notWant:    []string{"tool_error"},
		},
		{
			name:       "results 字段也计入条数",
			toolName:   "search_web",
			out:        `{"results":[{},{}]}`,
			wantLevel:  "INFO",
			wantFields: []string{"tool=search_web", "items=2"},
		},
		{
			name:       "输出里的 error 记为警告",
			toolName:   "fetch_rss",
			out:        `{"error":"fetch failed: timeout"}`,
			wantLevel:  "WARN",
			wantFields: []string{"tool=fetch_rss", "tool_error=fetch failed: timeout"},
		},
		{
			name:       "Go 错误记为警告",
			toolName:   "fetch_rss",
			out:        "",
			err:        errors.New("boom"),
			wantLevel:  "WARN",
			wantFields: []string{"error=boom"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			capture := &captureLogger{}
			inner := &stubTool{name: tc.toolName, out: tc.out, err: tc.err}
			wrapped := Traced(inner, klog.NewHelper(capture))

			out, err := wrapped.InvokableRun(t.Context(), `{"url":"https://a.com"}`)
			if out != tc.out || !errors.Is(err, tc.err) {
				t.Fatalf("包装应原样透传结果,得到 out=%q err=%v", out, err)
			}

			lines := capture.snapshot()
			if len(lines) != 1 {
				t.Fatalf("应记录一行日志,得到 %d 行: %q", len(lines), lines)
			}
			line := lines[0]
			if want := tc.wantLevel + " tool call "; !strings.HasPrefix(line, want) {
				t.Errorf("日志应以 %q 开头,得到 %q", strings.TrimSpace(want), line)
			}
			for _, want := range tc.wantFields {
				if !strings.Contains(line, want) {
					t.Errorf("日志 %q 未包含 %q", line, want)
				}
			}
			for _, notWant := range tc.notWant {
				if strings.Contains(line, notWant) {
					t.Errorf("日志 %q 不应包含 %q", line, notWant)
				}
			}
		})
	}

	t.Run("过长的参数被截断", func(t *testing.T) {
		capture := &captureLogger{}
		wrapped := Traced(&stubTool{name: "fetch_webpage", out: `{"content":"x"}`}, klog.NewHelper(capture))

		if _, err := wrapped.InvokableRun(t.Context(), `{"url":"`+strings.Repeat("a", 500)+`"}`); err != nil {
			t.Fatalf("不应报错: %v", err)
		}
		lines := capture.snapshot()
		if len(lines) != 1 {
			t.Fatalf("应记录一行日志,得到 %d 行", len(lines))
		}
		if n := strings.Count(lines[0], "a"); n > maxLoggedArgsChars {
			t.Errorf("参数应截断到 %d 字符,日志里出现了 %d 个 a", maxLoggedArgsChars, n)
		}
		if !strings.Contains(lines[0], "duration=") {
			t.Errorf("日志应包含耗时: %q", lines[0])
		}
	})
}
