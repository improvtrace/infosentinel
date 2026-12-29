package agent

import (
	"context"
	"strings"
	"testing"
	"time"

	klog "github.com/go-kratos/kratos/v2/log"

	"github.com/tomasgdl/infosentinel/backend/internal/repository"
	"github.com/tomasgdl/infosentinel/backend/pkg/search"
)

func TestResearchKickoff(t *testing.T) {
	now := time.Date(2026, 12, 29, 10, 30, 0, 0, time.UTC)
	got := researchKickoff(ResearchRequest{
		Question:      "第二条那个新模型再深入调研一下",
		Quoted:        "乙公司完成融资",
		ReportSubject: "今日看点",
		ReportBody:    "<section><h2>标题</h2><p>甲公司发布新模型</p></section>",
	}, now)

	for _, want := range []string{
		"## 用户在回信中写的内容\n第二条那个新模型再深入调研一下",
		"## 用户引用的报告片段\n乙公司完成融资",
		"标题:今日看点",
		"甲公司发布新模型", // the HTML fragment is handed over as text
		"当前时间:2026-12-29 10:30 UTC",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("kickoff lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "<section>") {
		t.Errorf("an HTML report should be converted to plain text:\n%s", got)
	}
}

func TestResearchKickoffPlaceholders(t *testing.T) {
	got := researchKickoff(ResearchRequest{ReportBody: "## 纯 Markdown\n正文"}, time.Now())
	for _, want := range []string{
		"(用户没有写文字)",
		"(用户没有引用片段)",
		"## 纯 Markdown\n正文", // Markdown is handed over unchanged
	} {
		if !strings.Contains(got, want) {
			t.Errorf("kickoff lacks %q:\n%s", want, got)
		}
	}
}

func TestReportTextCapsLongReports(t *testing.T) {
	long := "<p>" + strings.Repeat("长", maxReportChars*2) + "</p>"
	got := reportText(long)
	// htmltext.Truncate keeps the total at the cap: one character shorter, plus the ellipsis.
	if n := len([]rune(got)); n != maxReportChars {
		t.Errorf("reportText length = %d, want %d", n, maxReportChars)
	}
	if got := reportText(""); got != "" {
		t.Errorf("an empty report should stay empty, got %q", got)
	}
}

// stubProvider answers every search with one result.
type stubProvider struct{}

func (stubProvider) Name() string { return "stub" }

func (stubProvider) Search(context.Context, search.Query) ([]search.Result, error) {
	return []search.Result{{Title: "t", URL: "https://example.com/a", Summary: "s"}}, nil
}

func TestResearchUnderStepBudget(t *testing.T) {
	// The model keeps searching past its only round: the run must still end with a report.
	srv := newLoopServer(t,
		loopStep{tool: "search_web", args: `{"query":"gateway"}`},
		loopStep{tool: "search_web", args: `{"query":"gateway pricing"}`},
		loopStep{content: "Gateway research\n<section><p>Body</p></section>"},
	)
	capture := &captureLogger{}
	cfg := loopConfig(srv.srv.URL, 0)
	cfg.Email.Reply.MaxStep = 2

	digest, err := Research(t.Context(), cfg, ResearchOptions{
		APIKey:   "k",
		Provider: stubProvider{},
		Log:      klog.NewHelper(capture),
	})
	if err != nil {
		t.Fatalf("a research run that spends its budget must still end with a report: %v", err)
	}
	if digest.Subject != "Gateway research" || digest.Body != "<section><p>Body</p></section>" {
		t.Errorf("digest = %+v, want the scripted report", digest)
	}
	if n := srv.count(); n != 3 {
		t.Errorf("the model got %d requests, want 3", n)
	}
	if srv.hasTools(t, 2) {
		t.Error("the finish call must not offer tools")
	}
	if !capture.hasLine("WARN research step budget exhausted") {
		t.Error("the spent budget should be logged as a warning")
	}
}

func TestResearchMaxStep(t *testing.T) {
	cases := []struct {
		name string
		set  int
		want int
	}{
		{"configured budget", 45, 45},
		{"unset falls back to the default", 0, repository.DefaultReplyMaxStep},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &repository.Config{}
			cfg.Email.Reply.MaxStep = tc.set
			if got := researchMaxStep(cfg); got != tc.want {
				t.Errorf("researchMaxStep = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestResearchRequiresAPIKey(t *testing.T) {
	// The key is checked before anything is built, so no request leaves the process.
	_, err := Research(t.Context(), &repository.Config{}, ResearchOptions{})
	if err == nil || !strings.Contains(err.Error(), "API key") {
		t.Errorf("expected the missing API key error, got %v", err)
	}
}

func TestResearchSystemPromptMentionsChannels(t *testing.T) {
	for _, want := range []string{"search_web", "fetch_webpage", "time_range", "max_chars", "HTML 片段"} {
		if !strings.Contains(researchSystemPrompt, want) {
			t.Errorf("research system prompt lacks %q", want)
		}
	}
}
