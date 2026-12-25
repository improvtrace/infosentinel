// intent.go implements subscription-level intent grouping: before a run, all topics linked to the
// subscription go through one intent analysis (a single model call without tools), which splits the
// topics into groups by how similar their collection intents are; each group is then collected
// independently as a subtask. A single-topic subscription becomes a group directly, without calling the model.
package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/cloudwego/eino/schema"

	"github.com/tomasgdl/infosentinel/backend/internal/repository"
)

// Group is one subtask produced by intent grouping: a set of topics that are collected together.
// A single-topic group is the original per-topic collection (Goal is empty); a multi-topic group shares
// one collection and one dedup state, and Goal summarizes the shared collection intent of the group.
type Group struct {
	Name   string             // group name (a summary of the intent, used in logs and error messages)
	Goal   string             // shared collection intent of the group (empty for single-topic groups)
	Topics []repository.Topic // topics in the group (at least one; the collection must cover all of them)
}

// PlanGroups performs intent grouping on all topics linked to a subscription. A single topic becomes
// a group directly; with multiple topics it makes one model call without tools, whose output is the
// grouping by similarity of collection intent. A parse failure is retried once; if it fails again,
// an error is returned and the caller decides the fallback strategy (one topic per group).
func PlanGroups(ctx context.Context, cfg *repository.Config, apiKey string, topics []repository.Topic) ([]Group, error) {
	if len(topics) == 0 {
		return nil, fmt.Errorf("no topics to group")
	}
	if len(topics) == 1 {
		return []Group{{Name: topics[0].Name, Topics: topics}}, nil
	}
	cm, err := NewChatModel(ctx, cfg, apiKey)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		out, err := cm.Generate(ctx, []*schema.Message{
			{Role: schema.System, Content: intentSystemPrompt(now)},
			{Role: schema.User, Content: renderIntentInput(topics)},
		})
		if err != nil {
			return nil, fmt.Errorf("intent analysis call failed: %w", err)
		}
		groups, err := parseIntents(out.Content, topics)
		if err == nil {
			return groups, nil
		}
		lastErr = err
	}
	return nil, fmt.Errorf("intent analysis result is unusable: %w", lastErr)
}

// intentSystemPrompt builds the system prompt for intent analysis: grouping topics by similarity of collection intent.
func intentSystemPrompt(now time.Time) string {
	return fmt.Sprintf(`你是一名情报采集编排专家。今天是 %s。
给定一次订阅执行所关联的全部主题(每个主题是一段采集指令),请分析各主题的采集意图,
按意图相近程度把它们划分为一到多个分组:
- 采集意图相近、信息来源重叠的主题合为一组,以便单次采集同时覆盖,避免重复劳动;
- 意图独立、互不相关的主题各自单独成组,不要为凑组而强行合并;
- 每个主题必须且只能出现在一个分组中,所有主题都要被分配。
严格只输出 JSON(不输出任何其他文字,不包代码围栏),格式如下,
topics 只能使用输入给出的主题名,不得改写:
{"groups":[{"name":"分组名(意图概括,10字以内)","goal":"本组共同的采集意图,一句话","topics":["主题名",...]}]}`,
		now.Format("2006-01-02"))
}

// renderIntentInput concatenates the topic list into the input material for intent analysis.
func renderIntentInput(topics []repository.Topic) string {
	var b strings.Builder
	fmt.Fprintf(&b, "请对以下 %d 个主题做意图分组:\n\n", len(topics))
	for _, t := range topics {
		fmt.Fprintf(&b, "=== 主题:%s ===\n%s\n\n", t.Name, t.Prompt)
	}
	return b.String()
}

// intentPlan is the JSON contract of the intent analysis output.
type intentPlan struct {
	Groups []struct {
		Name   string   `json:"name"`
		Goal   string   `json:"goal"`
		Topics []string `json:"topics"`
	} `json:"groups"`
}

// parseIntents parses and validates the intent analysis output: group names are non-empty and unique,
// groups are non-empty, and every topic is assigned exactly once (no unknown topic may be referenced,
// and none may be left out).
func parseIntents(content string, topics []repository.Topic) ([]Group, error) {
	planJSON := stripJSONFence(content)
	var plan intentPlan
	if err := json.Unmarshal([]byte(planJSON), &plan); err != nil {
		return nil, fmt.Errorf("parse intent analysis JSON: %w", err)
	}
	if len(plan.Groups) == 0 {
		return nil, fmt.Errorf("intent analysis returned no groups")
	}

	byName := make(map[string]repository.Topic, len(topics))
	for _, t := range topics {
		byName[t.Name] = t
	}
	assigned := make(map[string]string, len(topics)) // topic name -> name of the group it belongs to
	groups := make([]Group, 0, len(plan.Groups))
	seenGroup := make(map[string]struct{}, len(plan.Groups))
	for _, g := range plan.Groups {
		switch {
		case g.Name == "":
			return nil, fmt.Errorf("a group has an empty name")
		case len(g.Topics) == 0:
			return nil, fmt.Errorf("group %q has no topics", g.Name)
		}
		if _, dup := seenGroup[g.Name]; dup {
			return nil, fmt.Errorf("duplicate group name %q", g.Name)
		}
		seenGroup[g.Name] = struct{}{}

		members := make([]repository.Topic, 0, len(g.Topics))
		for _, name := range g.Topics {
			t, ok := byName[name]
			if !ok {
				return nil, fmt.Errorf("group %q references unknown topic %q", g.Name, name)
			}
			if owner, dup := assigned[name]; dup {
				return nil, fmt.Errorf("topic %q appears in both group %q and %q", name, owner, g.Name)
			}
			assigned[name] = g.Name
			members = append(members, t)
		}
		groups = append(groups, Group{Name: g.Name, Goal: g.Goal, Topics: members})
	}
	if len(assigned) != len(topics) {
		missing := make([]string, 0, len(topics)-len(assigned))
		for _, t := range topics {
			if _, ok := assigned[t.Name]; !ok {
				missing = append(missing, t.Name)
			}
		}
		return nil, fmt.Errorf("topics not assigned to any group: %s", strings.Join(missing, ", "))
	}
	return groups, nil
}

// stripJSONFence strips the code fence that the model output may be wrapped in (intent analysis asks
// for pure JSON, but some models still add a ```json fence; this is the safety net).
func stripJSONFence(content string) string {
	s := strings.TrimSpace(content)
	s = strings.TrimPrefix(s, "```json")
	s = strings.TrimPrefix(s, "```")
	s = strings.TrimSuffix(s, "```")
	return strings.TrimSpace(s)
}
