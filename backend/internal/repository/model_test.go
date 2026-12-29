package repository

import (
	"strings"
	"testing"
)

// validConfig 返回一份合法的最小配置,供校验测试增删字段。
func validConfig() *Config {
	return &Config{
		Topics:  []Topic{{Name: "t1", Prompt: "关注 AI 动态"}},
		Targets: []Target{{Name: "mail", Type: "email", To: "a@b.c"}},
		Subscriptions: []Subscription{{
			Name:      "订阅A",
			Topics:    []string{"t1"},
			Synthesis: DefaultSynthesis,
			Cron:      "0 8 * * *",
			Targets:   []string{"mail"},
		}},
		LLM:    LLMConfig{BaseURL: "https://api.example.com", Model: "test-model", TimeoutSec: 60, MaxStep: 10},
		Mailer: MailerConfig{Type: MailerTypeInbox},
	}
}

func TestValidateOK(t *testing.T) {
	if err := validConfig().Finalize(); err != nil {
		t.Fatalf("合法配置不应报错: %v", err)
	}
}

func TestValidateAllowsNoSubscription(t *testing.T) {
	cfg := validConfig()
	cfg.Subscriptions = nil // 全部退订是合法状态
	if err := cfg.Finalize(); err != nil {
		t.Fatalf("空订阅列表不应报错: %v", err)
	}
}

func TestLookupHelpers(t *testing.T) {
	cfg := validConfig()
	if cfg.TopicByName("t1") == nil || cfg.TopicByName("nope") != nil {
		t.Error("TopicByName 行为不符")
	}
	if cfg.TargetByName("mail") == nil || cfg.TargetByName("nope") != nil {
		t.Error("TargetByName 行为不符")
	}
	if cfg.SubscriptionByName("订阅A") == nil || cfg.SubscriptionByName("nope") != nil {
		t.Error("SubscriptionByName 行为不符")
	}
}

func TestValidateErrors(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Config)
		want   string // 期望错误信息包含的子串
	}{
		{"无主题", func(c *Config) { c.Topics = nil }, "topics"},
		{"无目标", func(c *Config) { c.Targets = nil }, "targets"},
		{"订阅引用不存在的主题", func(c *Config) { c.Subscriptions[0].Topics = []string{"ghost"} }, "不存在的 topic"},
		{"目标引用不存在", func(c *Config) { c.Subscriptions[0].Targets = []string{"ghost"} }, "不存在的 target"},
		{"非法 cron", func(c *Config) { c.Subscriptions[0].Cron = "not-a-cron" }, "不合法"},
		{"订阅重名", func(c *Config) {
			c.Subscriptions = append(c.Subscriptions, Subscription{Name: "订阅A", Topics: []string{"t1"}, Synthesis: "s", Cron: "0 9 * * *", Targets: []string{"mail"}})
		}, "subscription 名字重复"},
		{"主题重名", func(c *Config) {
			c.Topics = append(c.Topics, Topic{Name: "t1", Prompt: "p2"})
		}, "topic 名字重复"},
		{"email 缺 to", func(c *Config) { c.Targets[0].To = "" }, "缺少 to"},
		{"非法通道类型", func(c *Config) { c.Targets[0].Type = "sms" }, "仅支持 email"},
		{"订阅无主题", func(c *Config) { c.Subscriptions[0].Topics = nil }, "未关联任何主题"},
		{"订阅主题重复", func(c *Config) { c.Subscriptions[0].Topics = []string{"t1", "t1"} }, "topics 中"},
		{"订阅无合成提示词", func(c *Config) { c.Subscriptions[0].Synthesis = "" }, "synthesis 不能为空"},
		{"订阅无目标", func(c *Config) { c.Subscriptions[0].Targets = nil }, "未配置任何 targets"},
		{"订阅引用不存在的空间", func(c *Config) { c.Subscriptions[0].Space = "ghost" }, "不存在的产物空间"},
		{"空 prompt 主题", func(c *Config) { c.Topics[0].Prompt = "" }, "prompt 不能为空"},
		{"非法 mailer 类型", func(c *Config) { c.Mailer.Type = "carrier-pigeon" }, "站内信 / smtp"},
		{"smtp 缺 host/from", func(c *Config) { c.Mailer.Type = MailerTypeSMTP }, "mailer.smtp.host"},
		{"llm 缺 base_url", func(c *Config) { c.LLM.BaseURL = "" }, "llm.base_url"},
		{"llm 缺 model", func(c *Config) { c.LLM.Model = "" }, "llm.model"},
		{"llm 超时非正数", func(c *Config) { c.LLM.TimeoutSec = 0 }, "timeout_sec"},
		{"llm 步数非正数", func(c *Config) { c.LLM.MaxStep = 0 }, "max_step"},
		{"llm 非法思考模式", func(c *Config) { c.LLM.Thinking = "maybe" }, "llm.thinking"},
		{"llm 非法 effort", func(c *Config) { c.LLM.Thinking = ThinkingEnabled; c.LLM.ReasoningEffort = "ultra" }, "reasoning_effort"},
		{"effort 未开启思考", func(c *Config) { c.LLM.ReasoningEffort = "low" }, "thinking 为"},
		{"搜索提供方类型非法", func(c *Config) {
			c.Search.Providers = []SearchProviderConfig{{Type: "bingo", BaseURL: "https://search.example.com"}}
		}, "仅支持 deepseek"},
		{"搜索提供方缺协议", func(c *Config) {
			c.Search.Providers = []SearchProviderConfig{{Type: SearchProviderDeepSeek, BaseURL: "api.example.com"}}
		}, "base_url"},
		{"时区非法", func(c *Config) { c.Runtime.Timezone = "Mars/Olympus" }, "runtime.timezone"},
		{"空间重名", func(c *Config) {
			c.Storage.Spaces = []StorageSpace{
				{Name: "sp", Type: StorageTypeLocal},
				{Name: "sp", Type: StorageTypeLocal},
			}
		}, "storage.space 名字重复"},
		{"空间非法类型", func(c *Config) {
			c.Storage.Spaces = []StorageSpace{{Name: "sp", Type: "nas"}}
		}, "仅支持 local"},
		{"空间 sftp 缺 host", func(c *Config) {
			c.Storage.Spaces = []StorageSpace{{Name: "sp", Type: StorageTypeSFTP}}
		}, "sftp.host"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := validConfig()
			tc.mutate(cfg)
			err := cfg.Finalize()
			if err == nil {
				t.Fatalf("期望校验失败,但通过了")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("错误信息 %q 未包含 %q", err.Error(), tc.want)
			}
		})
	}
}

func TestMultiTopicsSharedAcrossSubscriptions(t *testing.T) {
	// 同一主题可被多个订阅引用(多对多);订阅可关联多个主题
	cfg := validConfig()
	cfg.Topics = append(cfg.Topics, Topic{Name: "t2", Prompt: "p2"})
	cfg.Subscriptions = append(cfg.Subscriptions, Subscription{
		Name: "订阅B", Topics: []string{"t1", "t2"}, Synthesis: DefaultSynthesis,
		Cron: "0 9 * * *", Targets: []string{"mail"},
	})
	if err := cfg.Finalize(); err != nil {
		t.Fatalf("多对多订阅应合法: %v", err)
	}
}

func TestMultiTargetsValid(t *testing.T) {
	cfg := &Config{
		Topics:  []Topic{{Name: "t", Prompt: "p"}},
		Targets: []Target{{Name: "m1", Type: "email", To: "a@b.c"}, {Name: "m2", Type: "email", To: "d@e.f"}},
		Subscriptions: []Subscription{{
			Name: "订阅A", Topics: []string{"t"}, Synthesis: DefaultSynthesis,
			Cron: "0 8 * * *", Targets: []string{"m1", "m2"},
		}},
		LLM:    LLMConfig{BaseURL: "https://api.example.com", Model: "test-model", TimeoutSec: 60, MaxStep: 10},
		Mailer: MailerConfig{Type: MailerTypeInbox},
	}
	if err := cfg.Finalize(); err != nil {
		t.Fatalf("多目标订阅应合法: %v", err)
	}
	if len(cfg.Subscriptions[0].Targets) != 2 {
		t.Errorf("订阅字段不符: %+v", cfg.Subscriptions[0])
	}
}

func TestFinalizeNormalizesLegacyMailerType(t *testing.T) {
	cfg := validConfig()
	cfg.Mailer.Type = "dryrun" // 旧库中的历史值
	if err := cfg.Finalize(); err != nil {
		t.Fatalf("旧值归一化不应报错: %v", err)
	}
	if cfg.Mailer.Type != MailerTypeInbox {
		t.Errorf("mailer.type = %q,期望归一化为 %q", cfg.Mailer.Type, MailerTypeInbox)
	}
}

func TestFinalizeBackfillsDefaultSpace(t *testing.T) {
	cfg := validConfig()
	cfg.Storage = StorageConfig{} // 未配置任何空间
	if err := cfg.Finalize(); err != nil {
		t.Fatalf("空空间配置不应报错: %v", err)
	}
	if len(cfg.Storage.Spaces) != 1 || cfg.Storage.Spaces[0].Name != DefaultSpaceName || cfg.Storage.Spaces[0].Type != StorageTypeLocal {
		t.Errorf("应回填一个本地默认空间,得到 %+v", cfg.Storage.Spaces)
	}
}

func TestFinalizeWrapsLegacyFlatStorage(t *testing.T) {
	// 旧库单空间扁平 JSON 反序列化后的形态
	cfg := validConfig()
	cfg.Storage = StorageConfig{Type: StorageTypeLocal, Path: "reports", PeriodDays: 7, MaxDirs: 10}
	if err := cfg.Finalize(); err != nil {
		t.Fatalf("旧扁平配置不应报错: %v", err)
	}
	if len(cfg.Storage.Spaces) != 1 {
		t.Fatalf("应包装为单个空间,得到 %+v", cfg.Storage.Spaces)
	}
	sp := cfg.Storage.Spaces[0]
	if sp.Name != DefaultSpaceName || sp.Type != StorageTypeLocal || sp.Path != "reports" || sp.PeriodDays != 7 || sp.MaxDirs != 10 {
		t.Errorf("包装后的空间字段不符: %+v", sp)
	}
	// 兼容扁平字段应被清空,持久化时只保留 Spaces
	if cfg.Storage.Type != "" || cfg.Storage.Path != "" {
		t.Errorf("扁平字段应清空,得到 %+v", cfg.Storage)
	}
}

func TestFinalizeBackfillsDefaultSearch(t *testing.T) {
	cfg := validConfig()
	cfg.Search = SearchConfig{} // 旧库没有 search 设置段
	if err := cfg.Finalize(); err != nil {
		t.Fatalf("空搜索配置不应报错: %v", err)
	}
	if len(cfg.Search.Providers) != 1 {
		t.Fatalf("应回填一个默认搜索提供方,得到 %+v", cfg.Search.Providers)
	}
	p := cfg.Search.Providers[0]
	if p.Type != SearchProviderDeepSeek || p.BaseURL != DefaultSearchBaseURL {
		t.Errorf("默认提供方不符: %+v", p)
	}
	// The default endpoint is named after its type, so the key stored by the old
	// type-keyed scheme (search.deepseek.api_key) stays its own key.
	if p.Name != SearchProviderDeepSeek {
		t.Errorf("default provider name = %q, want %q", p.Name, SearchProviderDeepSeek)
	}
}

func TestFinalizeAssignsProviderNames(t *testing.T) {
	deepseek := func(url string) SearchProviderConfig {
		return SearchProviderConfig{Type: SearchProviderDeepSeek, BaseURL: url}
	}
	cases := []struct {
		name      string
		providers []SearchProviderConfig
		want      []string
	}{
		{"legacy list is named after the type, in order",
			[]SearchProviderConfig{deepseek("https://a.example.com"), deepseek("https://b.example.com")},
			[]string{"deepseek", "deepseek-2"}},
		{"existing names are kept and a nameless endpoint avoids them",
			[]SearchProviderConfig{{Name: "deepseek-2", Type: SearchProviderDeepSeek, BaseURL: "https://a.example.com"}, deepseek("https://b.example.com")},
			[]string{"deepseek-2", "deepseek"}},
		{"a candidate taken by another endpoint is skipped",
			[]SearchProviderConfig{{Name: "deepseek-2", Type: SearchProviderDeepSeek, BaseURL: "https://a.example.com"}, deepseek("https://b.example.com"), deepseek("https://c.example.com")},
			[]string{"deepseek-2", "deepseek", "deepseek-3"}},
		{"an unusable type falls back to provider",
			[]SearchProviderConfig{{Type: "Not A Type", BaseURL: "https://a.example.com"}},
			[]string{"provider"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &SearchConfig{Providers: tc.providers}
			cfg.finalize()
			got := make([]string, 0, len(cfg.Providers))
			for _, p := range cfg.Providers {
				got = append(got, p.Name)
			}
			if strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Errorf("names = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestValidateRejectsProviderNames(t *testing.T) {
	deepseek := "https://search.example.com"
	cases := []struct {
		name      string
		providers []SearchProviderConfig
		want      string
	}{
		{"duplicate name",
			[]SearchProviderConfig{{Name: "relay", Type: SearchProviderDeepSeek, BaseURL: deepseek}, {Name: "relay", Type: SearchProviderDeepSeek, BaseURL: deepseek}},
			"already used by another provider"},
		{"name outside the pattern",
			[]SearchProviderConfig{{Name: "Relay Key", Type: SearchProviderDeepSeek, BaseURL: deepseek}},
			"must match " + providerNamePattern},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := (&SearchConfig{Providers: tc.providers}).Validate()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Validate() = %v, want an error containing %q", err, tc.want)
			}
		})
	}
}

func TestValidateThinking(t *testing.T) {
	cases := []struct {
		name     string
		thinking string
		effort   string
	}{
		{"未配置", "", ""},
		{"显式关闭", ThinkingDisabled, ""},
		{"开启并指定投入", ThinkingEnabled, "high"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			llm := validConfig().LLM
			llm.Thinking, llm.ReasoningEffort = tc.thinking, tc.effort
			if err := llm.ValidateThinking(); err != nil {
				t.Errorf("应通过校验,得到 %v", err)
			}
		})
	}
}

func TestDefaultSynthesisWithin200Chars(t *testing.T) {
	if n := len([]rune(DefaultSynthesis)); n > 200 {
		t.Errorf("默认合成提示词 %d 字,超出 200 字上限", n)
	}
}

// smtpConfig returns a valid config whose mailer really sends email: the
// precondition of the reply-driven research feature.
func smtpConfig() *Config {
	cfg := validConfig()
	cfg.Mailer = MailerConfig{
		Type: MailerTypeSMTP,
		Smtp: SmtpConfig{Host: "smtp.example.com", From: "bot@example.com"},
	}
	return cfg
}

// enabledInbound returns a valid enabled inbound section.
func enabledInbound() InboundConfig {
	return InboundConfig{
		Enabled:         true,
		Imap:            ImapConfig{Host: "imap.example.com", Username: "bot@example.com"},
		PollIntervalSec: DefaultInboundPollIntervalSec,
		Research:        ResearchConfig{MaxStep: DefaultResearchMaxStep},
	}
}

func TestValidateInboundEnabled(t *testing.T) {
	cfg := smtpConfig()
	cfg.Inbound = enabledInbound()
	cfg.Inbound.ReplyTo = "replies@example.com"
	if err := cfg.Finalize(); err != nil {
		t.Fatalf("valid inbound config should pass: %v", err)
	}
}

func TestValidateInboundDisabledIgnoresFields(t *testing.T) {
	// The mailer is in in-app message mode and the stored fields are garbage:
	// a disabled section is always valid, so old or half-filled rows load fine.
	cfg := validConfig()
	cfg.Inbound = InboundConfig{
		Imap:            ImapConfig{Port: -1},
		PollIntervalSec: -5,
		ReplyTo:         "not an address",
	}
	if err := cfg.Finalize(); err != nil {
		t.Fatalf("disabled inbound section should pass: %v", err)
	}
}

func TestValidateInboundErrors(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Config)
		want   string
	}{
		{"missing host", func(c *Config) { c.Inbound.Imap.Host = "" }, "inbound.imap.host"},
		{"missing username", func(c *Config) { c.Inbound.Imap.Username = "" }, "inbound.imap.username"},
		{"invalid port", func(c *Config) { c.Inbound.Imap.Port = 70000 }, "inbound.imap.port"},
		{"poll interval too short", func(c *Config) { c.Inbound.PollIntervalSec = 5 }, "inbound.poll_interval_sec"},
		{"max step out of range", func(c *Config) { c.Inbound.Research.MaxStep = MaxResearchMaxStep + 1 }, "inbound.research.max_step"},
		{"invalid reply_to", func(c *Config) { c.Inbound.ReplyTo = "not an address" }, "inbound.reply_to"},
		{"in-app message mode", func(c *Config) { c.Mailer.Type = MailerTypeInbox }, "inbound.enabled requires mailer.type"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := smtpConfig()
			cfg.Inbound = enabledInbound()
			tc.mutate(cfg)
			err := cfg.Finalize()
			if err == nil {
				t.Fatalf("expected a validation error, got none")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %q does not contain %q", err.Error(), tc.want)
			}
		})
	}
}

func TestFinalizeFillsInboundDefaults(t *testing.T) {
	// An old database has no inbound row at all: the zero value must load with defaults.
	cfg := validConfig()
	cfg.Inbound = InboundConfig{}
	if err := cfg.Finalize(); err != nil {
		t.Fatalf("empty inbound section should pass: %v", err)
	}
	in := cfg.Inbound
	if in.Enabled {
		t.Errorf("inbound should stay disabled by default")
	}
	if in.Imap.Port != DefaultIMAPPort || in.PollIntervalSec != DefaultInboundPollIntervalSec || in.Research.MaxStep != DefaultResearchMaxStep {
		t.Errorf("defaults not filled: %+v", in)
	}
}
