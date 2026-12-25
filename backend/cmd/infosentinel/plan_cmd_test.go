package main

import (
	"strings"
	"testing"

	"github.com/tomasgdl/infosentinel/backend/internal/agent"
	"github.com/tomasgdl/infosentinel/backend/internal/repository"
)

func TestFormatPlan(t *testing.T) {
	sub := repository.Subscription{Name: "情报日报", Topics: []string{"policy", "beta"}}
	topics := []repository.Topic{
		{Name: "policy", Prompt: "报告按「中国政策 / 海外政策」分节"},
		{Name: "beta", Prompt: "只有一段话,解析不出栏目"},
	}
	plan := &agent.IndexPlan{Needs: []*agent.Need{
		{
			ID: "n1", Topic: "policy", Intent: "找政策原文",
			Where:   agent.Where{Kinds: []string{"发布机关官网", "监管机构官网"}, Languages: []string{"zh"}, Region: "中国", FreshnessHours: 48},
			Queries: []agent.Query{{Q: "发布 通知 政策", Site: "gov.example.com", Lang: "zh"}, {Q: "征求意见 截止"}},
			Method:  agent.MethodSearch, Weight: agent.Weight{Authority: 3, Recency: 2, Relevance: 3},
			Sections: []string{"中国政策"}, MinItems: 3,
		},
		{
			ID: "n2", Topic: "policy", Intent: "找海外的政策变化",
			Where:   agent.Where{Kinds: []string{"监管机构官网"}, Languages: []string{"en"}, FreshnessHours: 24},
			Queries: []agent.Query{{Q: "tariff announcement"}},
			Method:  agent.MethodSearch, Weight: agent.Weight{Authority: 3, Recency: 2, Relevance: 3},
			Sections: []string{"海外政策"}, MinItems: 2,
		},
		{
			ID: "n3", Topic: "beta", Intent: "跟踪产品更新",
			Where:   agent.Where{Kinds: []string{"官方代码托管平台"}, Languages: []string{"en"}, FreshnessHours: 72},
			Queries: []agent.Query{{Q: "release notes feed"}},
			Method:  agent.MethodFeed, Weight: agent.Weight{Authority: 2, Recency: 3, Relevance: 3},
			Sections: []string{"产品"}, MinItems: 1,
		},
	}}

	got := strings.Split(strings.TrimSuffix(formatPlan(sub, topics, plan), "\n"), "\n")
	want := []string{
		"订阅:情报日报(主题 2 个,需求 3 条,检索式 4 条)",
		"",
		"主题 policy(报告栏目:中国政策、海外政策)",
		"  [n1] 找政策原文",
		"       到哪找:发布机关官网、监管机构官网 | zh | 中国 | 48 小时内 | 方式 search",
		"       检索式:发布 通知 政策 site:gov.example.com lang:zh",
		"             征求意见 截止",
		"       栏目:中国政策 | 最少 3 条 | 侧重:权威 3、新近 2、相关 3",
		"  [n2] 找海外的政策变化",
		"       到哪找:监管机构官网 | en | 地域不限 | 24 小时内 | 方式 search",
		"       检索式:tariff announcement",
		"       栏目:海外政策 | 最少 2 条 | 侧重:权威 3、新近 2、相关 3",
		"",
		"主题 beta",
		"  [n3] 跟踪产品更新",
		"       到哪找:官方代码托管平台 | en | 地域不限 | 72 小时内 | 方式 feed",
		"       检索式:release notes feed",
		"       栏目:产品 | 最少 1 条 | 侧重:权威 2、新近 3、相关 3",
	}

	if len(got) != len(want) {
		t.Fatalf("应有 %d 行,得到 %d 行:\n%s", len(want), len(got), strings.Join(got, "\n"))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("第 %d 行:\n得到 %q\n期望 %q", i+1, got[i], want[i])
		}
	}
}

func TestSelectSubscription(t *testing.T) {
	cfg := &repository.Config{Subscriptions: []repository.Subscription{
		{Name: "日报"}, {Name: "周报"},
	}}

	if got := selectSubscription(cfg, "周报"); got == nil || got.Name != "周报" {
		t.Errorf("按名称应选中周报,得到 %+v", got)
	}
	if got := selectSubscription(cfg, "日报"); got == nil || got.Name != "日报" {
		t.Errorf("按名称应选中日报,得到 %+v", got)
	}

	single := &repository.Config{Subscriptions: []repository.Subscription{{Name: "唯一的"}}}
	if got := selectSubscription(single, ""); got == nil || got.Name != "唯一的" {
		t.Errorf("只配了一个订阅时不写名称应选中它,得到 %+v", got)
	}
}
