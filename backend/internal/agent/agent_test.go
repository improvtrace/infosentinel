package agent

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/schema"
	klog "github.com/go-kratos/kratos/v2/log"

	"github.com/tomasgdl/infosentinel/backend/internal/repository"
)

// chatCompletionBody is the minimal successful response of an OpenAI-compatible chat completion API.
const chatCompletionBody = `{"id":"chatcmpl-1","object":"chat.completion","created":1700000000,"model":"m",` +
	`"choices":[{"index":0,"message":{"role":"assistant","content":"OK"},"finish_reason":"stop"}],` +
	`"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4}}`

func TestReasoningFields(t *testing.T) {
	cases := []struct {
		name string
		llm  repository.LLMConfig
		want map[string]any
	}{
		{
			name: "unset effort falls back to the default",
			llm:  repository.LLMConfig{},
			want: map[string]any{"thinking": map[string]any{"type": "enabled"}, "reasoning_effort": "high"},
		},
		{
			name: "configured effort is sent as is",
			llm:  repository.LLMConfig{ReasoningEffort: repository.EffortLow},
			want: map[string]any{"thinking": map[string]any{"type": "enabled"}, "reasoning_effort": "low"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := reasoningFields(tc.llm)
			gotJSON, err := json.Marshal(got)
			if err != nil {
				t.Fatalf("marshal result: %v", err)
			}
			wantJSON, err := json.Marshal(tc.want)
			if err != nil {
				t.Fatalf("marshal expected value: %v", err)
			}
			if string(gotJSON) != string(wantJSON) {
				t.Errorf("reasoningFields() = %s, want %s", gotJSON, wantJSON)
			}
		})
	}
}

// TestNewChatModelSendsReasoning verifies that the reasoning config really lands in the request body:
// thinking mode is always requested explicitly, with the configured effort, and no temperature is
// sent (thinking mode ignores it anyway).
func TestNewChatModelSendsReasoning(t *testing.T) {
	cases := []struct {
		name        string
		llm         repository.LLMConfig
		wantBodySub []string
		notWant     []string
	}{
		{
			name:        "explicit effort present in request body",
			llm:         repository.LLMConfig{ReasoningEffort: "low"},
			wantBodySub: []string{`"thinking":{"type":"enabled"}`, `"reasoning_effort":"low"`},
		},
		{
			name:        "unset effort falls back to the default",
			llm:         repository.LLMConfig{},
			wantBodySub: []string{`"thinking":{"type":"enabled"}`, `"reasoning_effort":"high"`},
		},
		{
			name:    "temperature is never sent",
			llm:     repository.LLMConfig{ReasoningEffort: "max"},
			notWant: []string{"temperature"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// The goroutine serving the request is not the goroutine that asserts, so the request body
			// is passed over a channel
			bodies := make(chan []byte, 1)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, err := io.ReadAll(r.Body)
				if err != nil {
					t.Errorf("read request body: %v", err)
				}
				bodies <- raw
				w.Header().Set("Content-Type", "application/json")
				if _, err := io.WriteString(w, chatCompletionBody); err != nil {
					t.Errorf("write response: %v", err)
				}
			}))
			defer srv.Close()

			cfg := &repository.Config{LLM: tc.llm}
			cfg.LLM.BaseURL, cfg.LLM.Model, cfg.LLM.TimeoutSec = srv.URL, "test-model", 10
			cm, err := NewChatModel(t.Context(), cfg, "k")
			if err != nil {
				t.Fatalf("NewChatModel: %v", err)
			}
			msgs := []*schema.Message{{Role: schema.User, Content: "hi"}}
			if _, err := cm.Generate(t.Context(), msgs); err != nil {
				t.Fatalf("Generate: %v", err)
			}

			body := <-bodies
			if len(body) == 0 {
				t.Fatal("test server received no request")
			}
			for _, want := range tc.wantBodySub {
				if !strings.Contains(string(body), want) {
					t.Errorf("request body %s does not contain %s", body, want)
				}
			}
			for _, unwanted := range tc.notWant {
				if strings.Contains(string(body), unwanted) {
					t.Errorf("request body %s should not contain %q", body, unwanted)
				}
			}
		})
	}
}

func TestAgentRunUnderStepBudget(t *testing.T) {
	topic := repository.Topic{Name: "ai-agent", Prompt: "Follow AI Agent framework news."}
	toolStep := loopStep{tool: stubToolName, args: `{"q":"x"}`}
	report := loopStep{content: "Three AI things today\n\n## Models\n- GPT-5 released"}
	cases := []struct {
		name       string
		maxStep    int
		script     []loopStep
		wantCalls  int
		wantFinish bool // the last request is the call without tools
		wantWarn   bool
	}{
		{
			name:      "the model answers in the reserved turn",
			maxStep:   2,
			script:    []loopStep{toolStep, report},
			wantCalls: 2,
			wantWarn:  true,
		},
		{
			name:       "the model asks for tools again in the reserved turn",
			maxStep:    2,
			script:     []loopStep{toolStep, toolStep, report},
			wantCalls:  3,
			wantFinish: true,
			wantWarn:   true,
		},
		{
			name:      "the model finishes within the budget",
			maxStep:   6,
			script:    []loopStep{toolStep, report},
			wantCalls: 2,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := newLoopServer(t, tc.script...)
			capture := &captureLogger{}
			a, err := New(t.Context(), loopConfig(srv.srv.URL, tc.maxStep), Options{
				Group:  &Group{Name: topic.Name, Topics: []repository.Topic{topic}},
				APIKey: "k",
				Tools:  []tool.BaseTool{newStubTool(t)},
				Log:    klog.NewHelper(capture),
			})
			if err != nil {
				t.Fatalf("New: %v", err)
			}

			digest, err := a.Run(t.Context())
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if digest.Subject != "Three AI things today" || digest.Body != "## Models\n- GPT-5 released" {
				t.Errorf("digest = %+v, want the scripted report", digest)
			}
			if n := srv.count(); n != tc.wantCalls {
				t.Errorf("the model got %d requests, want %d", n, tc.wantCalls)
			}
			if has := srv.hasTools(t, tc.wantCalls-1); has == tc.wantFinish {
				t.Errorf("the last request offers tools = %v, want %v", has, !tc.wantFinish)
			}
			if warned := capture.hasLine("WARN agent step budget exhausted"); warned != tc.wantWarn {
				t.Errorf("budget warning logged = %v, want %v", warned, tc.wantWarn)
			}
		})
	}
}

func TestSplitSubjectBody(t *testing.T) {
	cases := []struct {
		name    string
		in      string
		subject string
		body    string
	}{
		{
			name:    "standard output",
			in:      "Three AI things today\n\n## Models\n- GPT-5 released [link](https://x.com)",
			subject: "Three AI things today",
			body:    "## Models\n- GPT-5 released [link](https://x.com)",
		},
		{
			name:    "title with leading hash",
			in:      "# Today's highlights\nBody",
			subject: "Today's highlights",
			body:    "Body",
		},
		{
			name:    "title only",
			in:      "Title only",
			subject: "Title only",
			body:    "",
		},
		{
			name:    "empty output",
			in:      "",
			subject: "今日资讯",
			body:    "本轮未产出内容。",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, b := splitSubjectBody(tc.in)
			if s != tc.subject {
				t.Errorf("subject = %q, want %q", s, tc.subject)
			}
			if b != tc.body {
				t.Errorf("body = %q, want %q", b, tc.body)
			}
		})
	}
}

func TestSystemPrompt(t *testing.T) {
	topic := repository.Topic{
		Name:   "ai-agent",
		Prompt: "Follow AI Agent framework news; ignore marketing fluff.",
	}
	got := systemPrompt(&Group{Name: topic.Name, Topics: []repository.Topic{topic}})

	for _, want := range []string{
		"个人信息情报员",
		"ai-agent",
		"Follow AI Agent framework news; ignore marketing fluff.", // topic prompt injected verbatim
		"fetch_rss",
		"fetch_webpage",
		"工作方法",
		"链接必须原样取自工具返回结果",        // link authenticity constraint
		"工具返回 error 表示该渠道本轮不可用", // 渠道失败时的处置规则
		"输出格式",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("系统提示词缺少 %q", want)
		}
	}
	// 日期放在启动消息里:系统提示词在各轮之间保持稳定,才能命中前缀缓存
	if today := time.Now().Format("2006-01-02"); strings.Contains(got, today) {
		t.Errorf("系统提示词不应包含日期 %q", today)
	}
	// 单主题组不出现多主题组专用段落
	for _, unwanted := range []string{"本组共同意图", "### 主题:"} {
		if strings.Contains(got, unwanted) {
			t.Errorf("单主题组系统提示词不应包含 %q", unwanted)
		}
	}
}

func TestSystemPromptGroup(t *testing.T) {
	topics := []repository.Topic{
		{Name: "world-situation", Prompt: "关注全球局势与金融。"},
		{Name: "policy", Prompt: "关注各国政策变更与解读。"},
	}
	got := systemPrompt(&Group{Name: "世界与政策", Goal: "全球动态与政策联动观察", Topics: topics})

	for _, want := range []string{
		"本组共同意图",                 // 多主题组的组意图段
		"全球动态与政策联动观察",            // 组 goal 注入
		"### 主题:world-situation", // 主题逐一分列
		"关注全球局势与金融。",             // 各主题 prompt 原文注入
		"### 主题:policy",
		"关注各国政策变更与解读。",
		"同时覆盖全部主题", // 多主题合并采集要求
	} {
		if !strings.Contains(got, want) {
			t.Errorf("多主题组系统提示词缺少 %q", want)
		}
	}
}

func TestKickoffMessage(t *testing.T) {
	now := time.Date(2026, 11, 11, 8, 0, 0, 0, time.UTC)

	single := kickoffMessage(&Group{
		Name:   "ai-agent",
		Topics: []repository.Topic{{Name: "ai-agent", Prompt: "p"}},
	}, now)
	if !strings.Contains(single, "开始执行主题「ai-agent」") || strings.Contains(single, "覆盖主题") {
		t.Errorf("单主题组启动消息口径不符: %q", single)
	}
	// 当前日期由启动消息提供(系统提示词保持稳定)
	if !strings.Contains(single, "2026-11-11") {
		t.Errorf("启动消息应包含当前日期: %q", single)
	}

	multi := kickoffMessage(&Group{
		Name: "世界与政策",
		Topics: []repository.Topic{
			{Name: "world-situation", Prompt: "p"},
			{Name: "policy", Prompt: "p"},
		},
	}, now)
	if !strings.Contains(multi, "开始执行分组「世界与政策」") ||
		!strings.Contains(multi, "覆盖主题:world-situation、policy") {
		t.Errorf("多主题组启动消息应列出全部主题: %q", multi)
	}
}

func TestSynthesisSystemPrompt(t *testing.T) {
	got := synthesisSystemPrompt("按重要性排序合并")
	for _, want := range []string{
		"资讯编辑",
		"按重要性排序合并", // 订阅的合成提示词原文注入
		"输出格式",
		"HTML 正文片段", // HTML 输出契约
		"<script>",  // 危险标签禁令
		"代码围栏",      // 禁止围栏包裹全文
	} {
		if !strings.Contains(got, want) {
			t.Errorf("合成系统提示词缺少 %q", want)
		}
	}
	// 日期放在用户消息里:系统提示词保持稳定,才能命中前缀缓存
	if today := time.Now().Format("2006-01-02"); strings.Contains(got, today) {
		t.Errorf("合成系统提示词不应包含日期 %q", today)
	}
}

func TestRenderParts(t *testing.T) {
	now := time.Date(2026, 11, 11, 8, 0, 0, 0, time.UTC)
	parts := []*Digest{
		{Subject: "AI 周报", Body: "## 模型\n- A 发布"},
		{Subject: "Go 动态", Body: "## Go\n- B 发布"},
	}
	got := renderParts(parts, now)
	for _, want := range []string{
		"2 份主题报告",
		"2026-11-11", // 当前日期由用户消息提供(系统提示词保持稳定)
		"AI 周报",      // 每份报告的标题
		"## 模型",      // 每份报告的正文
		"Go 动态",
		"--- 第 1 份报告 ---",
		"--- 第 2 份报告 ---",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("合成材料缺少 %q", want)
		}
	}
}

func TestSynthesizeSinglePartShortCircuits(t *testing.T) {
	// 单主题无需合并:直接返回该份报告(cfg 为零值,不应触发任何模型调用)
	part := &Digest{Subject: "唯一主题", Body: "正文"}
	got, err := Synthesize(context.Background(), &repository.Config{}, repository.DefaultSynthesis, "", []*Digest{part})
	if err != nil {
		t.Fatalf("单份报告不应报错: %v", err)
	}
	if got != part {
		t.Errorf("单份报告应原样返回,得到 %+v", got)
	}
	if _, err := Synthesize(context.Background(), &repository.Config{}, "", "", nil); err == nil {
		t.Error("空报告列表应报错")
	}
}

func TestPlanGroupsSingleTopicShortCircuits(t *testing.T) {
	// 单主题订阅直接成组,不触发任何模型调用(cfg 为零值)
	topics := []repository.Topic{{Name: "ai-agent", Prompt: "关注 AI"}}
	groups, err := PlanGroups(context.Background(), &repository.Config{}, "", topics)
	if err != nil {
		t.Fatalf("单主题分组不应报错: %v", err)
	}
	if len(groups) != 1 || groups[0].Name != "ai-agent" || len(groups[0].Topics) != 1 {
		t.Errorf("单主题应自成一组,得到 %+v", groups)
	}
	if _, err := PlanGroups(context.Background(), &repository.Config{}, "", nil); err == nil {
		t.Error("空主题列表应报错")
	}
}

// intentServer is a minimal model double for intent grouping: it replies with the scripted bodies
// in order and records every request.
type intentServer struct {
	mu       sync.Mutex
	bodies   []string
	requests []map[string]any
	srv      *httptest.Server
}

func newIntentServer(t *testing.T, bodies ...string) *intentServer {
	t.Helper()
	s := &intentServer{bodies: bodies}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request body: %v", err)
		}
		s.mu.Lock()
		s.requests = append(s.requests, body)
		raw := `{"error":{"message":"rejected"}}`
		status := http.StatusInternalServerError
		if len(s.bodies) > 0 {
			status = http.StatusOK
			raw, s.bodies = s.bodies[0], s.bodies[1:]
		}
		s.mu.Unlock()

		if status != http.StatusOK {
			http.Error(w, raw, status)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"id": "chatcmpl-1", "object": "chat.completion", "created": 1700000000, "model": "m",
			"choices": []map[string]any{{"index": 0, "message": map[string]any{"role": "assistant", "content": raw}, "finish_reason": "stop"}},
			"usage":   map[string]any{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2},
		}); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *intentServer) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.requests)
}

func (s *intentServer) request(t *testing.T, i int) map[string]any {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requests[i]
}

// intentTopics is two topics to group; the model is expected to merge them into one group.
var intentTopics = []repository.Topic{
	{Name: "alpha", Prompt: "关注 alpha"},
	{Name: "beta", Prompt: "关注 beta"},
}

const validIntentJSON = `{"groups":[{"name":"合并组","goal":"一起采集","topics":["alpha","beta"]}]}`

func TestPlanGroupsUsesJSONOutput(t *testing.T) {
	srv := newIntentServer(t, validIntentJSON)

	groups, err := PlanGroups(t.Context(), planConfig(srv.srv.URL), "k", intentTopics)
	if err != nil {
		t.Fatalf("PlanGroups: %v", err)
	}
	if len(groups) != 1 || groups[0].Name != "合并组" || len(groups[0].Topics) != 2 {
		t.Errorf("groups = %+v, want one merged group", groups)
	}

	req := srv.request(t, 0)
	if _, has := req["tools"]; has {
		t.Errorf("no tools should be sent for intent grouping: %v", req["tools"])
	}
	format, _ := req["response_format"].(map[string]any)
	if format["type"] != "json_object" {
		t.Errorf("response_format should request a JSON object, got %v", req["response_format"])
	}
	// 日期只出现在用户消息里,系统提示词保持稳定
	system := messagesOf(t, req)[0]["content"].(string)
	user := messagesOf(t, req)[1]["content"].(string)
	if today := time.Now().Format("2006-01-02"); strings.Contains(system, today) || !strings.Contains(user, today) {
		t.Errorf("date should be in the user message, system = %q, user = %q", system, user)
	}
}

func TestPlanGroupsRetriesWithProblems(t *testing.T) {
	// The first grouping drops a topic; the retry receives the problem and succeeds
	bad := `{"groups":[{"name":"g","goal":"","topics":["alpha"]}]}`
	srv := newIntentServer(t, bad, validIntentJSON)

	groups, err := PlanGroups(t.Context(), planConfig(srv.srv.URL), "k", intentTopics)
	if err != nil {
		t.Fatalf("PlanGroups: %v", err)
	}
	if len(groups) != 1 || len(groups[0].Topics) != 2 {
		t.Errorf("groups = %+v, want the fixed grouping", groups)
	}
	if n := srv.count(); n != 2 {
		t.Fatalf("want 2 requests, got %d", n)
	}
	// The retry carries the earlier conversation plus the problem list
	msgs := messagesOf(t, srv.request(t, 1))
	if len(msgs) != 4 {
		t.Fatalf("the retry should carry 4 messages, got %d", len(msgs))
	}
	if feedback, _ := msgs[3]["content"].(string); !strings.Contains(feedback, "not assigned to any group") {
		t.Errorf("the problem list should name the missing topic, got %q", feedback)
	}
}

func TestParseIntents(t *testing.T) {
	topics := []repository.Topic{
		{Name: "world-situation", Prompt: "p1"},
		{Name: "policy", Prompt: "p2"},
		{Name: "security", Prompt: "p3"},
	}

	t.Run("合法分组", func(t *testing.T) {
		in := `{"groups":[
			{"name":"世界与政策","goal":"全球动态联动","topics":["world-situation","policy"]},
			{"name":"安全","goal":"威胁情报","topics":["security"]}
		]}`
		groups, err := parseIntents(in, topics)
		if err != nil {
			t.Fatalf("合法分组不应报错: %v", err)
		}
		if len(groups) != 2 {
			t.Fatalf("应得到 2 组,得到 %d 组", len(groups))
		}
		if groups[0].Name != "世界与政策" || groups[0].Goal != "全球动态联动" || len(groups[0].Topics) != 2 {
			t.Errorf("第一组内容不符: %+v", groups[0])
		}
		if len(groups[1].Topics) != 1 || groups[1].Topics[0].Name != "security" {
			t.Errorf("第二组内容不符: %+v", groups[1])
		}
	})

	t.Run("代码围栏包裹", func(t *testing.T) {
		in := "```json\n{\"groups\":[{\"name\":\"g\",\"goal\":\"\",\"topics\":[\"world-situation\",\"policy\",\"security\"]}]}\n```"
		groups, err := parseIntents(in, topics)
		if err != nil {
			t.Fatalf("围栏包裹的 JSON 应可解析: %v", err)
		}
		if len(groups) != 1 || len(groups[0].Topics) != 3 {
			t.Errorf("围栏解析结果不符: %+v", groups)
		}
	})

	t.Run("非法 JSON", func(t *testing.T) {
		if _, err := parseIntents("我不是 JSON", topics); err == nil {
			t.Error("非法 JSON 应报错")
		}
	})

	for _, tc := range []struct {
		name string
		in   string
	}{
		{"空分组", `{"groups":[]}`},
		{"组名为空", `{"groups":[{"name":"","goal":"","topics":["world-situation"]}]}`},
		{"组名为空且组非空但无主题", `{"groups":[{"name":"g","goal":"","topics":[]}]}`},
		{"未知主题", `{"groups":[{"name":"g","goal":"","topics":["no-such"]}]}`},
		{"主题重复分配", `{"groups":[
			{"name":"g1","goal":"","topics":["world-situation"]},
			{"name":"g2","goal":"","topics":["world-situation"]}]}`},
		{"组名重复", `{"groups":[
			{"name":"g","goal":"","topics":["world-situation"]},
			{"name":"g","goal":"","topics":["policy"]}]}`},
		{"遗漏主题", `{"groups":[{"name":"g","goal":"","topics":["world-situation","policy"]}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := parseIntents(tc.in, topics); err == nil {
				t.Errorf("%s 应校验失败", tc.name)
			}
		})
	}
}
