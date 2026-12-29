// research.go implements the deep research run triggered by an email reply.
// Unlike the collection of a topic group, it starts from a question about a
// report that was already delivered and spends a larger budget on searching and
// reading. It reuses the model, the tool set and the search service.
package agent

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/cloudwego/eino/compose"
	"github.com/cloudwego/eino/flow/agent/react"
	"github.com/cloudwego/eino/schema"
	klog "github.com/go-kratos/kratos/v2/log"

	"github.com/tomasgdl/infosentinel/backend/internal/repository"
	"github.com/tomasgdl/infosentinel/backend/pkg/htmltext"
	"github.com/tomasgdl/infosentinel/backend/pkg/search"
	"github.com/tomasgdl/infosentinel/backend/pkg/tools"
)

// ResearchRequest is one reply-driven research request: what the user wrote
// and the report they replied to.
type ResearchRequest struct {
	// Question is the text the user wrote in the reply; empty when they
	// replied without writing anything.
	Question string
	// Quoted is the part of the report the user quoted back, if any.
	Quoted string
	// ReportSubject and ReportBody are the report being replied to. The body
	// is Markdown or an HTML fragment, as stored in the run record.
	ReportSubject string
	ReportBody    string
}

// ResearchOptions holds what one research run needs besides the config.
type ResearchOptions struct {
	// APIKey is the resolved model API key.
	APIKey string
	// Provider is the search service, built by the caller.
	Provider search.Provider
	// Request is the question and its context.
	Request ResearchRequest
	// Log records the tool calls and the usage when the run ends; may be nil.
	Log *klog.Helper
}

// maxReportChars caps the report text handed to the model as context.
const maxReportChars = 12000

// researchSystemPrompt is the system prompt of a research run. Like the
// collection prompt it holds no date, so it stays stable across runs and hits
// the server-side prefix cache; the current time goes into the kickoff message.
const researchSystemPrompt = `你是一名严谨的深度调研分析师。用户收到了一份 InfoSentinel 推送的资讯报告后回信,对其中某部分内容感兴趣;你的任务是弄清用户关注的具体问题,并围绕它做一次深入调研,产出一份有依据、有来源的调研报告。

## 可用渠道(五个工具常驻,按需调用)
- search_web:按关键词搜索网页资讯(query = 关键词;time_range 可限定 d 天 / w 周 / m 月,或用 a 不限时间——查背景资料与来龙去脉时用 a)
- fetch_webpage:按 URL 抓取网页正文深读;长文可传 max_chars(最高 20000)读得更全
- fetch_rss:拉取指定 RSS/Atom 源的近期文章(url = 源地址)
- fetch_hackernews:Hacker News 热榜(科技/开源风向,含分数与讨论数)
- fetch_github_trending:GitHub Trending 仓库(language 可按语言过滤)

## 工作方法
1. 先判断关注点:结合用户回信的内容、用户引用的片段和原报告全文,确定用户想深入了解的具体对象与问题;
   用户没有写明时以引用的片段为准;两者都没有时,对原报告最重要的 2-3 条看点做进一步调研。
2. 拆解问题:把关注点拆成 3-6 个可检索的子问题(是什么、为什么、来龙去脉、关键数据、各方观点、最新进展、影响与趋势)。
3. 多角度检索:每个子问题至少换一种说法搜索(中英文关键词都试),同一件事用不同关键词交叉验证。
4. 深读原文:对最相关的 6-12 个页面用 fetch_webpage 深读,而不是只看摘要;优先一手来源(官方公告、论文、原始数据、权威媒体)。
5. 注意步数预算:工具调用要克制且有效,不要重复检索同一关键词;某个渠道返回为空或报错就换渠道,不要反复重试。
   剩余预算会在对话末尾以"(系统提示)"告知,收到后按提示收尾。
6. 交叉验证与如实陈述:相互矛盾的来源要并列呈现并说明分歧;查不到的内容如实说明,
   禁止编造、臆测或脑补细节;报告中的链接必须原样取自工具返回结果,不得自行拼改 URL。

## 输出格式(严格遵守)
第一行输出报告标题:纯文本一行,不超过 40 字,不含"#"等标记。
从第二行起用中文 HTML 片段撰写正文(<section>/<h2>/<h3>/<p>/<ul>/<ol>/<table> 等内容级标签,
不含 <html>/<body>/<style>/<script>),链接用 <a> 标签原样保留:
- 开头用一段导语直接回答用户的问题(2-4 句);
- 分节展开:背景与来龙去脉、关键事实与数据、各方观点与分析、最新进展、影响与趋势(按问题取舍,不必面面俱到);
- 结尾以"参考资料"收束:列出深读过的来源(标题 + 链接);
- 篇幅 80-150 行 HTML,宁可深入也不要罗列无关条目。
`

// Research runs one deep research pass and returns the report.
func Research(ctx context.Context, cfg *repository.Config, opt ResearchOptions) (*Digest, error) {
	cm, err := NewChatModel(ctx, cfg, opt.APIKey)
	if err != nil {
		return nil, err
	}
	// Dedup state is kept in memory: a research run is one-off and must not
	// eat into the dedup state the topics share across runs.
	store, err := tools.NewSeenStore("", tools.DedupDays)
	if err != nil {
		return nil, fmt.Errorf("create dedup state: %w", err)
	}
	toolList, err := BuildTools(store, opt.Provider, opt.Log)
	if err != nil {
		return nil, err
	}
	lp := newLoop(researchMaxStep(cfg), cm)
	ra, err := react.NewAgent(ctx, &react.AgentConfig{
		ToolCallingModel: cm,
		ToolsConfig:      compose.ToolsNodeConfig{Tools: toolList},
		MessageModifier:  lp.modifier(),
		MaxStep:          lp.graphSteps(),
	})
	if err != nil {
		return nil, fmt.Errorf("create react agent: %w", err)
	}

	start := time.Now()
	out, err := lp.run(ctx, ra, []*schema.Message{
		{Role: schema.System, Content: researchSystemPrompt},
		{Role: schema.User, Content: researchKickoff(opt.Request, start)},
	})
	if err != nil {
		return nil, fmt.Errorf("research agent failed: %w", err)
	}
	if out == nil || strings.TrimSpace(out.Content) == "" {
		return nil, fmt.Errorf("model returned an empty report")
	}
	if err := checkFinish(out); err != nil {
		return nil, err
	}
	logResearchBudget(opt.Log, lp)
	logResearch(opt.Log, out, time.Since(start))

	subject, body := splitSubjectBody(out.Content)
	return &Digest{Subject: subject, Body: body}, nil
}

// researchMaxStep returns the step budget of a research run; an unset value
// falls back to the default.
func researchMaxStep(cfg *repository.Config) int {
	if cfg.Email.Reply.MaxStep > 0 {
		return cfg.Email.Reply.MaxStep
	}
	return repository.DefaultReplyMaxStep
}

// logResearchBudget records that the report was written after the step budget ran out.
func logResearchBudget(log *klog.Helper, lp *loop) {
	if log == nil || !lp.spent() {
		return
	}
	log.Warnw("research step budget exhausted, report written from the gathered material",
		"rounds", lp.rounds,
	)
}

// logResearch records the elapsed time and the usage of the final model
// response. Like the collection log, the usage covers the closing call only.
func logResearch(log *klog.Helper, out *schema.Message, elapsed time.Duration) {
	if log == nil || out == nil || out.ResponseMeta == nil || out.ResponseMeta.Usage == nil {
		return
	}
	u := out.ResponseMeta.Usage
	log.Infow("research finished",
		"duration", elapsed.Round(time.Millisecond).String(),
		"last_prompt_tokens", u.PromptTokens,
		"last_completion_tokens", u.CompletionTokens,
	)
}

// researchKickoff builds the user message: the reply, the quoted fragment and
// the report being replied to.
func researchKickoff(req ResearchRequest, now time.Time) string {
	var b strings.Builder
	b.WriteString("## 用户在回信中写的内容\n")
	b.WriteString(orPlaceholder(req.Question, "(用户没有写文字)"))
	b.WriteString("\n\n## 用户引用的报告片段\n")
	b.WriteString(orPlaceholder(req.Quoted, "(用户没有引用片段)"))
	b.WriteString("\n\n## 用户所回复的报告\n")
	fmt.Fprintf(&b, "标题:%s\n全文(纯文本,可能被截断):\n%s\n\n", req.ReportSubject, reportText(req.ReportBody))
	fmt.Fprintf(&b, "当前时间:%s。\n请判断用户关注的具体问题,按工作方法深入调研,并严格按输出格式交付报告。\n",
		now.Format("2006-01-02 15:04 MST"))
	return b.String()
}

// orPlaceholder returns the trimmed text, or the placeholder when it is blank.
func orPlaceholder(text, placeholder string) string {
	if strings.TrimSpace(text) == "" {
		return placeholder
	}
	return strings.TrimSpace(text)
}

// reportText turns a report body into plain text for the prompt: an HTML
// fragment is converted, Markdown is handed over as it is. The result is capped.
func reportText(body string) string {
	text := strings.TrimSpace(body)
	if strings.HasPrefix(text, "<") {
		text = htmltext.Text(text)
	}
	return htmltext.Truncate(text, maxReportChars)
}
