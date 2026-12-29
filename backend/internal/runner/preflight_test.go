package runner

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"

	"github.com/tomasgdl/infosentinel/backend/internal/config"
	"github.com/tomasgdl/infosentinel/backend/internal/repository"
)

// chatCompletion 是 OpenAI 兼容对话接口的最小成功响应。
const chatCompletion = `{"id":"chatcmpl-1","object":"chat.completion","created":1700000000,"model":"m",` +
	`"choices":[{"index":0,"message":{"role":"assistant","content":"OK"},"finish_reason":"stop"}],` +
	`"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4}}`

// newBackend 启动同时提供模型服务与搜索服务的替身;fail 为 true 时一律返回 500。
func newBackend(t *testing.T, fail bool) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail {
			http.Error(w, "upstream unavailable", http.StatusInternalServerError)
			return
		}
		var body string
		switch r.URL.Path {
		case "/chat/completions":
			body = chatCompletion
		case "/v1/tools/search":
			body = `{"results":[{"title":"t","url":"https://a.com/x"}]}`
		default:
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if _, err := io.WriteString(w, body); err != nil {
			t.Errorf("写响应 %s: %v", r.URL.Path, err)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// newPreflightRunner 构造指向给定地址的执行器。
func newPreflightRunner(llmBase, searchBase string, secrets *config.Resolver) *Runner {
	cfg := &repository.Config{
		LLM:    repository.LLMConfig{BaseURL: llmBase, Model: "test-model", TimeoutSec: 5},
		Search: oneProvider(searchBase),
	}
	return &Runner{cfg: cfg, secrets: secrets}
}

func checkByName(report *PreflightReport, name string) (Check, bool) {
	for _, c := range report.Checks {
		if c.Name == name {
			return c, true
		}
	}
	return Check{}, false
}

func TestPreflight(t *testing.T) {
	withKey := func() *config.Resolver {
		return config.NewResolver(&fakeSecretRepo{values: map[string]string{config.NameLLMAPIKey: "k"}})
	}
	searchName := CheckSearch + "(" + repository.SearchProviderDeepSeek + ")"

	t.Run("全部连通", func(t *testing.T) {
		base := newBackend(t, false)
		report := newPreflightRunner(base, base, withKey()).Preflight(t.Context())

		if report.HasProblem() {
			t.Errorf("不应有问题项: %+v", report.Checks)
		}
		for _, name := range []string{CheckLLM, searchName} {
			c, ok := checkByName(report, name)
			if !ok || !c.OK {
				t.Errorf("%s 应通过,得到 %+v(共 %d 项)", name, c, len(report.Checks))
			}
			if c.Duration == "" {
				t.Errorf("%s 应记录耗时", name)
			}
		}
	})

	t.Run("未配置密钥时标记为跳过", func(t *testing.T) {
		base := newBackend(t, false)
		report := newPreflightRunner(base, base, config.NewResolver(&fakeSecretRepo{})).Preflight(t.Context())

		if report.HasProblem() {
			t.Errorf("未配置不算失败: %+v", report.Checks)
		}
		for _, name := range []string{CheckLLM, searchName} {
			c, ok := checkByName(report, name)
			if !ok || !c.Skipped || c.OK {
				t.Errorf("%s 应标记为跳过,得到 %+v", name, c)
			}
		}
	})

	t.Run("服务报错时记为未通过", func(t *testing.T) {
		base := newBackend(t, true)
		report := newPreflightRunner(base, base, withKey()).Preflight(t.Context())

		if !report.HasProblem() {
			t.Fatalf("服务报错应有问题项: %+v", report.Checks)
		}
		for _, name := range []string{CheckLLM, searchName} {
			c, ok := checkByName(report, name)
			if !ok || c.OK || c.Skipped || c.Message == "" {
				t.Errorf("%s 应未通过并带原因,得到 %+v", name, c)
			}
		}
	})

	t.Run("搜索服务不可达时只有搜索未通过", func(t *testing.T) {
		llmBase := newBackend(t, false)
		// 起一个随即关掉的替身:它的地址会连接被拒绝。
		// 地址与模型服务不同主机,密钥不会回退,所以给它专用的搜索密钥
		closed := httptest.NewServer(http.NotFoundHandler())
		closed.Close()
		secrets := config.NewResolver(&fakeSecretRepo{values: map[string]string{
			config.NameLLMAPIKey: "k",
			config.SearchAPIKeyName(repository.SearchProviderDeepSeek): "sk",
		}})

		report := newPreflightRunner(llmBase, closed.URL, secrets).Preflight(t.Context())
		if !report.HasProblem() {
			t.Fatal("搜索不可达应有问题项")
		}
		if c, _ := checkByName(report, CheckLLM); !c.OK {
			t.Errorf("模型服务应通过,得到 %+v", c)
		}
		if c, _ := checkByName(report, searchName); c.OK || c.Skipped {
			t.Errorf("搜索服务应未通过,得到 %+v", c)
		}
	})
}

func TestPreflightEmailIMAP(t *testing.T) {
	withKey := func(secrets map[string]string) *config.Resolver {
		secrets[config.NameLLMAPIKey] = "k"
		return config.NewResolver(&fakeSecretRepo{values: secrets})
	}
	inboundCheck := func(rn *Runner) Check {
		report := rn.Preflight(t.Context())
		c, ok := checkByName(report, CheckEmailIMAP)
		if !ok {
			t.Fatalf("the report has no %q check: %+v", CheckEmailIMAP, report.Checks)
		}
		return c
	}

	t.Run("skipped while the feature is off", func(t *testing.T) {
		base := newBackend(t, false)
		if c := inboundCheck(newPreflightRunner(base, base, withKey(map[string]string{}))); !c.Skipped || c.OK {
			t.Errorf("want a skipped check, got %+v", c)
		}
	})

	t.Run("skipped without an authorization code", func(t *testing.T) {
		base := newBackend(t, false)
		rn := newPreflightRunner(base, base, withKey(map[string]string{}))
		rn.cfg.Email = repository.EmailConfig{
			Enabled: true,
			Address: "bot@qq.com",
			Imap:    repository.ImapConfig{Host: "imap.qq.com"},
			Reply:   repository.ReplyConfig{Enabled: true},
		}
		if c := inboundCheck(rn); !c.Skipped || c.OK {
			t.Errorf("want a skipped check, got %+v", c)
		}
	})

	t.Run("fails when the mailbox is unreachable", func(t *testing.T) {
		base := newBackend(t, false)
		// A server started and closed at once: its address refuses connections.
		closed := httptest.NewServer(http.NotFoundHandler())
		host, port := hostPort(t, closed.URL)
		closed.Close()
		rn := newPreflightRunner(base, base, withKey(map[string]string{config.NameEmailPassword: "code"}))
		rn.cfg.Email = repository.EmailConfig{
			Enabled: true,
			Address: "bot@qq.com",
			Imap:    repository.ImapConfig{Host: host, Port: port},
			Reply:   repository.ReplyConfig{Enabled: true},
		}
		c := inboundCheck(rn)
		if c.OK || c.Skipped || c.Message == "" {
			t.Errorf("want a failed check with a reason, got %+v", c)
		}
	})
}

// hostPort splits a stub URL into the host and port the IMAP client dials.
func hostPort(t *testing.T, rawURL string) (string, int) {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("parse %s: %v", rawURL, err)
	}
	host, portText, err := net.SplitHostPort(u.Host)
	if err != nil {
		t.Fatalf("split %s: %v", u.Host, err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatalf("port %s: %v", portText, err)
	}
	return host, port
}

func TestPreflightReportHasProblem(t *testing.T) {
	cases := []struct {
		name    string
		report  *PreflightReport
		problem bool
	}{
		{"空报告", nil, false},
		{"通过", &PreflightReport{Checks: []Check{{Name: "a", OK: true}}}, false},
		{"跳过不算问题", &PreflightReport{Checks: []Check{{Name: "a", Skipped: true}}}, false},
		{"未通过", &PreflightReport{Checks: []Check{{Name: "a", OK: true}, {Name: "b"}}}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.report.HasProblem(); got != tc.problem {
				t.Errorf("HasProblem() = %v,期望 %v", got, tc.problem)
			}
		})
	}
}
