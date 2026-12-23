// Package logger 基于 kratos log 构建可读文本日志:一行一条,写入文件并同步输出到 stdout。
//
// 输出格式:
//
//	2026-11-12 15:04:05 INFO  server started version=dev subscriptions=3
//	2026-11-12 15:04:05 WARN  storage space password resolve failed, accessing without password space=archive error="密码未配置"
//
// 埋点约定:
//   - Infow/Warnw(消息, k, v, ...):首参为英文消息文案,其余两两成对渲染为 key=value;
//     空串或含空格等特殊字符的值自动加引号
//   - Infof/Warnf(格式串, ...):经 kratos Helper 以 (msg, 文本) 成对传入,渲染为纯文本消息
//   - 级别即语义:INFO 记成功事件,失败走 WARN/ERROR,不再附加 status 字段
package logger

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	klog "github.com/go-kratos/kratos/v2/log"
)

// Options 是日志初始化参数(来自引导配置 config.yaml 的 log 段)。
type Options struct {
	// Path 是日志文件路径;目录不存在会自动创建。
	Path string
	// Level 是日志级别:DEBUG / INFO / WARN / ERROR(不区分大小写,默认 INFO)。
	Level string
}

// timeLayout 是日志时间戳格式(本地时区,秒级精度)。
const timeLayout = "2006-01-02 15:04:05"

// textLogger 把 kratos 的 keyvals 渲染为单行可读文本。
type textLogger struct {
	mu sync.Mutex
	w  io.Writer
}

// Log 实现 kratos log.Logger:输出 "时间 级别 消息 key=value ..."。
func (l *textLogger) Log(level klog.Level, keyvals ...any) error {
	var b strings.Builder
	b.WriteString(time.Now().Format(timeLayout))
	b.WriteByte(' ')
	b.WriteString(fmt.Sprintf("%-5s", level.String()))

	msg, fields := splitKeyvals(keyvals)
	b.WriteByte(' ')
	b.WriteString(msg)
	appendFields(&b, fields)

	l.mu.Lock()
	defer l.mu.Unlock()
	_, err := fmt.Fprintln(l.w, b.String())
	return err
}

// splitKeyvals 拆出消息文案与结构化字段:
//   - 奇数个参数(Infow 惯例):首参即消息,其余两两成对;
//   - 偶数个参数且以 msg 打头(Helper 的 Infof/Warnf 惯例):第二参为消息;
//   - 其余偶数情况:无消息,全部按字段渲染。
func splitKeyvals(keyvals []any) (msg string, fields []any) {
	n := len(keyvals)
	switch {
	case n == 0:
		return "(no message)", nil
	case n%2 == 1:
		return singleLine(fmt.Sprint(keyvals[0])), keyvals[1:]
	case n >= 2:
		if k, ok := keyvals[0].(string); ok && k == klog.DefaultMessageKey {
			return singleLine(fmt.Sprint(keyvals[1])), keyvals[2:]
		}
	}
	return "", keyvals
}

// appendFields 以 key=value 追加结构化字段。
func appendFields(b *strings.Builder, keyvals []any) {
	for i := 0; i+1 < len(keyvals); i += 2 {
		key := fmt.Sprint(keyvals[i])
		if key == "" {
			key = "key"
		}
		b.WriteByte(' ')
		b.WriteString(key)
		b.WriteByte('=')
		b.WriteString(fieldValue(keyvals[i+1]))
	}
}

// fieldValue 渲染字段值:string/error 取文本,其余走 fmt;需要时加引号。
func fieldValue(v any) string {
	switch t := v.(type) {
	case string:
		return quoteIfNeeded(t)
	case error:
		return quoteIfNeeded(t.Error())
	default:
		return quoteIfNeeded(fmt.Sprint(v))
	}
}

// quoteIfNeeded 给空串或含空格/引号/等号/不可见字符的值加 Go 引号。
func quoteIfNeeded(s string) string {
	if s == "" {
		return `""`
	}
	needsQuote := strings.ContainsAny(s, ` "'=`) ||
		strings.ContainsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsPrint(r) })
	if needsQuote {
		return strconv.Quote(s)
	}
	return s
}

// singleLine 保证消息单行:含换行/制表等不可见字符时整体转义加引号。
func singleLine(s string) string {
	if strings.ContainsFunc(s, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return strconv.Quote(s)
	}
	return s
}

type fileCloser struct{ f *os.File }

func (c *fileCloser) Close() error { return c.f.Close() }

// New 初始化 kratos 日志:可读文本写入 Path 并同步 stdout。
// 返回的 Helper 供全服务使用;Closer 在进程退出时关闭文件(可为 nil)。
func New(opts Options) (*klog.Helper, io.Closer, error) {
	level := parseLevel(opts.Level)

	if err := os.MkdirAll(filepath.Dir(opts.Path), 0o755); err != nil {
		return nil, nil, fmt.Errorf("创建日志目录: %w", err)
	}
	f, err := os.OpenFile(opts.Path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, nil, fmt.Errorf("打开日志文件 %s: %w", opts.Path, err)
	}

	out := io.MultiWriter(f, os.Stdout)
	filtered := klog.NewFilter(&textLogger{w: out}, klog.FilterLevel(level))
	helper := klog.NewHelper(filtered)

	return helper, &fileCloser{f: f}, nil
}

// NewDiscard 返回丢弃日志的 Helper(测试/工具场景)。
func NewDiscard() *klog.Helper {
	return klog.NewHelper(klog.NewStdLogger(io.Discard))
}

// parseLevel 解析日志级别字符串。
func parseLevel(s string) klog.Level {
	switch strings.ToUpper(strings.TrimSpace(s)) {
	case "DEBUG":
		return klog.LevelDebug
	case "WARN", "WARNING":
		return klog.LevelWarn
	case "ERROR":
		return klog.LevelError
	default:
		return klog.LevelInfo
	}
}
