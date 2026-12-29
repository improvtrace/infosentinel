// Package pusher 定义推送通道抽象及其实现。
// 两个投递渠道各有一个实现:站内信(报告写入订阅关联的产物空间,界面在线查看)
// 与邮箱(由邮箱账号经 SMTP 真实投递到推送目标)。两者可同时生效。
// 后续可扩展 webhook、IM 等通道类型。
package pusher

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	netmail "net/mail"
	"strconv"
	"strings"
	"time"

	"gopkg.in/mail.v2"

	"github.com/tomasgdl/infosentinel/backend/internal/artifact"
	"github.com/tomasgdl/infosentinel/backend/internal/repository"
	"github.com/tomasgdl/infosentinel/backend/pkg/render"
)

// Message 是一条待推送的报告。
type Message struct {
	Subscription string // 产生该报告的订阅名,用于日志与产物命名
	Subject      string // 标题(不含通道前缀)
	Body         string // 报告正文(Markdown 或 HTML 片段,推送前统一渲染为完整 HTML 文档)

	// MessageID is the RFC 5322 msg-id of this message, angle brackets included.
	// The caller sets a value it can recognise in a later reply (the runner encodes
	// the run record ID in it); when empty a random one is generated.
	MessageID string
	// ReplyTo is the address replies to this message should be sent to. Empty
	// means no Reply-To header, so replies go to the sender address.
	ReplyTo string
	// InReplyTo is the msg-id of the message this one answers, and References
	// lists the msg-ids of the thread before it. Both are set only when
	// answering inside an existing thread.
	InReplyTo  string
	References string
}

// Result 是一次推送的结果:描述文案与产物 DSN 列表(站内信渠道写入了产物时非空)。
type Result struct {
	// Detail 是结果描述(投递摘要/产物 DSN),用于测试反馈与日志。
	Detail string
	// Artifacts 是本次推送写入的产物路径(DSN 格式:类型://空间名/分桶/文件名)。
	Artifacts []string
}

// Pusher 是推送通道抽象。
type Pusher interface {
	// Push 推送一条报告;失败返回错误。
	Push(ctx context.Context, msg *Message) (*Result, error)
}

// NewInbox returns the in-app message channel: the report is written to the
// artifact space of the subscription and read in the web console.
func NewInbox(spaces *artifact.Spaces, space string) Pusher {
	return &InboxPusher{Spaces: spaces, Space: space}
}

// NewEmail returns the email channel: the report is sent over the SMTP server of
// the mailbox account to the address of the target. password is the
// authorization code of the account, resolved by the caller (the config store
// only holds it encrypted).
func NewEmail(target *repository.Target, account *repository.EmailConfig, password string) (Pusher, error) {
	if target.Type != "email" {
		return nil, fmt.Errorf("unsupported push target type %q", target.Type)
	}
	return &EmailPusher{
		To:            target.To,
		SubjectPrefix: target.SubjectPrefix,
		Address:       account.Address,
		Smtp:          account.Smtp,
		Password:      password,
	}, nil
}

// InboxPusher is the in-app message channel.
type InboxPusher struct {
	Spaces *artifact.Spaces
	Space  string // the artifact space of the subscription; empty means nowhere to write
}

// Push renders the report as an HTML document and writes it to the artifact
// space: <bucket>/<subscription>-<timestamp>.html.
func (p *InboxPusher) Push(ctx context.Context, msg *Message) (*Result, error) {
	if p.Space == "" {
		return nil, errors.New("the subscription has no artifact space: link one in the subscription settings, or turn on the email channel")
	}
	if p.Spaces == nil {
		return nil, errors.New("artifact spaces are not ready: check the storage settings")
	}
	mgr, ok := p.Spaces.Manager(p.Space)
	if !ok {
		return nil, fmt.Errorf("artifact space %q does not exist: check the space reference of the subscription and the storage settings", p.Space)
	}
	html := render.EmailHTML(msg.Subject, msg.Body, time.Now())
	name := fmt.Sprintf("%s-%s.html", sanitize(msg.Subscription), time.Now().Format("20060102-150405"))
	bucket, err := mgr.Save(ctx, name, []byte(html))
	if err != nil {
		return nil, fmt.Errorf("write artifact %s: %w", name, err)
	}
	dsn := artifact.DSN(p.Spaces.Type(p.Space), p.Space, bucket, name)
	return &Result{Detail: "artifact written to " + dsn, Artifacts: []string{dsn}}, nil
}

// EmailPusher is the email channel.
type EmailPusher struct {
	// To is the address of the push target.
	To string
	// SubjectPrefix is the subject prefix of the push target.
	SubjectPrefix string
	// Address is the mailbox account: the sender address and, unless the SMTP
	// username is set, the login name.
	Address string
	Smtp    repository.SmtpConfig
	// Password is the authorization code of the account, already resolved.
	Password string
}

// Push sends the report as an HTML email.
func (p *EmailPusher) Push(ctx context.Context, msg *Message) (*Result, error) {
	if p.Smtp.Host == "" || p.Address == "" {
		return nil, errors.New("the email channel is not configured: set the account address and the SMTP server under Settings → Email")
	}
	if p.Password == "" {
		return nil, errors.New("the authorization code of the mailbox is not configured: enter it under Settings → Email")
	}

	port := p.Smtp.Port
	if port == 0 {
		port = repository.DefaultSMTPPort
	}
	d := mail.NewDialer(p.Smtp.Host, port, p.Smtp.LoginName(p.Address), p.Password)
	d.Timeout = 30 * time.Second
	d.SSL = sslOrDefault(p.Smtp)

	if err := d.DialAndSend(p.buildMessage(msg)); err != nil {
		return nil, fmt.Errorf("send email via %s:%d: %w", p.Smtp.Host, port, err)
	}
	return &Result{Detail: fmt.Sprintf("email→%s sent via %s:%d", p.To, p.Smtp.Host, port)}, nil
}

// sslOrDefault 返回是否使用隐式 TLS:显式 ssl 配置优先;缺省按端口判断(465 → true)。
func sslOrDefault(c repository.SmtpConfig) bool {
	if c.SSL != nil {
		return *c.SSL
	}
	port := c.Port
	if port == 0 {
		port = repository.DefaultSMTPPort
	}
	return port == repository.DefaultSMTPPort
}

// buildMessage 组装 MIME 邮件(独立出来便于单测头部编码)。
func (p *EmailPusher) buildMessage(msg *Message) *mail.Message {
	m := mail.NewMessage()
	m.SetHeader("From", p.Address)
	m.SetHeader("To", p.To)
	m.SetHeader("Subject", p.applyPrefix(msg.Subject))
	m.SetDateHeader("Date", time.Now())
	setMessageID(m, msg.MessageID, p.Address)
	if msg.ReplyTo != "" {
		m.SetHeader("Reply-To", msg.ReplyTo)
	}
	if msg.InReplyTo != "" {
		m.SetHeader("In-Reply-To", msg.InReplyTo)
	}
	if msg.References != "" {
		m.SetHeader("References", msg.References)
	}
	m.SetBody("text/html; charset=utf-8", render.EmailHTML(p.applyPrefix(msg.Subject), msg.Body, time.Now()))
	return m
}

// fallbackMsgIDDomain is used for Message-ID when the sender address has no domain part.
const fallbackMsgIDDomain = "infosentinel.local"

// runIDPrefix starts the left side of every Message-ID that encodes a run record.
const runIDPrefix = "infosentinel.run."

// MintMessageID returns the Message-ID for an outgoing mail. When the mail
// belongs to a run record (runID > 0) the record ID is encoded in it, so a
// later reply can be matched back to the mail it answers; a mail without a
// record gets a random ID that matches nothing.
func MintMessageID(runID int64, from string) string {
	domain := msgIDDomain(from)
	if runID <= 0 {
		return fmt.Sprintf("<infosentinel.%s@%s>", nonce(), domain)
	}
	return fmt.Sprintf("<%s%d.%s@%s>", runIDPrefix, runID, nonce(), domain)
}

// RunIDFromMessageID returns the run record ID encoded by MintMessageID, and
// whether the ID carries one. Any other form of Message-ID gives false.
func RunIDFromMessageID(msgID string) (int64, bool) {
	left, _, found := strings.Cut(strings.TrimPrefix(strings.TrimSpace(msgID), "<"), "@")
	if !found {
		return 0, false
	}
	if !strings.HasPrefix(left, runIDPrefix) {
		return 0, false
	}
	number, _, found := strings.Cut(strings.TrimPrefix(left, runIDPrefix), ".")
	if !found {
		return 0, false
	}
	runID, err := strconv.ParseInt(number, 10, 64)
	if err != nil || runID <= 0 {
		return 0, false
	}
	return runID, true
}

// setMessageID writes the Message-ID header. Every outgoing message carries one:
// mail providers treat a missing Message-ID as a spam signal, and it is what
// lets a later reply be matched back to the message that started the thread.
func setMessageID(m *mail.Message, id, from string) {
	if id = normalizeMsgID(id); id == "" {
		id = MintMessageID(0, from)
	}
	m.SetHeader("Message-ID", id)
}

// normalizeMsgID trims whitespace and adds the angle brackets when missing, so
// a caller may pass either form. It returns an empty string for an empty input.
func normalizeMsgID(id string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return ""
	}
	if !strings.HasPrefix(id, "<") {
		id = "<" + id
	}
	if !strings.HasSuffix(id, ">") {
		id += ">"
	}
	return id
}

// nonce returns a random hex string for the unpredictable part of a Message-ID.
func nonce() string {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		// crypto/rand never fails on the supported platforms; a time-based
		// value keeps the ID unique if it ever does.
		return strconv.FormatInt(time.Now().UnixNano(), 16)
	}
	return hex.EncodeToString(buf[:])
}

// msgIDDomain returns the domain of a sender address in lower case, or the
// fallback domain when the address has no domain part. Display-name forms
// such as "Bot <bot@example.com>" are accepted.
func msgIDDomain(from string) string {
	if addr, err := netmail.ParseAddress(strings.TrimSpace(from)); err == nil {
		from = addr.Address
	}
	_, domain, found := strings.Cut(from, "@")
	domain = strings.ToLower(strings.TrimSpace(domain))
	if !found || domain == "" {
		return fallbackMsgIDDomain
	}
	return domain
}

// applyPrefix 拼接标题前缀。
func (p *EmailPusher) applyPrefix(subject string) string {
	if p.SubjectPrefix == "" {
		return subject
	}
	return fmt.Sprintf("%s %s", p.SubjectPrefix, subject)
}

// sanitize 清理文件名中的路径分隔符等不安全字符。
func sanitize(s string) string {
	r := strings.NewReplacer("/", "_", "\\", "_", " ", "_")
	return r.Replace(s)
}
