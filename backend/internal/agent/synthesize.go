// synthesize.go implements multi-topic report synthesis: within one subscription run, the reports
// produced separately by each topic are merged into one final report according to the subscription's
// synthesis prompt (Synthesis), through a single model call without tools.
package agent

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/cloudwego/eino/schema"

	"github.com/tomasgdl/infosentinel/backend/internal/repository"
)

// Synthesize merges several topic reports into one final report according to the synthesis prompt.
// With fewer than two parts there is nothing to merge, so the first one is returned as is
// (synthesis is designed for the one-to-many topic case).
func Synthesize(ctx context.Context, cfg *repository.Config, apiKey, prompt string, parts []*Digest) (*Digest, error) {
	if len(parts) == 0 {
		return nil, fmt.Errorf("no topic reports to synthesize")
	}
	if len(parts) == 1 {
		return parts[0], nil
	}
	cm, err := NewChatModel(ctx, cfg, apiKey)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	out, err := cm.Generate(ctx, []*schema.Message{
		{Role: schema.System, Content: synthesisSystemPrompt(prompt)},
		{Role: schema.User, Content: renderParts(parts, now)},
	})
	if err != nil {
		return nil, fmt.Errorf("synthesize report failed: %w", err)
	}
	if err := checkFinish(out); err != nil {
		return nil, err
	}
	subject, body := splitSubjectBody(out.Content)
	return &Digest{Subject: subject, Body: body}, nil
}

// synthesisSystemPrompt builds the system prompt for synthesis: role + the subscription's synthesis
// instructions + output format. The content holds no date: the current time goes into the user
// message, keeping the prompt stable across runs for the server-side prefix cache. The body format
// follows the synthesis instructions (Markdown or an HTML fragment); when HTML is required it
// states the fragment contract: only content-level tags, no document-level tags and no style/script
// (the outer document structure and styles are the responsibility of the render package).
func synthesisSystemPrompt(prompt string) string {
	return fmt.Sprintf(`你是一名资讯编辑。

## 合成指令(由用户定义,严格遵守)
%s

## 输出格式(严格遵守)
第一行输出合并后报告的总标题:纯文本一行,不含"#"等标记或任何 HTML 标签。
从第二行起按合成指令规定的格式输出正文,按指令组织结构:
- 指令要求 Markdown 时:输出 Markdown 正文。
- 指令要求 HTML 时:输出 HTML 正文片段,只使用 <section> <div> <h2>-<h4> <p> <ul> <ol> <li>
  <a> <strong> <em> <blockquote> <table> 等内容级标签,链接用 <a> 原样保留;
  禁止 <!DOCTYPE> <html> <head> <body> 等文档级标签,禁止 <style> 与 <script>,
  页面样式由系统统一提供。
- 不要把整个正文包进代码围栏(反引号)。
没有合适内容时如实说明,不要硬凑。`, prompt)
}

// renderParts concatenates the topic reports into the input material for synthesis; the current
// time leads the message (see synthesisSystemPrompt).
func renderParts(parts []*Digest, now time.Time) string {
	var b strings.Builder
	fmt.Fprintf(&b, "以下是 %d 份主题报告(今天是 %s),请按合成指令合并为一份最终报告:\n\n",
		len(parts), now.Format("2006-01-02 (MST)"))
	for i, p := range parts {
		b.WriteString(fmt.Sprintf("--- 第 %d 份报告 ---\n标题:%s\n\n%s\n\n", i+1, p.Subject, p.Body))
	}
	return b.String()
}
