package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	klog "github.com/go-kratos/kratos/v2/log"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/components/tool/utils"
	"github.com/cloudwego/eino/compose"
	"github.com/cloudwego/eino/flow/agent/react"
	"github.com/cloudwego/eino/schema"

	"github.com/tomasgdl/infosentinel/backend/internal/repository"
)

func TestNewLoop(t *testing.T) {
	cases := []struct {
		name   string
		steps  int
		rounds int
		graph  int
	}{
		{name: "even budget keeps its limit and gains the reserved turn", steps: 30, rounds: 15, graph: 31},
		{name: "odd budget is unchanged", steps: 25, rounds: 12, graph: 25},
		{name: "one round", steps: 2, rounds: 1, graph: 3},
		{name: "a single step leaves no round", steps: 1, rounds: 0, graph: 1},
		{name: "a non-positive budget leaves no round", steps: 0, rounds: 0, graph: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lp := newLoop(tc.steps, nil)
			if lp.rounds != tc.rounds {
				t.Errorf("rounds = %d, want %d", lp.rounds, tc.rounds)
			}
			if got := lp.graphSteps(); got != tc.graph {
				t.Errorf("graphSteps() = %d, want %d", got, tc.graph)
			}
		})
	}
}

func TestToolRounds(t *testing.T) {
	msgs := []*schema.Message{
		{Role: schema.System, Content: "system"},
		{Role: schema.User, Content: "kickoff"},
		{Role: schema.Assistant, ToolCalls: []schema.ToolCall{{
			ID: "call_1", Function: schema.FunctionCall{Name: stubToolName, Arguments: `{"q":"x"}`},
		}}},
		{Role: schema.Tool, Content: `{"note":"stub"}`, ToolCallID: "call_1"},
		{Role: schema.Assistant, Content: "still thinking"},
		{Role: schema.Assistant, ToolCalls: []schema.ToolCall{{ID: "call_2"}}},
		nil,
	}
	if got := toolRounds(msgs); got != 2 {
		t.Errorf("toolRounds() = %d, want 2: only assistant messages that asked for tools count", got)
	}
	if got := toolRounds(nil); got != 0 {
		t.Errorf("toolRounds(nil) = %d, want 0", got)
	}
}

func TestLoopModifier(t *testing.T) {
	cases := []struct {
		name     string
		steps    int    // the configured budget
		rounds   int    // rounds already spent in the conversation
		appended string // the prompt added to the conversation, "" for none
		spent    bool
	}{
		{name: "rounds left: the conversation is handed over unchanged", steps: 6, rounds: 1},
		{name: "last round ahead: the model is told to spend it well", steps: 6, rounds: 2, appended: lastRoundPrompt},
		{name: "rounds over: the model is told to answer", steps: 6, rounds: 3, appended: budgetExhaustedPrompt, spent: true},
		{name: "no round at all: the model is told to answer at once", steps: 1, rounds: 0, appended: budgetExhaustedPrompt, spent: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lp := newLoop(tc.steps, nil)
			input := spentConversation(tc.rounds)
			size := len(input)

			got := lp.modifier()(t.Context(), input)

			want := size
			if tc.appended != "" {
				want++
				last := got[len(got)-1]
				if last.Role != schema.User || last.Content != tc.appended {
					t.Errorf("appended message = %s %q, want the prompt", last.Role, last.Content)
				}
			}
			if len(got) != want {
				t.Errorf("modifier returned %d messages, want %d", len(got), want)
			}
			if len(input) != size {
				t.Errorf("the input conversation grew to %d messages, want %d", len(input), size)
			}
			if lp.spent() != tc.spent {
				t.Errorf("spent() = %v, want %v", lp.spent(), tc.spent)
			}
			if kept := lp.conversation(); len(kept) != size {
				t.Errorf("kept %d messages, want the %d before the prompt", len(kept), size)
			}
		})
	}
}

func TestLoopRun(t *testing.T) {
	toolStep := loopStep{tool: stubToolName, args: `{"q":"x"}`}
	report := loopStep{content: "Report"}
	cases := []struct {
		name       string
		steps      int // the configured budget
		script     []loopStep
		wantCalls  int    // requests made to the model
		wantFinish bool   // the last request is the call without tools
		wantRole   string // the role of the last message of the last in-loop request
		wantPrompt string // the prompt at the end of the last in-loop request
		wantSpent  bool
	}{
		{
			name:       "the model answers in the reserved turn",
			steps:      2,
			script:     []loopStep{toolStep, report},
			wantCalls:  2,
			wantFinish: false,
			wantRole:   "user",
			wantPrompt: budgetExhaustedPrompt,
			wantSpent:  true,
		},
		{
			name:       "the model asks for tools again in the reserved turn",
			steps:      2,
			script:     []loopStep{toolStep, toolStep, report},
			wantCalls:  3,
			wantFinish: true,
			wantRole:   "user",
			wantPrompt: budgetExhaustedPrompt,
			wantSpent:  true,
		},
		{
			name:      "the model finishes within the budget",
			steps:     6,
			script:    []loopStep{toolStep, report},
			wantCalls: 2,
			wantRole:  "tool",
		},
		{
			name:       "the model is warned before its last round",
			steps:      4,
			script:     []loopStep{toolStep, report},
			wantCalls:  2,
			wantRole:   "user",
			wantPrompt: lastRoundPrompt,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := newLoopServer(t, tc.script...)
			cm, err := NewChatModel(t.Context(), loopConfig(srv.srv.URL, tc.steps), "k")
			if err != nil {
				t.Fatalf("NewChatModel: %v", err)
			}
			lp := newLoop(tc.steps, cm)
			ra := newLoopAgent(t, cm, lp, newStubTool(t))

			out, err := lp.run(t.Context(), ra, []*schema.Message{{Role: schema.User, Content: "go"}})
			if err != nil {
				t.Fatalf("run: %v", err)
			}
			if out == nil || out.Content != report.content {
				t.Fatalf("run returned %+v, want the report %q", out, report.content)
			}

			last := tc.wantCalls - 1
			if n := srv.count(); n != tc.wantCalls {
				t.Errorf("the model got %d requests, want %d", n, tc.wantCalls)
			}
			if has := srv.hasTools(t, last); has != !tc.wantFinish {
				t.Errorf("the last request offers tools = %v, want %v", has, !tc.wantFinish)
			}
			inLoop := last
			if tc.wantFinish {
				inLoop--
			}
			loopMsgs := srv.messages(t, inLoop)
			if got := roleContentOf(loopMsgs[len(loopMsgs)-1]); got.role != tc.wantRole ||
				(tc.wantPrompt != "" && got.content != tc.wantPrompt) {
				t.Errorf("request %d ends with %+v, want role %q and content %q",
					inLoop, got, tc.wantRole, tc.wantPrompt)
			}
			if tc.wantFinish {
				// The finish call is handed the conversation up to the tool results of the spent round,
				// followed by the order to answer.
				finish := srv.messages(t, last)
				n := len(finish)
				if got := roleContentOf(finish[n-1]); got != (roleContent{"user", budgetExhaustedPrompt}) {
					t.Errorf("the finish call ends with %+v, want the finish prompt", got)
				}
				if got := roleContentOf(finish[n-2]); got.role != "tool" {
					t.Errorf("the message before the finish prompt is %s, want the tool result", got.role)
				}
			}
			if lp.spent() != tc.wantSpent {
				t.Errorf("spent() = %v, want %v", lp.spent(), tc.wantSpent)
			}
		})
	}
}

func TestLoopRunReturnsOtherErrors(t *testing.T) {
	srv := newLoopServer(t, loopStep{status: http.StatusInternalServerError})
	cm, err := NewChatModel(t.Context(), loopConfig(srv.srv.URL, 2), "k")
	if err != nil {
		t.Fatalf("NewChatModel: %v", err)
	}
	lp := newLoop(2, cm)
	ra := newLoopAgent(t, cm, lp, newStubTool(t))

	_, err = lp.run(t.Context(), ra, []*schema.Message{{Role: schema.User, Content: "go"}})
	if err == nil || errors.Is(err, compose.ErrExceedMaxSteps) {
		t.Fatalf("run returned %v, want the error of the model call", err)
	}
	if n := srv.count(); n != 1 {
		t.Errorf("a failed model call was followed by %d more requests, want none", n-1)
	}
}

// stubToolName is the tool the model double calls in the loop tests.
const stubToolName = "lookup"

// stubToolInput is the argument of the stub tool.
type stubToolInput struct {
	Q string `json:"q"`
}

// newStubTool returns a tool that answers every call with a fixed note.
func newStubTool(t *testing.T) tool.InvokableTool {
	t.Helper()
	tk, err := utils.InferTool(stubToolName, "returns a fixed note",
		func(context.Context, *stubToolInput) (string, error) {
			return `{"note":"stub"}`, nil
		})
	if err != nil {
		t.Fatalf("create the stub tool: %v", err)
	}
	return tk
}

// newLoopAgent compiles a ReAct agent that runs under the given loop.
func newLoopAgent(t *testing.T, cm model.ToolCallingChatModel, lp *loop, tools ...tool.BaseTool) *react.Agent {
	t.Helper()
	ra, err := react.NewAgent(t.Context(), &react.AgentConfig{
		ToolCallingModel: cm,
		ToolsConfig:      compose.ToolsNodeConfig{Tools: tools},
		MessageModifier:  lp.modifier(),
		MaxStep:          lp.graphSteps(),
	})
	if err != nil {
		t.Fatalf("create react agent: %v", err)
	}
	return ra
}

// loopConfig returns an LLM config that points at the model double and spends steps steps.
func loopConfig(base string, steps int) *repository.Config {
	cfg := &repository.Config{LLM: repository.LLMConfig{BaseURL: base, Model: "test-model", TimeoutSec: 10}}
	cfg.LLM.MaxStep = steps
	return cfg
}

// spentConversation returns a conversation in which the model has spent rounds rounds of tool calling.
func spentConversation(rounds int) []*schema.Message {
	msgs := []*schema.Message{
		{Role: schema.System, Content: "system"},
		{Role: schema.User, Content: "kickoff"},
	}
	for i := range rounds {
		id := fmt.Sprintf("call_%d", i)
		msgs = append(msgs,
			&schema.Message{Role: schema.Assistant, ToolCalls: []schema.ToolCall{{
				ID: id, Function: schema.FunctionCall{Name: stubToolName, Arguments: `{"q":"x"}`},
			}}},
			&schema.Message{Role: schema.Tool, Content: `{"note":"stub"}`, ToolCallID: id},
		)
	}
	return msgs
}

// loopStep is one scripted answer of the model double: a call of tool with args, plain content, or an
// error status.
type loopStep struct {
	status  int    // when set, the request is answered with this status code
	tool    string // tool call: the name of the tool
	args    string // tool call: the arguments as JSON text
	content string // plain text answer
}

// loopServer is a model double for the ReAct loop: it answers with the scripted steps in order, with
// a 500 once they run out, and records every request body.
type loopServer struct {
	mu       sync.Mutex
	steps    []loopStep
	requests []map[string]any
	srv      *httptest.Server
}

func newLoopServer(t *testing.T, steps ...loopStep) *loopServer {
	t.Helper()
	s := &loopServer{steps: steps}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request body: %v", err)
		}
		s.mu.Lock()
		s.requests = append(s.requests, body)
		callID := fmt.Sprintf("call_%d", len(s.requests))
		step := loopStep{status: http.StatusInternalServerError}
		if len(s.steps) > 0 {
			step, s.steps = s.steps[0], s.steps[1:]
		}
		s.mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		if step.status != 0 {
			w.WriteHeader(step.status)
			_, _ = fmt.Fprint(w, `{"error":{"message":"rejected","type":"invalid_request_error"}}`)
			return
		}
		message := map[string]any{"role": "assistant", "content": step.content}
		finish := "stop"
		if step.tool != "" {
			message["content"] = nil
			message["tool_calls"] = []map[string]any{{
				"id": callID, "type": "function",
				"function": map[string]any{"name": step.tool, "arguments": step.args},
			}}
			finish = "tool_calls"
		}
		if err := json.NewEncoder(w).Encode(map[string]any{
			"id": "chatcmpl-1", "object": "chat.completion", "created": 1700000000, "model": "m",
			"choices": []map[string]any{{"index": 0, "message": message, "finish_reason": finish}},
			"usage":   map[string]any{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2},
		}); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	t.Cleanup(s.srv.Close)
	return s
}

// count returns the number of requests received so far.
func (s *loopServer) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.requests)
}

// request returns the body of the request at index i.
func (s *loopServer) request(t *testing.T, i int) map[string]any {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if i >= len(s.requests) {
		t.Fatalf("only %d requests, cannot get the one at index %d", len(s.requests), i)
	}
	return s.requests[i]
}

// hasTools reports whether request i offered tools to the model.
func (s *loopServer) hasTools(t *testing.T, i int) bool {
	t.Helper()
	_, ok := s.request(t, i)["tools"]
	return ok
}

// messages returns the messages of request i.
func (s *loopServer) messages(t *testing.T, i int) []map[string]any {
	t.Helper()
	msgs, ok := s.request(t, i)["messages"].([]any)
	if !ok || len(msgs) == 0 {
		t.Fatalf("request %d carries no messages", i)
	}
	out := make([]map[string]any, 0, len(msgs))
	for _, m := range msgs {
		msg, ok := m.(map[string]any)
		if !ok {
			t.Fatalf("request %d carries a message that is not an object", i)
		}
		out = append(out, msg)
	}
	return out
}

// roleContent is the role and the text content of a message of a recorded request.
type roleContent struct {
	role    string
	content string
}

// roleContentOf reads the role and the content of a recorded message.
func roleContentOf(m map[string]any) roleContent {
	role, _ := m["role"].(string)
	content, _ := m["content"].(string)
	return roleContent{role: role, content: content}
}

// captureLogger collects log lines for assertions, rendered as "LEVEL message key=value".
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

// hasLine reports whether a logged line starts with prefix.
func (c *captureLogger) hasLine(prefix string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, line := range c.lines {
		if strings.HasPrefix(line, prefix) {
			return true
		}
	}
	return false
}
