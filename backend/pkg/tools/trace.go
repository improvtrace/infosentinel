package tools

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	klog "github.com/go-kratos/kratos/v2/log"

	"github.com/cloudwego/eino/components/tool"
)

// maxLoggedArgsChars is the maximum length of the tool arguments in the log.
const maxLoggedArgsChars = 200

// toolEnvelope is the common shape of tool outputs: on failure there is an error
// field, and on success the items sit in one of the array fields.
type toolEnvelope struct {
	Error   string            `json:"error"`
	Items   []json.RawMessage `json:"items"`
	Results []json.RawMessage `json:"results"`
	Repos   []json.RawMessage `json:"repos"`
}

// Traced returns a wrapper around the tool that logs its calls: each call records
// the tool name, an argument summary, the number of returned items, the elapsed
// time and any error. This makes it possible to replay the timing and the
// failures of the collection process step by step from the logs. When log is nil,
// the tool is returned unchanged.
func Traced(inner tool.InvokableTool, log *klog.Helper) tool.InvokableTool {
	if log == nil {
		return inner
	}
	info, err := inner.Info(context.Background())
	if err != nil || info == nil {
		return inner
	}
	return &tracedTool{InvokableTool: inner, name: info.Name, log: log}
}

// tracedTool is a tool wrapper with call logging.
type tracedTool struct {
	tool.InvokableTool
	name string
	log  *klog.Helper
}

// InvokableRun runs the tool and logs one call.
func (t *tracedTool) InvokableRun(ctx context.Context, argumentsInJSON string, opts ...tool.Option) (string, error) {
	start := time.Now()
	out, err := t.InvokableTool.InvokableRun(ctx, argumentsInJSON, opts...)
	t.logCall(argumentsInJSON, out, err, time.Since(start))
	return out, err
}

// logCall writes one call: it logs WARN when the tool returned an error (a Go
// error or an error field in the output), and otherwise logs the number of
// returned items.
func (t *tracedTool) logCall(args, out string, err error, elapsed time.Duration) {
	kvs := []any{
		"tool call",
		"tool",
		t.name,
		"args",
		truncate(strings.TrimSpace(args), maxLoggedArgsChars),
		"duration",
		elapsed.Round(time.Millisecond).String(),
	}
	var env toolEnvelope
	hasEnv := json.Unmarshal([]byte(out), &env) == nil
	if hasEnv && env.Error != "" {
		kvs = append(kvs, "tool_error", env.Error)
	}
	if err != nil {
		kvs = append(kvs, "error", err.Error())
	}
	if err != nil || (hasEnv && env.Error != "") {
		t.log.Warnw(kvs...)
		return
	}
	kvs = append(kvs, "items", len(env.Items)+len(env.Results)+len(env.Repos))
	t.log.Infow(kvs...)
}
