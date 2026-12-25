package pusher

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/tomasgdl/infosentinel/backend/internal/artifact"
	"github.com/tomasgdl/infosentinel/backend/internal/repository"
	"github.com/tomasgdl/infosentinel/backend/pkg/storage"
)

func emailTarget(name, to string) *repository.Target {
	return &repository.Target{Name: name, Type: "email", To: to, SubjectPrefix: "[InfoSentinel]"}
}

func mailerCfg(mode string) *repository.MailerConfig {
	return &repository.MailerConfig{Type: mode}
}

// newTestArtifacts 在临时目录上构建含单个本地产物空间的集合。
func newTestArtifacts(t *testing.T) *artifact.Spaces {
	t.Helper()
	store, err := storage.New(storage.Config{Type: storage.TypeLocal, Root: t.TempDir()})
	if err != nil {
		t.Fatalf("创建本地存储: %v", err)
	}
	m, err := artifact.New(artifact.Options{Store: store})
	if err != nil {
		t.Fatalf("创建产物空间: %v", err)
	}
	spaces := artifact.NewSpaces()
	space := &repository.StorageSpace{Name: "默认空间", Type: repository.StorageTypeLocal}
	spaces.Add(space, m)
	return spaces
}

func TestEmailPusherInbox(t *testing.T) {
	arts := newTestArtifacts(t)
	p, err := New(emailTarget("mailbox", "me@example.com"), mailerCfg(repository.MailerTypeInbox), "", arts, "默认空间")
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	res, err := p.Push(context.Background(), &Message{
		Subscription: "ai-agent",
		Subject:      "今日看点",
		Body:         "## Go\n- 新版本发布\n",
	})
	if err != nil {
		t.Fatalf("Push: %v", err)
	}

	// 产物写入分桶子目录,文件名为 <订阅名>-<时间戳>.html
	files, err := arts.List(context.Background())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(files) != 1 {
		t.Fatalf("应生成 1 个产物文件,得到 %d", len(files))
	}
	f := files[0]
	// 结果应携带产物 DSN(类型://空间名/分桶/文件名),描述包含 DSN
	if len(res.Artifacts) != 1 {
		t.Fatalf("站内信推送应返回 1 条产物 DSN,得到 %v", res.Artifacts)
	}
	dsn := res.Artifacts[0]
	want := artifact.DSN(repository.StorageTypeLocal, "默认空间", f.Bucket, f.Name)
	if dsn != want {
		t.Errorf("DSN = %q,期望 %q", dsn, want)
	}
	space, bucket, name, perr := artifact.ParseDSN(dsn)
	if perr != nil || space != "默认空间" || bucket != f.Bucket || name != f.Name {
		t.Errorf("ParseDSN(%q) = (%q,%q,%q,%v)", dsn, space, bucket, name, perr)
	}
	if !strings.Contains(res.Detail, dsn) {
		t.Errorf("Push 描述 %q 应包含 DSN %q", res.Detail, dsn)
	}
	if !strings.HasPrefix(f.Name, "ai-agent-") || !strings.HasSuffix(f.Name, ".html") {
		t.Errorf("文件名应含订阅名且为 html: %q", f.Name)
	}

	raw, err := arts.Read(context.Background(), "默认空间", f.Bucket, f.Name)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	content := string(raw)
	for _, want := range []string{
		"今日看点",                // 标题(head.subject 与 <title>)
		"[InfoSentinel] 今日看点", // 前缀已拼接
		"<h2>Go</h2>",         // Markdown 已渲染为 HTML
		"新版本发布",
		"<!DOCTYPE html>",
	} {
		if !strings.Contains(content, want) {
			t.Errorf("产物 HTML 缺少 %q", want)
		}
	}
}

// TestEmailPusherSMTPArchive 验证邮件模式的存档:订阅关联了产物空间时,
// 发信之外再落盘一份;存档失败不影响已发出的邮件。
const sentDetail = "email→a@b.c 已发送"

// sendOK 模拟一次成功的发信。每次返回新的结果:存档逻辑会原地追加描述,不能复用同一个对象。
var sendOK = func() (*Result, error) { return &Result{Detail: sentDetail}, nil }

// newSMTPPusher 返回关联指定产物空间的邮件模式推送器(直接构造,便于测试内部流程)。
func newSMTPPusher(t *testing.T, space string) (*EmailPusher, *artifact.Spaces) {
	t.Helper()
	arts := newTestArtifacts(t)
	return &EmailPusher{
		To:     "a@b.c",
		Mode:   repository.MailerTypeSMTP,
		Spaces: arts,
		Space:  space,
	}, arts
}

func TestEmailPusherSMTPArchive(t *testing.T) {
	msg := &Message{Subscription: "日报", Subject: "标题", Body: "<p>正文</p>"}

	t.Run("未关联产物空间只发信", func(t *testing.T) {
		p, _ := newSMTPPusher(t, "")
		res, err := p.sendWithArchive(t.Context(), msg, sendOK)
		if err != nil {
			t.Fatalf("不应报错: %v", err)
		}
		if len(res.Artifacts) != 0 {
			t.Errorf("未关联空间不应产生产物,得到 %v", res.Artifacts)
		}
	})

	t.Run("关联产物空间时同时落盘", func(t *testing.T) {
		p, arts := newSMTPPusher(t, "默认空间")
		res, err := p.sendWithArchive(t.Context(), msg, sendOK)
		if err != nil {
			t.Fatalf("不应报错: %v", err)
		}
		if len(res.Artifacts) != 1 {
			t.Fatalf("应产生 1 条产物 DSN,得到 %v", res.Artifacts)
		}
		files, err := arts.List(t.Context())
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if len(files) != 1 || !strings.HasPrefix(files[0].Name, "日报-") {
			t.Errorf("存档文件应以订阅名开头命名,得到 %+v", files)
		}
		if !strings.HasPrefix(res.Detail, sentDetail+";") {
			t.Errorf("描述应同时包含发信与存档两部分,得到 %q", res.Detail)
		}
	})

	t.Run("存档失败不影响已发出的邮件", func(t *testing.T) {
		p, _ := newSMTPPusher(t, "ghost")
		res, err := p.sendWithArchive(t.Context(), msg, sendOK)
		if err != nil {
			t.Fatalf("邮件已发出,不应因存档失败而报错: %v", err)
		}
		if !strings.Contains(res.Detail, "存档失败") || len(res.Artifacts) != 0 {
			t.Errorf("应记录存档失败原因,得到 %+v", res)
		}
	})

	t.Run("发信失败时不存档", func(t *testing.T) {
		p, arts := newSMTPPusher(t, "默认空间")
		sendErr := errors.New("SMTP 发送失败")
		sendFail := func() (*Result, error) { return nil, sendErr }
		if _, err := p.sendWithArchive(t.Context(), msg, sendFail); !errors.Is(err, sendErr) {
			t.Errorf("发信错误应原样返回,得到 %v", err)
		}
		files, err := arts.List(t.Context())
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if len(files) != 0 {
			t.Errorf("发信失败不应留下存档,得到 %+v", files)
		}
	})
}

func TestEmailPusherInboxRequiresSpace(t *testing.T) {
	arts := newTestArtifacts(t)
	// 未关联产物空间 → 明确报错
	p, _ := New(emailTarget("m", "a@b.c"), mailerCfg(repository.MailerTypeInbox), "", arts, "")
	_, err := p.Push(context.Background(), &Message{Subscription: "t", Subject: "s", Body: "b"})
	if err == nil || !strings.Contains(err.Error(), "未关联产物空间") {
		t.Errorf("未关联空间应返回配置引导错误,得到 %v", err)
	}

	// 关联了不存在的空间 → 明确报错
	p, _ = New(emailTarget("m", "a@b.c"), mailerCfg(repository.MailerTypeInbox), "", arts, "ghost")
	_, err = p.Push(context.Background(), &Message{Subscription: "t", Subject: "s", Body: "b"})
	if err == nil || !strings.Contains(err.Error(), "不存在") {
		t.Errorf("引用不存在空间应报错,得到 %v", err)
	}
}

func TestSMTPConfigErrors(t *testing.T) {
	arts := newTestArtifacts(t)
	// 未配置 host/from → 明确报错
	p, _ := New(emailTarget("m", "a@b.c"), mailerCfg(repository.MailerTypeSMTP), "", arts, "")
	_, err := p.Push(context.Background(), &Message{Subscription: "t", Subject: "s", Body: "b"})
	if err == nil || !strings.Contains(err.Error(), "host 与发件人地址") {
		t.Errorf("未配置 SMTP 应返回配置错误,得到 %v", err)
	}

	// 已配置 host/from 但未提供授权码 → 明确报错
	cfg := mailerCfg(repository.MailerTypeSMTP)
	cfg.Smtp = repository.SmtpConfig{Host: "smtp.example.com", Port: 465, From: "no-reply@example.com"}
	p, _ = New(emailTarget("m", "a@b.c"), cfg, "", arts, "")
	_, err = p.Push(context.Background(), &Message{Subscription: "t", Subject: "s", Body: "b"})
	if err == nil || !strings.Contains(err.Error(), "授权码") {
		t.Errorf("缺授权码应返回配置引导错误,得到 %v", err)
	}
}

func TestBuildMessage(t *testing.T) {
	p := &EmailPusher{
		To:            "me@example.com",
		SubjectPrefix: "[InfoSentinel]",
		Smtp:          repository.SmtpConfig{From: "no-reply@example.com"},
	}
	m := p.buildMessage(&Message{Subscription: "t1", Subject: "今日看点", Body: "正文"})

	from := m.GetHeader("From")
	if len(from) != 1 || from[0] != "no-reply@example.com" {
		t.Errorf("From = %v", from)
	}
	to := m.GetHeader("To")
	if len(to) != 1 || to[0] != "me@example.com" {
		t.Errorf("To = %v", to)
	}
	subject := m.GetHeader("Subject")
	// 非 ASCII 标题按 RFC 2047 编码(如 =?UTF-8?q?...?=),校验前缀与原文可解码性
	if len(subject) != 1 || !strings.Contains(subject[0], "InfoSentinel") {
		t.Errorf("Subject = %v", subject)
	}

	// 写出 MIME 报文,正文应为 HTML
	var buf bytes.Buffer
	if _, err := m.WriteTo(&buf); err != nil {
		t.Fatalf("WriteTo: %v", err)
	}
	if !strings.Contains(buf.String(), "Content-Type: text/html") {
		t.Error("正文应为 text/html")
	}
	if !strings.Contains(buf.String(), "<!DOCTYPE html>") {
		t.Error("正文应为渲染后的完整 HTML 文档")
	}
}

func TestSMTPSSLPolicy(t *testing.T) {
	if got := sslOrDefault(repository.SmtpConfig{Port: 465}); !got {
		t.Error("465 端口缺省应为隐式 TLS")
	}
	if got := sslOrDefault(repository.SmtpConfig{Port: 587}); got {
		t.Error("587 端口缺省应为 STARTTLS(非隐式 TLS)")
	}
	if got := sslOrDefault(repository.SmtpConfig{Port: 0}); !got {
		t.Error("端口缺省按 465 处理")
	}
	if got := sslOrDefault(repository.SmtpConfig{Port: 25, SSL: boolPtr(true)}); !got {
		t.Error("显式 ssl: true 应生效")
	}
	if got := sslOrDefault(repository.SmtpConfig{Port: 465, SSL: boolPtr(false)}); got {
		t.Error("显式 ssl: false 应覆盖端口缺省")
	}
}

func TestNewUnsupportedType(t *testing.T) {
	if _, err := New(&repository.Target{Name: "w", Type: "webhook"}, &repository.MailerConfig{}, "", nil, ""); err == nil {
		t.Error("未知通道类型应返回错误")
	}
}

func TestSanitize(t *testing.T) {
	if got := sanitize("a/b c\\d"); got != "a_b_c_d" {
		t.Errorf("sanitize = %q", got)
	}
	if time.Now().IsZero() {
		t.Error("sanity")
	}
}

func boolPtr(b bool) *bool { return &b }
