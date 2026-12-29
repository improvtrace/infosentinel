// preflight.go 实现启动预检:服务启动后检查采集与生成所依赖的外部服务,
// 结果通过界面接口暴露,问题在页面顶部提示,而不是等到触发执行时才失败。
package runner

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/cloudwego/eino/schema"

	"github.com/tomasgdl/infosentinel/backend/internal/agent"
	"github.com/tomasgdl/infosentinel/backend/internal/config"
	"github.com/tomasgdl/infosentinel/backend/internal/repository"
	"github.com/tomasgdl/infosentinel/backend/pkg/mailbox"
	"github.com/tomasgdl/infosentinel/backend/pkg/search"
)

// Check 是一项预检结果。OK 与 Skipped 都为 false 表示该项未通过。
type Check struct {
	// Name 是检查项名称。
	Name string `json:"name"`
	// OK 表示检查通过。
	OK bool `json:"ok"`
	// Skipped 表示因未配置而跳过,不算失败。
	Skipped bool `json:"skipped"`
	// Message 是结果说明。
	Message string `json:"message"`
	// Duration 是检查耗时。
	Duration string `json:"duration"`
}

// PreflightReport 是一次预检的报告。
type PreflightReport struct {
	// At 是预检开始时间。
	At time.Time `json:"at"`
	// Checks 是各项结果,按执行顺序。
	Checks []Check `json:"checks"`
}

// HasProblem 报告是否有未通过的检查项(因未配置而跳过的不算)。
func (r *PreflightReport) HasProblem() bool {
	if r == nil {
		return false
	}
	for _, c := range r.Checks {
		if !c.OK && !c.Skipped {
			return true
		}
	}
	return false
}

// 预检项名称。
const (
	CheckLLM       = "模型服务"
	CheckSearch    = "搜索服务"
	CheckEmailIMAP = "邮箱(收信)"
)

// preflightTimeout 限制预检总时长:预检在启动后执行,不应长时间占用。
const preflightTimeout = 20 * time.Second

// Preflight 检查模型服务、各搜索提供方与收信邮箱的连通性,每项发一次最小请求。
// 已配置的必须可达;未配置的标记为跳过。
func (r *Runner) Preflight(ctx context.Context) *PreflightReport {
	ctx, cancel := context.WithTimeout(ctx, preflightTimeout)
	defer cancel()

	report := &PreflightReport{At: time.Now(), Checks: []Check{}}
	report.Checks = append(report.Checks, r.checkLLM(ctx))
	report.Checks = append(report.Checks, r.checkSearch(ctx)...)
	report.Checks = append(report.Checks, r.checkEmailIMAP(ctx))
	return report
}

// checkEmailIMAP logs into the mailbox that receives replies. Reply research
// being off, or the authorization code missing, counts as skipped rather than failed.
func (r *Runner) checkEmailIMAP(ctx context.Context) Check {
	if !r.cfg.Email.Reply.Enabled {
		return skipped(CheckEmailIMAP, "未启用回信深研")
	}
	password, err := r.secrets.EmailIMAPPassword(ctx, "", false)
	if err != nil {
		return Check{Name: CheckEmailIMAP, Message: "解析授权码失败: " + err.Error()}
	}
	if password == "" {
		return skipped(CheckEmailIMAP, "未配置邮箱授权码")
	}

	start := time.Now()
	unseen, err := mailbox.Check(ctx, r.cfg.Email.Imap.MailboxConfig(r.cfg.Email.Address, password))
	if err != nil {
		return failed(CheckEmailIMAP, err, start)
	}
	return Check{Name: CheckEmailIMAP, OK: true, Message: fmt.Sprintf("连通正常,未读 %d 封", unseen), Duration: elapsed(start)}
}

// checkLLM 用一次最小对话请求验证模型配置与密钥。
func (r *Runner) checkLLM(ctx context.Context) Check {
	apiKey, err := r.secrets.LLMAPIKey(ctx)
	if errors.Is(err, config.ErrNotConfigured) {
		return skipped(CheckLLM, "模型 API Key 未配置")
	}
	if err != nil {
		return Check{Name: CheckLLM, Message: "解析密钥失败: " + err.Error()}
	}

	start := time.Now()
	// The probe runs inside the preflight budget (20s): think at the lowest effort
	// so the check stays fast on thinking-heavy models.
	probeCfg := *r.cfg
	probeCfg.LLM.ReasoningEffort = repository.EffortLow
	cm, err := agent.NewChatModel(ctx, &probeCfg, apiKey)
	if err != nil {
		return failed(CheckLLM, err, start)
	}
	msgs := []*schema.Message{{Role: schema.User, Content: "请只回复:OK"}}
	if _, err := cm.Generate(ctx, msgs); err != nil {
		return failed(CheckLLM, err, start)
	}
	return passed(CheckLLM, start)
}

// checkSearch verifies each search endpoint with one minimal query, named by
// its identifier (the first endpoint of a type carries the type as its name);
// an endpoint without a key is reported as skipped.
func (r *Runner) checkSearch(ctx context.Context) []Check {
	checks := make([]Check, 0, len(r.cfg.Search.Providers))
	for _, p := range r.cfg.Search.Providers {
		name := CheckSearch + "(" + p.Name + ")"
		key, err := r.secrets.SearchAPIKey(ctx, p, r.cfg.LLM.BaseURL)
		if err != nil {
			checks = append(checks, Check{Name: name, Message: "解析密钥失败: " + err.Error()})
			continue
		}
		if key == "" {
			checks = append(checks, skipped(name, "未配置密钥"))
			continue
		}

		start := time.Now()
		provider, err := search.New(p.Type, search.Config{BaseURL: p.BaseURL, APIKey: key})
		if err != nil {
			checks = append(checks, failed(name, err, start))
			continue
		}
		if _, err := provider.Search(ctx, search.Query{Text: "connectivity test", Count: 1}); err != nil {
			checks = append(checks, failed(name, err, start))
			continue
		}
		checks = append(checks, passed(name, start))
	}
	return checks
}

func passed(name string, start time.Time) Check {
	return Check{Name: name, OK: true, Message: "连通正常", Duration: elapsed(start)}
}

func failed(name string, err error, start time.Time) Check {
	return Check{Name: name, Message: err.Error(), Duration: elapsed(start)}
}

func skipped(name, message string) Check {
	return Check{Name: name, Skipped: true, Message: message}
}

// elapsed 返回自 start 以来的耗时文本:不足 1 毫秒的保留微秒位,避免显示成 0s。
func elapsed(start time.Time) string {
	d := time.Since(start)
	if d < time.Millisecond {
		return d.Round(time.Microsecond).String()
	}
	return d.Round(time.Millisecond).String()
}
