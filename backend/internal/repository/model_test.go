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
		LLM:   LLMConfig{BaseURL: "https://api.example.com", Model: "test-model", TimeoutSec: 60, MaxStep: 10},
		Inbox: InboxConfig{Enabled: true},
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
		{"no delivery channel", func(c *Config) { c.Inbox.Enabled = false }, "at least one delivery channel"},
		{"email enabled without an account", func(c *Config) { c.Inbox.Enabled = false; c.Email.Enabled = true }, "email.address"},
		{"llm 缺 base_url", func(c *Config) { c.LLM.BaseURL = "" }, "llm.base_url"},
		{"llm 缺 model", func(c *Config) { c.LLM.Model = "" }, "llm.model"},
		{"llm 超时非正数", func(c *Config) { c.LLM.TimeoutSec = 0 }, "timeout_sec"},
		{"llm 步数非正数", func(c *Config) { c.LLM.MaxStep = 0 }, "max_step"},
		{"llm 非法 effort", func(c *Config) { c.LLM.ReasoningEffort = "ultra" }, "reasoning_effort"},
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
		LLM:   LLMConfig{BaseURL: "https://api.example.com", Model: "test-model", TimeoutSec: 60, MaxStep: 10},
		Inbox: InboxConfig{Enabled: true},
	}
	if err := cfg.Finalize(); err != nil {
		t.Fatalf("多目标订阅应合法: %v", err)
	}
	if len(cfg.Subscriptions[0].Targets) != 2 {
		t.Errorf("订阅字段不符: %+v", cfg.Subscriptions[0])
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

func TestValidateReasoningEffort(t *testing.T) {
	cases := []struct {
		name   string
		effort string
	}{
		{"未配置", ""},
		{"低强度", EffortLow},
		{"默认强度", DefaultReasoningEffort},
		{"最高强度", EffortMax},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			llm := validConfig().LLM
			llm.ReasoningEffort = tc.effort
			if err := llm.ValidateReasoningEffort(); err != nil {
				t.Errorf("应通过校验,得到 %v", err)
			}
		})
	}
}

func TestFillReasoningEffortDefault(t *testing.T) {
	// 旧库的 llm 段没有 reasoning_effort 字段:加载时补默认值
	cfg := validConfig()
	cfg.LLM.ReasoningEffort = ""
	if err := cfg.Finalize(); err != nil {
		t.Fatalf("Finalize: %v", err)
	}
	if cfg.LLM.ReasoningEffort != DefaultReasoningEffort {
		t.Errorf("reasoning_effort = %q, want %q", cfg.LLM.ReasoningEffort, DefaultReasoningEffort)
	}
	// 显式配置保持原样
	cfg.LLM.ReasoningEffort = EffortLow
	if err := cfg.Finalize(); err != nil {
		t.Fatalf("Finalize: %v", err)
	}
	if cfg.LLM.ReasoningEffort != EffortLow {
		t.Errorf("reasoning_effort = %q, want %q", cfg.LLM.ReasoningEffort, EffortLow)
	}
}

func TestDefaultSynthesisWithin200Chars(t *testing.T) {
	if n := len([]rune(DefaultSynthesis)); n > 200 {
		t.Errorf("默认合成提示词 %d 字,超出 200 字上限", n)
	}
}

// emailConfig returns a valid config with the email channel on: the
// precondition of the reply-driven research feature.
func emailConfig() *Config {
	cfg := validConfig()
	cfg.Email = EmailConfig{
		Enabled: true,
		Address: "bot@example.com",
		Smtp:    SmtpConfig{Host: "smtp.example.com"},
		Imap:    ImapConfig{Host: "imap.example.com"},
	}
	return cfg
}

// enabledReply returns the reply-driven research settings, on.
func enabledReply() ReplyConfig {
	return ReplyConfig{Enabled: true, PollIntervalSec: DefaultReplyPollIntervalSec, MaxStep: DefaultReplyMaxStep}
}

func TestValidateEmailAndReplyEnabled(t *testing.T) {
	cfg := emailConfig()
	cfg.Email.Reply = enabledReply()
	cfg.Email.Reply.ReplyTo = "replies@example.com"
	if err := cfg.Finalize(); err != nil {
		t.Fatalf("valid email config should pass: %v", err)
	}
}

func TestValidateDisabledEmailIgnoresFields(t *testing.T) {
	// A disabled channel keeps whatever is stored, so old or half-filled rows
	// load fine; only reply research is rejected without the channel.
	cfg := validConfig()
	cfg.Email = EmailConfig{
		Address: "not an address",
		Smtp:    SmtpConfig{Port: -1},
		Imap:    ImapConfig{Port: -1},
		Reply:   ReplyConfig{PollIntervalSec: -5, ReplyTo: "not an address"},
	}
	if err := cfg.Finalize(); err != nil {
		t.Fatalf("disabled email channel should pass: %v", err)
	}
}

func TestValidateEmailErrors(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Config)
		want   string
	}{
		{"no delivery channel", func(c *Config) { c.Inbox.Enabled = false; c.Email.Enabled = false }, "at least one delivery channel"},
		{"reply research without the email channel", func(c *Config) {
			c.Email.Reply = enabledReply()
			c.Email.Enabled = false
		}, "email.reply.enabled requires email.enabled"},
		{"address is not a single address", func(c *Config) { c.Email.Address = "Bot <bot@example.com>" }, "email.address must be a single address"},
		{"missing smtp host", func(c *Config) { c.Email.Smtp.Host = "" }, "email.smtp.host"},
		{"invalid smtp port", func(c *Config) { c.Email.Smtp.Port = 70000 }, "email.smtp.port"},
		{"missing imap host", func(c *Config) {
			c.Email.Reply = enabledReply()
			c.Email.Imap.Host = ""
		}, "email.imap.host"},
		{"invalid imap port", func(c *Config) {
			c.Email.Reply = enabledReply()
			c.Email.Imap.Port = 70000
		}, "email.imap.port"},
		{"poll interval too short", func(c *Config) {
			c.Email.Reply = enabledReply()
			c.Email.Reply.PollIntervalSec = 5
		}, "email.reply.poll_interval_sec"},
		{"max step out of range", func(c *Config) {
			c.Email.Reply = enabledReply()
			c.Email.Reply.MaxStep = MaxReplyMaxStep + 1
		}, "email.reply.max_step"},
		{"invalid reply_to", func(c *Config) {
			c.Email.Reply = enabledReply()
			c.Email.Reply.ReplyTo = "not an address"
		}, "email.reply.reply_to"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := emailConfig()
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

func TestFinalizeFillsEmailDefaults(t *testing.T) {
	// No email row at all: the zero value must load with defaults, channel off.
	cfg := validConfig()
	cfg.Email = EmailConfig{}
	if err := cfg.Finalize(); err != nil {
		t.Fatalf("empty email channel should pass: %v", err)
	}
	e := cfg.Email
	if e.Enabled || e.Reply.Enabled {
		t.Errorf("the email channel and reply research should stay off by default")
	}
	if e.Smtp.Port != DefaultSMTPPort || e.Imap.Port != DefaultIMAPPort ||
		e.Reply.PollIntervalSec != DefaultReplyPollIntervalSec || e.Reply.MaxStep != DefaultReplyMaxStep {
		t.Errorf("defaults not filled: %+v", e)
	}
}

func TestFinalizePrefillsServersFromPreset(t *testing.T) {
	t.Run("a recognized domain fills the servers left empty", func(t *testing.T) {
		cfg := validConfig()
		cfg.Email = EmailConfig{Enabled: true, Address: "Bot@qq.com"}
		if err := cfg.Finalize(); err != nil {
			t.Fatalf("a QQ address with no servers entered should pass: %v", err)
		}
		e := cfg.Email
		if e.Smtp.Host != "smtp.qq.com" || e.Smtp.Port != 465 || e.Imap.Host != "imap.qq.com" || e.Imap.Port != 993 {
			t.Errorf("servers not prefilled: %+v", e)
		}
	})

	t.Run("servers entered by hand are kept", func(t *testing.T) {
		cfg := validConfig()
		cfg.Email = EmailConfig{Enabled: true, Address: "bot@qq.com", Smtp: SmtpConfig{Host: "relay.example.com", Port: 587}}
		if err := cfg.Finalize(); err != nil {
			t.Fatalf("Finalize: %v", err)
		}
		if cfg.Email.Smtp.Host != "relay.example.com" || cfg.Email.Smtp.Port != 587 {
			t.Errorf("the SMTP server entered by hand was changed: %+v", cfg.Email.Smtp)
		}
		if cfg.Email.Imap.Host != "imap.qq.com" {
			t.Errorf("the IMAP server left empty was not prefilled: %+v", cfg.Email.Imap)
		}
	})

	t.Run("an unknown domain leaves the servers empty", func(t *testing.T) {
		cfg := validConfig()
		cfg.Email = EmailConfig{Enabled: true, Address: "bot@example.com"}
		err := cfg.Finalize()
		if err == nil || !strings.Contains(err.Error(), "email.smtp.host") {
			t.Errorf("enabling an unknown domain without a server = %v, want a missing host error", err)
		}
	})
}

func TestLoginNameFallsBackToAddress(t *testing.T) {
	const address = "bot@example.com"
	if got := (SmtpConfig{}).LoginName(address); got != address {
		t.Errorf("SMTP login name = %q, want the address", got)
	}
	if got := (SmtpConfig{Username: "relay"}).LoginName(address); got != "relay" {
		t.Errorf("SMTP login name = %q, want the username", got)
	}
	if got := (ImapConfig{Username: "other@example.com"}).LoginName(address); got != "other@example.com" {
		t.Errorf("IMAP login name = %q, want the username", got)
	}
	mb := (ImapConfig{Host: "imap.example.com", Port: 993}).MailboxConfig(address, "code")
	if mb.Username != address || mb.Password != "code" || mb.Host != "imap.example.com" || mb.Port != 993 {
		t.Errorf("MailboxConfig = %+v, want the address as login name and the given password", mb)
	}
}
