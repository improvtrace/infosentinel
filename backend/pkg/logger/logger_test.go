package logger

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestTextLogFormat 验证 Infow(消息, k, v) 渲染为 "时间 级别 消息 key=value" 行。
func TestTextLogFormat(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "test.log")
	h, closer, err := New(Options{Path: path, Level: "DEBUG"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer closer.Close()

	h.Infow("subscription run completed", "subscription", "demo", "duration", "1.2s")
	h.Infow("group collection completed", "group", "带 空格", "count", 2, "flag", true)
	h.Warnf("password resolve failed space=%s", "arch")

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取日志: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 3 {
		t.Fatalf("日志行数 = %d, want 3", len(lines))
	}

	// 时间戳格式:YYYY-MM-DD HH:MM:SS
	stamp := regexp.MustCompile(`^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2} `)
	if !stamp.MatchString(lines[0]) {
		t.Errorf("首行缺时间戳前缀: %q", lines[0])
	}

	// 消息与字段:级别对齐渲染为 "INFO  消息 k=v"
	if !strings.Contains(lines[0], "INFO  subscription run completed subscription=demo duration=1.2s") {
		t.Errorf("首行渲染不符: %q", lines[0])
	}
	// 含空格的值加引号,普通类型值原样输出
	if !strings.Contains(lines[1], `group="带 空格" count=2 flag=true`) {
		t.Errorf("第二行渲染不符: %q", lines[1])
	}
	// Warnf 经 Helper 以 (msg, 文本) 成对传入,渲染为纯文本消息
	if !strings.Contains(lines[2], "WARN  password resolve failed space=arch") {
		t.Errorf("第三行渲染不符: %q", lines[2])
	}
}

// TestTextLogEmptyValue 验证空值与多行消息的渲染。
func TestTextLogEmptyValue(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.log")
	h, closer, err := New(Options{Path: path, Level: "DEBUG"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer closer.Close()

	h.Infow("password missing", "space", "")
	h.Warnw("multi\nline message", "err", "x")

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取日志: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 2 {
		t.Fatalf("日志应保持单行一条,实际行数 = %d", len(lines))
	}
	if !strings.Contains(lines[0], `space=""`) {
		t.Errorf("空值应加引号: %q", lines[0])
	}
	if !strings.Contains(lines[1], `"multi\nline message"`) {
		t.Errorf("多行消息应转义加引号: %q", lines[1])
	}
}

// TestParseLevel 验证级别解析与默认值。
func TestParseLevel(t *testing.T) {
	cases := map[string]string{"debug": "DEBUG", "WARN": "WARN", "error": "ERROR", "": "INFO", "x": "INFO"}
	for in, want := range cases {
		if got := parseLevel(in).String(); got != want {
			t.Errorf("parseLevel(%q) = %s, want %s", in, got, want)
		}
	}
}
