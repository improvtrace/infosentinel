// Package agent assembles an Eino ReAct Agent: it wires an LLM (OpenAI-compatible protocol) to the
// built-in collection tools and, per topic group (Group, one or more topics), runs one round of
// "collect → filter → summarize" to produce report content.
// Information sources are not configured globally: the five tools are always available, and RSS
// addresses and the like are described by the topic prompt and passed as arguments by the LLM.
// Intent grouping runs before a subscription is executed (intent.go), and each group is collected
// independently as a subtask.
package agent

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/cloudwego/eino-ext/components/model/openai"
	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/compose"
	"github.com/cloudwego/eino/flow/agent/react"
	"github.com/cloudwego/eino/schema"
	klog "github.com/go-kratos/kratos/v2/log"

	"github.com/tomasgdl/infosentinel/backend/internal/repository"
	"github.com/tomasgdl/infosentinel/backend/pkg/search"
	"github.com/tomasgdl/infosentinel/backend/pkg/tools"
)

// Agent wraps an Eino react.Agent and runs one round of intelligence gathering for a specific topic group.
type Agent struct {
	ra    *react.Agent
	loop  *loop // the step budget of the round
	group *Group
	log   *klog.Helper // may be nil: records elapsed time and token usage when a round ends
}

// Options holds the parameters for creating an Agent.
type Options struct {
	// Group is the topic group targeted by this collection.
	Group *Group
	// APIKey is the resolved model API key.
	APIKey string
	// Tools is the set of tools available in this round.
	Tools []tool.BaseTool
	// Log records elapsed time and token usage when a round ends; may be nil.
	Log *klog.Helper
}

// NewChatModel creates an OpenAI-compatible chat model from the global LLM config and the resolved API key.
// The API key is resolved by the caller through config.Resolver (configured on the page, stored encrypted).
func NewChatModel(ctx context.Context, cfg *repository.Config, apiKey string) (*openai.ChatModel, error) {
	return newChatModel(ctx, cfg, apiKey, false)
}

// newChatModel builds the chat model; jsonOut additionally asks for the answer as a JSON object
// through response_format (JSON Output), on top of the prompt asking for JSON. It is used by the
// call sites that parse the answer as JSON; report writers stay on free-form output.
func newChatModel(ctx context.Context, cfg *repository.Config, apiKey string, jsonOut bool) (*openai.ChatModel, error) {
	if apiKey == "" {
		return nil, fmt.Errorf("model API key is not configured: set it on the settings page of the web console")
	}
	conf := &openai.ChatModelConfig{
		BaseURL:     cfg.LLM.BaseURL,
		Model:       cfg.LLM.Model,
		APIKey:      apiKey,
		Timeout:     time.Duration(cfg.LLM.TimeoutSec) * time.Second,
		ExtraFields: reasoningFields(cfg.LLM),
	}
	if jsonOut {
		conf.ResponseFormat = &openai.ChatCompletionResponseFormat{
			Type: openai.ChatCompletionResponseFormatTypeJSONObject,
		}
	}
	cm, err := openai.NewChatModel(ctx, conf)
	if err != nil {
		return nil, fmt.Errorf("create chat model: %w", err)
	}
	return cm, nil
}

// reasoningFields maps the reasoning config to extra fields of the request body. Thinking mode is
// always requested explicitly: it is the default of the current DeepSeek models, but stating it
// keeps the behavior fixed when a server-side default changes. An unset effort falls back to the
// server default, which is also repository.DefaultReasoningEffort.
func reasoningFields(llm repository.LLMConfig) map[string]any {
	effort := llm.ReasoningEffort
	if effort == "" {
		effort = repository.DefaultReasoningEffort
	}
	return map[string]any{
		"thinking":         map[string]any{"type": "enabled"},
		"reasoning_effort": effort,
	}
}

// New assembles the model and the tool set from the config and creates a ReAct Agent targeting opt.Group.
// The tool set is built by BuildTools; the caller (one per task) passes in its own dedup state and
// search service.
func New(ctx context.Context, cfg *repository.Config, opt Options) (*Agent, error) {
	if opt.Group == nil || len(opt.Group.Topics) == 0 {
		return nil, fmt.Errorf("topic group must not be empty")
	}
	cm, err := NewChatModel(ctx, cfg, opt.APIKey)
	if err != nil {
		return nil, err
	}
	lp := newLoop(cfg.LLM.MaxStep, cm)

	ra, err := react.NewAgent(ctx, &react.AgentConfig{
		ToolCallingModel: cm,
		ToolsConfig:      compose.ToolsNodeConfig{Tools: opt.Tools},
		MessageModifier:  lp.modifier(),
		MaxStep:          lp.graphSteps(),
	})
	if err != nil {
		return nil, fmt.Errorf("create react agent: %w", err)
	}
	return &Agent{ra: ra, loop: lp, group: opt.Group, log: opt.Log}, nil
}

// BuildTools builds the built-in collection tool set: all five tools are always available, and the
// information sources are described by the topic prompt. searchProvider is the search service
// (built from the config, with circuit breaker and fallback); when log is non-nil, each tool is
// wrapped with a layer of call logging so that the collection process can be reviewed step by step
// in the logs.
func BuildTools(store *tools.SeenStore, searchProvider search.Provider, log *klog.Helper) ([]tool.BaseTool, error) {
	rss, err := tools.NewRSSTool(store)
	if err != nil {
		return nil, fmt.Errorf("fetch_rss: %w", err)
	}
	searchTool, err := tools.NewSearchTool(searchProvider, store)
	if err != nil {
		return nil, fmt.Errorf("search_web: %w", err)
	}
	hn, err := tools.NewHackerNewsTool(store)
	if err != nil {
		return nil, fmt.Errorf("fetch_hackernews: %w", err)
	}
	trending, err := tools.NewGitHubTrendingTool(store)
	if err != nil {
		return nil, fmt.Errorf("fetch_github_trending: %w", err)
	}
	webpage, err := tools.NewWebpageTool()
	if err != nil {
		return nil, fmt.Errorf("fetch_webpage: %w", err)
	}
	built := []tool.InvokableTool{rss, searchTool, hn, trending, webpage}
	toolList := make([]tool.BaseTool, 0, len(built))
	for _, t := range built {
		toolList = append(toolList, tools.Traced(t, log))
	}
	return toolList, nil
}

// channelGuide is the static description of the collection channels in the system prompt: tool list,
// parameters and calling advice.
const channelGuide = `## 可用采集渠道(五个工具常驻,按需调用)
- fetch_rss:拉取指定 RSS/Atom 源的近期文章(url = 源地址;主题指令给出的订阅源地址用它拉取)
- search_web:按关键词搜索近期网页资讯(query = 关键词;time_range 可限定 d 天 / w 周 / m 月)
- fetch_hackernews:Hacker News 热榜(科技/开源风向,含分数与讨论数;min_points / top_n 可调筛选阈值)
- fetch_github_trending:GitHub Trending 仓库(language 可按语言过滤)
- fetch_webpage:按 URL 抓取网页正文,用于深读高价值条目(只深读要点,控制调用次数)

`

// systemPrompt builds the system prompt for this round:
// role and goal → group intent (multi-topic groups) → topic prompt → collection channels → working
// method (strategy/filtering/authenticity) → output format.
// The content does not depend on the date: the current time goes into the kickoff message, so the system
// prompt stays stable across rounds, which is what lets it hit the server-side prefix cache.
func systemPrompt(g *Group) string {
	var b strings.Builder
	b.WriteString("你是一名严谨的个人信息情报员,擅长从公开信息渠道筛选高价值资讯。\n")
	b.WriteString("本轮任务:围绕给定主题完成一次「采集 → 筛选 → 总结」,产出一份可直接阅读的资讯报告。\n\n")

	// Multi-topic group: give the group's shared intent first, then list the topic prompts topic by topic
	if len(g.Topics) > 1 {
		b.WriteString(fmt.Sprintf("## 本组共同意图(由 %d 个意图相近的主题合并采集)\n", len(g.Topics)))
		if g.Goal != "" {
			b.WriteString(g.Goal + "\n")
		}
		b.WriteString("\n")
	}

	b.WriteString(topicDirective(g))

	b.WriteString(channelGuide)

	b.WriteString(`## 工作方法
1. 先广度后深度:先用多个渠道并行采集(主题指令给出的订阅源地址用 fetch_rss 拉取),
   再挑选最有价值的少数条目用 fetch_webpage 深读原文后总结。
2. 注意步数预算:工具调用要克制(广度采集 3-5 次、深读 1-3 次),避免无效重试,尽快产出报告。
   剩余预算会在对话末尾以"(系统提示)"告知,收到后按提示收尾。
3. 交叉去重:同一事件被多个渠道报道时合并为一条,注明信息最全的来源。
4. 筛选标准(按优先级):与主题相关 > 时间新近(当前时间见启动消息,48 小时内优先)> 信息密度
   (有事实、数据、发布物,而非营销话术)> 来源可靠且多样(避免全部出自同一站点)。
5. 渠道返回为空或全部被去重过滤属正常现象(此前轮次可能已采集过),不要换词反复重试;
   及时转向其他渠道或直接进入总结。工具返回 error 表示该渠道本轮不可用:
   不要重试同一渠道或同一地址,改用其他渠道。
6. 严格基于工具返回的真实内容撰写,禁止编造、臆测或脑补细节;
   报告中的链接必须原样取自工具返回结果,不得自行拼改 URL。

## 输出格式(严格遵守)
第一行输出报告标题:纯文本一行,概括本期最有价值的看点,不超过 40 字,不含"#"等标记。
从第二行起输出 Markdown 正文:
- 按主题指令要求的结构分节(## 二级标题);每条要点 = 一句话摘要 + 原文链接,
  重要条目可展开 2-3 句;结尾以"## 本期小结"收束(3 句以内)。
- 篇幅控制在 40 行以内,宁缺毋滥;确实没有合适内容时如实说明原因,不要硬凑。
`)
	return b.String()
}

// topicDirective renders the topic prompt section (the highest authority for what to keep or drop):
// a single-topic group keeps the historical format; a multi-topic group lists the topics one by one
// and requires a single collection to cover all of them.
func topicDirective(g *Group) string {
	var b strings.Builder
	const basis = "以下是用户为本主题编写的指令,是本轮采集与取舍的最高依据;与主题无关的内容一律不收录。\n"
	if len(g.Topics) == 1 {
		fmt.Fprintf(&b, "## 主题指令:%s\n%s%s\n\n", g.Topics[0].Name, basis, g.Topics[0].Prompt)
		return b.String()
	}
	b.WriteString("## 主题指令(本组包含多个主题,采集与取舍须同时覆盖全部主题)\n")
	for _, t := range g.Topics {
		fmt.Fprintf(&b, "### 主题:%s\n%s%s\n\n", t.Name, basis, t.Prompt)
	}
	return b.String()
}

// Digest is the output of one round.
type Digest struct {
	Subject string // report title (without the channel prefix)
	Body    string // Markdown body
}

// Run runs one full round of collection and summarization. A round that spends its step budget still
// ends with a report, written from what was gathered up to that point.
func (a *Agent) Run(ctx context.Context) (*Digest, error) {
	now := time.Now()
	out, err := a.loop.run(ctx, a.ra, []*schema.Message{
		{Role: schema.System, Content: systemPrompt(a.group)},
		{Role: schema.User, Content: kickoffMessage(a.group, now)},
	})
	if err != nil {
		return nil, fmt.Errorf("agent 执行失败: %w", err)
	}
	if err := checkFinish(out); err != nil {
		return nil, err
	}
	a.logUsage(out, time.Since(now))
	a.logBudget()

	content := ""
	if out != nil {
		content = out.Content
	}
	subject, body := splitSubjectBody(content)
	return &Digest{Subject: subject, Body: body}, nil
}

// checkFinish reports a report cut at the output-token limit: delivering it would look like a
// finished report missing its tail. The error names the knob that fixes it.
func checkFinish(out *schema.Message) error {
	if out == nil || out.ResponseMeta == nil || out.ResponseMeta.FinishReason != "length" {
		return nil
	}
	return fmt.Errorf("model output hit the token limit and was truncated: reduce the task size or raise the model output limit")
}

// logBudget records that the report was written after the step budget ran out.
func (a *Agent) logBudget() {
	if a.log == nil || !a.loop.spent() {
		return
	}
	a.log.Warnw("agent step budget exhausted, report written from the gathered material",
		"group", a.group.Name,
		"rounds", a.loop.rounds,
	)
}

// logUsage 记录一轮结束时的耗时与用量。用量取自最后一次模型响应:
// 循环中间各步的用量需要回调才能拿到,这里的数字只反映收尾那一次调用。
func (a *Agent) logUsage(out *schema.Message, elapsed time.Duration) {
	if a.log == nil || out == nil || out.ResponseMeta == nil || out.ResponseMeta.Usage == nil {
		return
	}
	u := out.ResponseMeta.Usage
	a.log.Infow("agent finished",
		"group", a.group.Name,
		"duration", elapsed.Round(time.Millisecond).String(),
		"last_prompt_tokens", u.PromptTokens,
		"last_completion_tokens", u.CompletionTokens,
	)
}

// kickoffMessage 构建启动本轮采集的用户消息:单主题组沿用主题口径;
// 多主题组列出组内全部主题。
func kickoffMessage(g *Group, now time.Time) string {
	if len(g.Topics) > 1 {
		names := make([]string, 0, len(g.Topics))
		for _, t := range g.Topics {
			names = append(names, t.Name)
		}
		return fmt.Sprintf("开始执行分组「%s」的本轮资讯收集(覆盖主题:%s)。当前时间:%s。请按工作方法采集与筛选,并严格按输出格式交付报告。",
			g.Name, strings.Join(names, "、"), now.Format("2006-01-02 15:04 MST"))
	}
	return fmt.Sprintf("开始执行主题「%s」的本轮资讯收集。当前时间:%s。请按工作方法采集与筛选,并严格按输出格式交付报告。",
		g.Name, now.Format("2006-01-02 15:04 MST"))
}

// splitSubjectBody 从 LLM 输出中拆出标题(首行)与正文。
func splitSubjectBody(content string) (subject, body string) {
	content = strings.TrimSpace(content)
	if content == "" {
		return "今日资讯", "本轮未产出内容。"
	}
	lines := strings.SplitN(content, "\n", 2)
	subject = strings.TrimSpace(lines[0])
	subject = strings.TrimPrefix(subject, "#")
	subject = strings.TrimSpace(subject)
	body = ""
	if len(lines) > 1 {
		body = strings.TrimSpace(lines[1])
	}
	if subject == "" {
		subject = "今日资讯"
	}
	return subject, body
}
