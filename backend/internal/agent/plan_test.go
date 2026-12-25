package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/tomasgdl/infosentinel/backend/internal/repository"
)

// planStep is one scripted response of the model double: when status is 200 it returns content
// according to its type, otherwise it returns that status code.
type planStep struct {
	status  int
	tool    string // tool call: the arguments as JSON text
	content string // plain text content (plain JSON output mode)
	blank   bool   // return whitespace-only content
}

// planServer is a model double: it responds with the scripted steps in order and records every
// request body.
type planServer struct {
	mu       sync.Mutex
	steps    []planStep
	requests []map[string]any
	srv      *httptest.Server
}

func newPlanServer(t *testing.T, steps ...planStep) *planServer {
	t.Helper()
	s := &planServer{steps: steps}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request body: %v", err)
		}
		s.mu.Lock()
		s.requests = append(s.requests, body)
		step := planStep{status: http.StatusInternalServerError}
		if len(s.steps) > 0 {
			step, s.steps = s.steps[0], s.steps[1:]
		}
		s.mu.Unlock()

		if step.status != http.StatusOK {
			http.Error(w, fmt.Sprintf(`{"error":{"message":"rejected","type":"invalid_request_error"}}`), step.status)
			return
		}
		message := map[string]any{"role": "assistant", "content": step.content}
		if step.blank {
			message["content"] = "   "
		}
		if step.tool != "" {
			message["content"] = nil
			message["tool_calls"] = []map[string]any{{
				"id": "call_1", "type": "function",
				"function": map[string]any{"name": planToolName, "arguments": step.tool},
			}}
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"id": "chatcmpl-1", "object": "chat.completion", "created": 1700000000, "model": "m",
			"choices": []map[string]any{{"index": 0, "message": message, "finish_reason": "stop"}},
			"usage":   map[string]any{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2},
		}); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *planServer) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.requests)
}

// request returns the request body at index i.
func (s *planServer) request(t *testing.T, i int) map[string]any {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if i >= len(s.requests) {
		t.Fatalf("only %d requests, cannot get the one at index %d", len(s.requests), i)
	}
	return s.requests[i]
}

func planConfig(base string, thinking string) *repository.Config {
	return &repository.Config{LLM: repository.LLMConfig{BaseURL: base, Model: "test-model", TimeoutSec: 5, Thinking: thinking}}
}

// planTopics is two topics: one states its report sections, the other has only a focus point list.
var planTopics = []repository.Topic{
	{Name: "alpha", Prompt: "聚焦示例领域的动态,重点:\n- **国内**:国内的新发布\n- **海外**:海外的重大变化\n报告用中文撰写:按「国内政策 / 海外政策」分节。"},
	{Name: "beta", Prompt: "关注另一领域的进展:\n- 产品:产品发布与更新\n- 研究:研究进展\n报告按要点分组。"},
}

// needJSON builds the JSON of one valid need; mutate rewrites individual fields.
func needJSON(id, topic, section, q string, mutate ...func(map[string]any)) string {
	m := map[string]any{
		"id": id, "topic": topic, "intent": "要找 " + topic + " 的信息",
		"where":   map[string]any{"kinds": []string{"发布机构官网"}, "languages": []string{"zh"}, "region": "", "freshness_hours": 48},
		"queries": []map[string]any{{"q": q, "site": "", "lang": "zh"}},
		"method":  "search", "weight": map[string]any{"authority": 3, "recency": 2, "relevance": 3},
		"sections": []string{section}, "min_items": 3,
	}
	for _, f := range mutate {
		f(m)
	}
	raw, err := json.Marshal(m)
	if err != nil {
		panic(err)
	}
	return string(raw)
}

// with returns a mutation that sets the field to the given value.
func with(key string, value any) func(map[string]any) {
	return func(m map[string]any) { m[key] = value }
}

// queries returns a list of queries that carry only a search term.
func queries(texts ...string) []map[string]any {
	out := make([]map[string]any, len(texts))
	for i, t := range texts {
		out[i] = map[string]any{"q": t}
	}
	return out
}

// validPlanJSON is a valid plan covering both topics: one plain-text search, one English feed
// discovery, and one with a section taken from the list labels.
func validPlanJSON() string {
	return `{"needs":[` +
		needJSON("n1", "alpha", "国内政策", "发布 通知") + `,` +
		needJSON("n2", "alpha", "海外政策", "", with("queries", []map[string]any{{"q": "policy announcement", "lang": "en"}}), with("method", "feed")) + `,` +
		needJSON("n3", "beta", "产品", "release notes") + `]}`
}

func assertValidPlan(t *testing.T, plan *IndexPlan) {
	t.Helper()
	if plan == nil || len(plan.Needs) != 3 {
		t.Fatalf("want 3 needs, got %+v", plan)
	}
	n := plan.Needs[1]
	if n.Topic != "alpha" || n.Method != MethodFeed || len(n.Queries) != 1 || n.Queries[0].Lang != "en" {
		t.Errorf("second need does not match: %+v", n)
	}
	if plan.Needs[2].Sections[0] != "产品" {
		t.Errorf("beta's section should be taken from the focus point labels, got %v", plan.Needs[2].Sections)
	}
}

func TestPlanForcedTool(t *testing.T) {
	srv := newPlanServer(t, planStep{status: 200, tool: validPlanJSON()})

	plan, err := Plan(t.Context(), planConfig(srv.srv.URL, repository.ThinkingDisabled), "k", PlanInput{Topics: planTopics})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	assertValidPlan(t, plan)

	req := srv.request(t, 0)
	tools, _ := req["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("want 1 bound tool, request body: %v", req["tools"])
	}
	fn := tools[0].(map[string]any)["function"].(map[string]any)
	if fn["name"] != planToolName {
		t.Errorf("tool name = %v", fn["name"])
	}
	if choice, _ := req["tool_choice"].(map[string]any); choice["type"] != "function" {
		t.Errorf("the specific tool should be forced, tool_choice = %v", req["tool_choice"])
	} else if choice["function"].(map[string]any)["name"] != planToolName {
		t.Errorf("forced tool name does not match: %v", req["tool_choice"])
	}
	// The tool's parameter definition describes every field, and the model fills them in
		// accordingly; every field is required, and nullable ones are left as empty strings or
		// empty arrays
	params := fn["parameters"].(map[string]any)
	props, _ := params["properties"].(map[string]any)
	needsProp, _ := props["needs"].(map[string]any)
	if needsProp == nil || !strings.Contains(needsProp["description"].(string), "每个主题 3 到 6 条") {
		t.Errorf("needs should carry a field description: %v", needsProp)
	}
	itemProps, _ := needsProp["items"].(map[string]any)["properties"].(map[string]any)
	if intent, _ := itemProps["intent"].(map[string]any); intent == nil || intent["description"] != "要找什么,一句话" {
		t.Errorf("intent should carry a field description: %v", itemProps["intent"])
	}
	if req, _ := needsProp["items"].(map[string]any)["required"].([]any); len(req) != 9 {
		t.Errorf("all 9 need fields should be required, got %v", req)
	}
}

func TestPlanJSONMode(t *testing.T) {
	// Thinking mode does not support forcing a specific tool: ask for plain JSON output directly
	// and tolerate code fences
	srv := newPlanServer(t, planStep{status: 200, content: "```json\n" + validPlanJSON() + "\n```"})

	plan, err := Plan(t.Context(), planConfig(srv.srv.URL, repository.ThinkingEnabled), "k", PlanInput{Topics: planTopics})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	assertValidPlan(t, plan)

	req := srv.request(t, 0)
	if _, has := req["tools"]; has {
		t.Errorf("no tools should be sent in thinking mode: %v", req["tools"])
	}
	system := systemPromptOf(t, req)
	if !strings.Contains(system, "严格只输出一个 JSON 对象") || strings.Contains(system, planToolName) {
		t.Errorf("system prompt should ask for plain JSON output, got:\n%s", system)
	}
}

func TestPlanFallsBackWhenToolChoiceRejected(t *testing.T) {
	// The first request is rejected (400) with its forced tool_choice; switching to plain JSON
	// output then succeeds
	srv := newPlanServer(t, planStep{status: http.StatusBadRequest}, planStep{status: 200, content: validPlanJSON()})

	plan, err := Plan(t.Context(), planConfig(srv.srv.URL, repository.ThinkingDisabled), "k", PlanInput{Topics: planTopics})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	assertValidPlan(t, plan)

	if n := srv.count(); n != 2 {
		t.Fatalf("want 2 requests, got %d", n)
	}
	if _, has := srv.request(t, 1)["tools"]; has {
		t.Error("no tools should be sent after falling back to plain JSON output")
	}
}

func TestPlanDoesNotFallBackOnOtherErrors(t *testing.T) {
	// Authentication failures, rate limiting and server errors do not mean "tool not accepted", so
	// switching to another output mode is pointless
	for _, status := range []int{http.StatusUnauthorized, http.StatusTooManyRequests, http.StatusInternalServerError} {
		srv := newPlanServer(t, planStep{status: status})
		_, err := Plan(t.Context(), planConfig(srv.srv.URL, repository.ThinkingDisabled), "k", PlanInput{Topics: planTopics})
		if err == nil || !strings.Contains(err.Error(), "index plan call failed") {
			t.Errorf("HTTP %d: error = %v, want a failed call", status, err)
		}
		if n := srv.count(); n != 1 {
			t.Errorf("HTTP %d: should not retry, got %d requests", status, n)
		}
	}
}

func TestPlanRetriesWithProblems(t *testing.T) {
	// The first plan has four problems: a topic without needs, a domain restriction with a
	// protocol, a section not among the topic's sections, and a duplicate id
	bad := `{"needs":[` +
		needJSON("n1", "alpha", "不存在的栏目", "发布 通知", with("queries", []map[string]any{{"q": "发布 通知", "site": "https://gov.example.com/x", "lang": "zh"}})) + `,` +
		needJSON("n1", "alpha", "国内政策", "另一条") + `]}`
	srv := newPlanServer(t, planStep{status: 200, tool: bad}, planStep{status: 200, tool: validPlanJSON()})

	plan, err := Plan(t.Context(), planConfig(srv.srv.URL, repository.ThinkingDisabled), "k", PlanInput{Topics: planTopics})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	assertValidPlan(t, plan)

	if n := srv.count(); n != 2 {
		t.Fatalf("want 2 requests, got %d", n)
	}
	msgs := messagesOf(t, srv.request(t, 1))
	if len(msgs) != 4 {
		t.Fatalf("the retry should carry the earlier conversation (system, input, model output, problem list), "+
			"got %d messages", len(msgs))
	}
	if msgs[2]["role"] != "assistant" || !strings.Contains(msgs[2]["content"].(string), `"needs"`) {
		t.Errorf("message 3 should be the model's first plan, got %v", msgs[2])
	}
	feedback := msgs[3]["content"].(string)
	for _, want := range []string{
		`topic "beta" has no needs`,
		`site "https://gov.example.com/x" must be a bare domain`,
		`report section "不存在的栏目" is not among the sections of topic "alpha" (国内政策, 海外政策)`,
		`has a duplicate id`,
	} {
		if !strings.Contains(feedback, want) {
			t.Errorf("problem list should contain %q, got:\n%s", want, feedback)
		}
	}
}

func TestPlanFailsAfterRetry(t *testing.T) {
	bad := `{"needs":[` + needJSON("n1", "alpha", "国内政策", "发布 通知") + `]}`
	srv := newPlanServer(t, planStep{status: 200, content: bad}, planStep{status: 200, content: bad})

	_, err := Plan(t.Context(), planConfig(srv.srv.URL, repository.ThinkingEnabled), "k", PlanInput{Topics: planTopics})
	if err == nil {
		t.Fatal("want an error when both plans have problems")
	}
	if !strings.Contains(err.Error(), "index plan is unusable") || !strings.Contains(err.Error(), `topic "beta" has no needs`) {
		t.Errorf("the error should carry the last problem list, got %v", err)
	}
	if n := srv.count(); n != 2 {
		t.Errorf("should retry only once (2 requests in total), got %d", n)
	}
}

func TestPlanBlankAndMissingOutput(t *testing.T) {
	cases := []struct {
		name  string
		step  planStep
		think string
	}{
		{"plain JSON mode returns blank content", planStep{status: 200, blank: true}, repository.ThinkingEnabled},
		{"plain JSON mode content is not JSON", planStep{status: 200, content: "好的,这是计划:……"}, repository.ThinkingEnabled},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := newPlanServer(t, tc.step, tc.step)
			if _, err := Plan(t.Context(), planConfig(srv.srv.URL, tc.think), "k", PlanInput{Topics: planTopics}); err == nil {
				t.Fatal("want an error")
			}
		})
	}
}

func TestPlanInputMaterial(t *testing.T) {
	previous := &IndexPlan{Needs: []*Need{{ID: "n1", Topic: "alpha", Intent: "旧需求", Queries: []Query{{Q: "旧检索式"}}}}}
	srv := newPlanServer(t, planStep{status: 200, content: validPlanJSON()})

	in := PlanInput{
		Topics:    planTopics,
		Synthesis: "合并成一份报告",
		Previous:  previous,
		Outcomes:  []NeedOutcome{{NeedID: "n1", Candidates: 9, Selected: 3, Reported: 2, Gap: "海外信息偏少"}},
		Overrides: &PlanOverrides{
			FixedQueries:  []FixedQuery{{Topic: "beta", Query: Query{Q: "指定 检索式", Site: "example.org"}}},
			ExcludeKinds:  []string{"社交平台"},
			RequiredNeeds: []string{"必须覆盖产品发布"},
			Note:          "每周至少一条",
		},
	}
	if _, err := Plan(t.Context(), planConfig(srv.srv.URL, repository.ThinkingEnabled), "k", in); err != nil {
		t.Fatalf("Plan: %v", err)
	}
	user := messagesOf(t, srv.request(t, 0))[1]["content"].(string)

	for _, want := range []string{
		"=== 主题:alpha ===", "报告栏目:国内政策、海外政策",
		"=== 主题:beta ===", "报告栏目:产品、研究",
		"=== 合成指令 ===", "合并成一份报告",
		"=== 上一期计划 ===", `"id":"n1"`,
		"n1 候选 9,入选 3,进报告 2,缺口:海外信息偏少",
		"- 主题 beta 必须加入检索式:指定 检索式 site:example.org",
		"- 排除的位置类型:社交平台", "- 必须覆盖的需求:必须覆盖产品发布", "- 备注:每周至少一条",
	} {
		if !strings.Contains(user, want) {
			t.Errorf("input material should contain %q, got:\n%s", want, user)
		}
	}
}

// TestPlanPromptNamesNoSite is a regression guard for the constraint that no information source
// site is built in at run time.
func TestPlanPromptNamesNoSite(t *testing.T) {
	for _, useTool := range []bool{true, false} {
		prompt := planSystemPrompt(useTool)
		if strings.Contains(prompt, "http") || strings.Contains(prompt, "www.") || strings.Contains(prompt, ".com") {
			t.Errorf("system prompt should not contain URLs:\n%s", prompt)
		}
		for _, site := range []string{"Reuters", "BBC", "NHK", "hnrss", "Hacker News", "GitHub", "FreeBuf", "澎湃", "联合早报", "新华社"} {
			if strings.Contains(prompt, site) {
				t.Errorf("system prompt should not name the site %q", site)
			}
		}
		if useTool != strings.Contains(prompt, planToolName) {
			t.Errorf("useTool=%v: the prompt's reference to the tool is wrong", useTool)
		}
		for _, rule := range []string{"到哪里索引", "site 限定", "沿用原 id", "修正优先于你的判断"} {
			if !strings.Contains(prompt, rule) {
				t.Errorf("prompt should contain the rule %q", rule)
			}
		}
	}
}

func TestReportSections(t *testing.T) {
	cases := []struct {
		name   string
		prompt string
		want   []string
	}{
		{"stated sections take precedence", "按「A / B、C」分节", []string{"A", "B", "C"}},
		{"focus point labels when none are stated", "重点:\n- 局势:地缘政治\n- **金融**:宏观数据\n  * 人才劳务:政策\n报告按要点分组", []string{"局势", "金融", "人才劳务"}},
		{"labels with fullwidth colons", "重点:\n- 漏洞:新披露的漏洞\n- 补丁:厂商补丁", []string{"漏洞", "补丁"}},
		{"empty when neither exists", "只写了一段话,没有列表也没有写明栏目", nil},
		{"overlong text is not taken as a label", "重点:\n- 这一条太长了不应该被当作标签因为标签一般都很短:内容", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ReportSections(repository.Topic{Name: "t", Prompt: tc.prompt})
			if strings.Join(got, "|") != strings.Join(tc.want, "|") {
				t.Errorf("ReportSections = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestParsePlanNormalizes(t *testing.T) {
	raw := `{"needs":[` +
		`{"id":"  ","topic":" alpha ","intent":"  要找的东西  ","where":{"kinds":[" 官网 ","官网",""],"languages":["ZH"],"region":"","freshness_hours":24},` +
		`"queries":[{"q":"  发布   通知 ","site":"GOV.Example.com","lang":"ZH"}],"method":"","weight":{"authority":3,"recency":2,"relevance":3},"sections":[" 国内政策 "],"min_items":2}` +
		`,` + needJSON("n2", "beta", "产品", "release notes") + `]}`

	plan, err := parsePlan(raw, PlanInput{Topics: planTopics})
	if err != nil {
		t.Fatalf("parsePlan: %v", err)
	}
	n := plan.Needs[0]
	if n.ID != "n1" || n.Topic != "alpha" || n.Intent != "要找的东西" {
		t.Errorf("a missing id should be filled in and whitespace trimmed: %+v", n)
	}
	if n.Method != MethodSearch {
		t.Errorf("a missing method should default to search, got %q", n.Method)
	}
	if strings.Join(n.Where.Kinds, "|") != "官网" {
		t.Errorf("location kinds should drop blank and duplicate items, got %v", n.Where.Kinds)
	}
	if len(n.Queries) != 1 || n.Queries[0].Q != "发布 通知" || n.Queries[0].Site != "gov.example.com" || n.Queries[0].Lang != "zh" {
		t.Errorf("queries should be canonical: %+v", n.Queries)
	}
	if strings.Join(n.Sections, "|") != "国内政策" {
		t.Errorf("sections should be trimmed: %v", n.Sections)
	}
}

func TestParsePlanListsAllProblems(t *testing.T) {
	raw := `{"needs":[
		{"id":"n1","topic":"ghost","intent":"x","where":{"kinds":["a"],"languages":["zh"],"freshness_hours":24},"queries":[{"q":"a"}],"weight":{"authority":3,"recency":2,"relevance":3},"sections":["x"],"min_items":1},
		{"id":"n2","topic":"alpha","intent":"","where":{"kinds":[],"languages":[],"freshness_hours":0},"queries":[],"method":"crawl","weight":{"authority":0,"recency":9,"relevance":3},"sections":[],"min_items":99},
		{"id":"n2","topic":"alpha","intent":"y","where":{"kinds":["a"],"languages":["zh"],"freshness_hours":24},"queries":[{"q":"a","site":"https://x.example.com/p"},{"q":""},{"q":"b"},{"q":"c"},{"q":"d"},{"q":"e"},{"q":"f"}],"weight":{"authority":3,"recency":2,"relevance":3},"sections":["国内政策","瞎编的"],"min_items":1},
		{"id":"n4","topic":"beta","intent":"z","where":{"kinds":["a"],"languages":["zh"],"freshness_hours":24},"queries":[{"q":"release"}],"weight":{"authority":3,"recency":2,"relevance":3},"sections":["产品"],"min_items":1}
	]}`

	_, err := parsePlan(raw, PlanInput{Topics: planTopics})
	if err == nil {
		t.Fatal("want problems to be reported")
	}
	for _, want := range []string{
		`need n1 refers to an unknown topic "ghost"`,
		`need n2 is missing intent`, `has an empty where.kinds`, `has an empty where.languages`, `where.freshness_hours must be at least 1`,
		`should have 1 to 5 queries but has 0`,
		`invalid method "crawl"`, `weight values must each be between 1 and 5`, `min_items must be between 1 and 10`,
		`specifies no report section`,
		`has a duplicate id`,
		`site "https://x.example.com/p" must be a bare domain`, `has an empty query`,
		`should have 1 to 5 queries but has 7`,
		`report section "瞎编的" is not among the sections of topic "alpha"`,
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("problem list should contain %q, got:\n%v", want, err)
		}
	}
	// The need whose section matches should not be reported; the one referring to an unknown
	// topic is not checked field by field
	if strings.Contains(err.Error(), `need n4 `) || strings.Contains(err.Error(), `need n1 is missing`) {
		t.Errorf("items without problems should not be reported, got:\n%v", err)
	}
}

func TestParsePlanTotalQueriesCap(t *testing.T) {
	// 8 needs × 5 queries = 40, exactly the maximum; one more exceeds it
	var needs []string
	for i := 1; i <= 8; i++ {
		topic, section := "alpha", "国内政策"
		if i > 4 {
			topic, section = "beta", "产品"
		}
		var texts []string
		for j := 1; j <= maxQueriesPerNeed; j++ {
			texts = append(texts, fmt.Sprintf("第 %d 条需求的第 %d 个检索式", i, j))
		}
		needs = append(needs, needJSON(fmt.Sprintf("n%d", i), topic, section, "", with("queries", queries(texts...))))
	}
	atCap := `{"needs":[` + strings.Join(needs, ",") + `]}`
	if _, err := parsePlan(atCap, PlanInput{Topics: planTopics}); err != nil {
		t.Errorf("reaching the maximum exactly should pass, got %v", err)
	}

	over := `{"needs":[` + strings.Join(needs, ",") + `,` + needJSON("n9", "beta", "产品", "多出来的一条") + `]}`
	_, err := parsePlan(over, PlanInput{Topics: planTopics})
	if err == nil || !strings.Contains(err.Error(), "total number of queries 41 exceeds the maximum of 40") {
		t.Errorf("exceeding the maximum should fail, got %v", err)
	}
}

func TestParsePlanSectionsUncheckedWithoutStructure(t *testing.T) {
	// When no sections can be parsed from the topic prompt, section values are not checked, but
	// sections are still required
	topics := []repository.Topic{{Name: "free", Prompt: "只写了一段话"}}
	raw := `{"needs":[` + needJSON("n1", "free", "任意栏目", "任意检索式") + `]}`
	if _, err := parsePlan(raw, PlanInput{Topics: topics}); err != nil {
		t.Errorf("section values should not be checked when there is no section structure, got %v", err)
	}

	empty := `{"needs":[` + needJSON("n1", "free", "任意栏目", "任意检索式", with("sections", []string{})) + `]}`
	if _, err := parsePlan(empty, PlanInput{Topics: topics}); err == nil {
		t.Error("empty sections should still fail")
	}
}

func TestApplyOverrides(t *testing.T) {
	base := `{"needs":[` +
		needJSON("n1", "alpha", "国内政策", "",
			with("queries", []map[string]any{{"q": "发布 通知", "site": "gov.example.com", "lang": "zh"}, {"q": "征求意见"}}),
			with("where", map[string]any{"kinds": []string{"发布机构官网", "社交平台"}, "languages": []string{"zh"}, "freshness_hours": 48})) + `,` +
		needJSON("n2", "beta", "产品", "release notes",
			with("where", map[string]any{"kinds": []string{"官方代码托管平台", "社交平台"}, "languages": []string{"en"}, "freshness_hours": 24})) + `]}`
	in := PlanInput{
		Topics: planTopics,
		Overrides: &PlanOverrides{
			FixedQueries: []FixedQuery{
				{Topic: "alpha", Query: Query{Q: "发布 通知", Site: "GOV.example.com", Lang: "ZH"}}, // already present (differing only in case), should not be added again
				{Topic: "beta", Query: Query{Q: "用户指定", Site: "example.org"}},                   // missing, should become a need of its own
				{Topic: "beta", Query: Query{Q: ""}},                                            // empty query is ignored
			},
			ExcludeKinds: []string{"社交平台"},
		},
	}

	plan, err := parsePlan(base, in)
	if err != nil {
		t.Fatalf("parsePlan: %v", err)
	}
	if len(plan.Needs) != 3 {
		t.Fatalf("want 3 needs, got %d: %+v", len(plan.Needs), plan.Needs)
	}
	if got := plan.Needs[0].Where.Kinds; strings.Join(got, "|") != "发布机构官网" {
		t.Errorf("excluded location kinds should be removed, got %v", got)
	}
	if got := plan.Needs[1].Where.Kinds; strings.Join(got, "|") != "官方代码托管平台" {
		t.Errorf("excluded location kinds should be removed, got %v", got)
	}

	added := plan.Needs[2]
	if added.Topic != "beta" || added.ID != "n3" || len(added.Queries) != 1 || added.Queries[0].String() != "用户指定 site:example.org" {
		t.Errorf("a missing fixed query should become a new need of the topic: %+v", added)
	}
	if added.Where.Languages[0] != "en" || added.Sections[0] != "产品" || added.MinItems != plan.Needs[1].MinItems {
		t.Errorf("new need should inherit where, sections and weights from the topic's first need: %+v", added)
	}
	if plan.Needs[0].Queries[0].Site != "gov.example.com" || len(plan.Needs[0].Queries) != 2 {
		t.Errorf("an existing fixed query should not be added again: %+v", plan.Needs[0].Queries)
	}
}

func TestApplyOverridesInsertsAfterTopic(t *testing.T) {
	// When the needs of the two topics are interleaved, the new need is still inserted after the
	// last one of its topic
	base := `{"needs":[` +
		needJSON("n1", "alpha", "国内政策", "一") + `,` + needJSON("n2", "beta", "产品", "二") + `,` + needJSON("n3", "alpha", "海外政策", "三") + `]}`
	in := PlanInput{Topics: planTopics, Overrides: &PlanOverrides{
		FixedQueries: []FixedQuery{{Topic: "alpha", Query: Query{Q: "用户指定"}}},
	}}

	plan, err := parsePlan(base, in)
	if err != nil {
		t.Fatalf("parsePlan: %v", err)
	}
	var order []string
	for _, n := range plan.Needs {
		order = append(order, n.ID+":"+n.Topic)
	}
	if got := strings.Join(order, " "); got != "n1:alpha n2:beta n3:alpha n4:alpha" {
		t.Errorf("wrong need order: %s", got)
	}
}

func TestParsePlanEdgeCases(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{"empty content", "   ", "plan is empty"},
		{"not JSON", "好的,这是计划", "plan is not valid JSON"},
		{"no needs", `{"needs":[]}`, "plan has no needs"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parsePlan(tc.raw, PlanInput{Topics: planTopics})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

func TestPlanRejectsSubscriptionWithoutTopics(t *testing.T) {
	srv := newPlanServer(t)
	if _, err := Plan(context.Background(), planConfig(srv.srv.URL, ""), "k", PlanInput{}); err == nil {
		t.Fatal("want an error when there are no topics")
	}
	if n := srv.count(); n != 0 {
		t.Errorf("the model should not be called when there are no topics, got %d requests", n)
	}
}

func TestValidSite(t *testing.T) {
	cases := []struct {
		site string
		ok   bool
	}{
		{"", true}, {"gov.example.com", true}, {"example.org", true},
		{"https://example.com", false}, {"example.com/path", false}, {"example.com:8080", false},
		{"example.com?q=1", false}, {"a b", false}, {"localhost", false}, {"#frag", false},
	}
	for _, tc := range cases {
		if got := validSite(tc.site); got != tc.ok {
			t.Errorf("validSite(%q) = %v, want %v", tc.site, got, tc.ok)
		}
	}
}

func TestQueryStringAndKey(t *testing.T) {
	q := Query{Q: "发布 通知", Site: "gov.example.com", Lang: "zh"}
	if got := q.String(); got != "发布 通知 site:gov.example.com lang:zh" {
		t.Errorf("String() = %q", got)
	}
	bare := Query{Q: "发布 通知"}
	if bare.String() != "发布 通知" {
		t.Errorf("without restrictions only the search term should remain, got %q", bare.String())
	}

	upper := Query{Q: "A", Site: "x.com", Lang: "zh"}
	lower := Query{Q: "a", Site: "X.COM", Lang: "ZH"}
	if upper.key() != lower.key() {
		t.Error("the dedup key should be case-insensitive")
	}
}

// systemPromptOf extracts the system prompt from the request.
func systemPromptOf(t *testing.T, req map[string]any) string {
	t.Helper()
	return messagesOf(t, req)[0]["content"].(string)
}

// messagesOf extracts the message list from the request.
func messagesOf(t *testing.T, req map[string]any) []map[string]any {
	t.Helper()
	raw, _ := req["messages"].([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, m := range raw {
		out = append(out, m.(map[string]any))
	}
	return out
}
