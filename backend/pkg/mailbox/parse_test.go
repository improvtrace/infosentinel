package mailbox

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/textproto"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-imap"
	"golang.org/x/text/encoding/simplifiedchinese"
)

// testPart is one MIME part of a test message. body is already encoded.
type testPart struct {
	contentType string
	disposition string
	body        string
	encoding    string
}

// b64 encodes a UTF-8 body as base64.
func b64(s string) string {
	return base64.StdEncoding.EncodeToString([]byte(s))
}

// qp encodes a UTF-8 body as quoted-printable.
func qp(s string) string {
	var buf bytes.Buffer
	w := quotedprintable.NewWriter(&buf)
	if _, err := w.Write([]byte(s)); err != nil {
		panic(err)
	}
	if err := w.Close(); err != nil {
		panic(err)
	}
	return buf.String()
}

// gbk encodes a UTF-8 body as GBK, the charset still used by Chinese mail clients.
func gbk(t *testing.T, s string) string {
	t.Helper()
	enc := simplifiedchinese.GBK.NewEncoder()
	out, err := enc.Bytes([]byte(s))
	if err != nil {
		t.Fatalf("encode GBK: %v", err)
	}
	return string(out)
}

// buildMail assembles a raw MIME message the way a mail client would: the
// header lines given, then either a single part or a multipart body.
func buildMail(t *testing.T, header string, parts ...testPart) string {
	t.Helper()
	var buf bytes.Buffer
	buf.WriteString(header + "\r\n")
	buf.WriteString("MIME-Version: 1.0\r\n")

	if len(parts) == 1 {
		buf.WriteString("Content-Type: " + parts[0].contentType + "\r\n")
		if parts[0].encoding != "" {
			buf.WriteString("Content-Transfer-Encoding: " + parts[0].encoding + "\r\n")
		}
		buf.WriteString("\r\n" + parts[0].body)
		return buf.String()
	}

	w := multipart.NewWriter(&buf)
	if err := w.SetBoundary("boundary-42"); err != nil {
		t.Fatalf("set boundary: %v", err)
	}
	buf.WriteString("Content-Type: multipart/alternative; boundary=\"boundary-42\"\r\n\r\n")
	for _, p := range parts {
		h := textproto.MIMEHeader{}
		h.Set("Content-Type", p.contentType)
		if p.encoding != "" {
			h.Set("Content-Transfer-Encoding", p.encoding)
		}
		if p.disposition != "" {
			h.Set("Content-Disposition", p.disposition)
		}
		pw, err := w.CreatePart(h)
		if err != nil {
			t.Fatalf("create part: %v", err)
		}
		if _, err := pw.Write([]byte(p.body)); err != nil {
			t.Fatalf("write part: %v", err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close multipart: %v", err)
	}
	return buf.String()
}

// replyHeader is the header of a typical reply, as Gmail sends it.
func replyHeader() string {
	return strings.Join([]string{
		"From: " + mime.QEncoding.Encode("UTF-8", "张三") + " <Me@Example.com>",
		"To: bot@qq.com",
		"Subject: Re: [InfoSentinel] " + mime.QEncoding.Encode("UTF-8", "今日看点"),
		"Date: Mon, 29 Dec 2026 10:00:00 +0800",
		"Message-ID: <CAM123@mail.gmail.com>",
		"In-Reply-To: <infosentinel.run.42.ab12@qq.com>",
		"References: <root@qq.com> <infosentinel.run.42.ab12@qq.com>",
	}, "\r\n")
}

func TestParseAlternativeReply(t *testing.T) {
	plain := "第二条那个事情再深入调研一下\n" +
		"\n" +
		"在 2026年12月29日，InfoSentinel <bot@qq.com> 写道：\n" +
		">\n" +
		"> [InfoSentinel] 今日看点\n" +
		"> 1. 甲公司发布新模型\n" +
		"> 2. 乙公司完成融资\n"
	html := "<div>第二条那个事情再深入调研一下</div>" +
		"<blockquote>今日看点<br>1. 甲公司发布新模型<br>2. 乙公司完成融资</blockquote>"
	raw := buildMail(t, replyHeader(),
		testPart{contentType: "text/plain; charset=\"UTF-8\"", encoding: "base64", body: b64(plain)},
		testPart{contentType: "text/html; charset=\"UTF-8\"", encoding: "quoted-printable", body: qp(html)},
	)

	msg, err := Parse(strings.NewReader(raw))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if got, want := msg.From, "me@example.com"; got != want {
		t.Errorf("From = %q, want %q", got, want)
	}
	if got, want := msg.Subject, "Re: [InfoSentinel] 今日看点"; got != want {
		t.Errorf("Subject = %q, want %q", got, want)
	}
	if got, want := msg.ID, "<CAM123@mail.gmail.com>"; got != want {
		t.Errorf("ID = %q, want %q", got, want)
	}
	if got, want := msg.InReplyTo, "<infosentinel.run.42.ab12@qq.com>"; got != want {
		t.Errorf("InReplyTo = %q, want %q", got, want)
	}
	wantRefs := []string{"<root@qq.com>", "<infosentinel.run.42.ab12@qq.com>"}
	if fmt.Sprint(msg.References) != fmt.Sprint(wantRefs) {
		t.Errorf("References = %q, want %q", msg.References, wantRefs)
	}
	if want := time.Date(2026, 12, 29, 2, 0, 0, 0, time.UTC); !msg.SentAt.Equal(want) {
		t.Errorf("SentAt = %v, want %v", msg.SentAt, want)
	}
	// The text/plain part wins over the HTML alternative.
	if got, want := msg.Text, "第二条那个事情再深入调研一下"; got != want {
		t.Errorf("Text = %q, want %q", got, want)
	}
	if got, want := msg.Quoted, "[InfoSentinel] 今日看点\n1. 甲公司发布新模型\n2. 乙公司完成融资"; got != want {
		t.Errorf("Quoted = %q, want %q", got, want)
	}
	if msg.UID != 0 {
		t.Errorf("Parse should not set the UID, got %d", msg.UID)
	}
}

func TestParseGBKPlain(t *testing.T) {
	raw := buildMail(t,
		"From: me@163.com\r\nSubject: =?GBK?B?xO6w2w==?=\r\nMessage-ID: <abc@163.com>",
		testPart{
			contentType: "text/plain; charset=\"gbk\"",
			body:        gbk(t, "请深入调研第一条\r\n\r\n------------------ 原始邮件 ------------------\r\n发件人: bot <bot@qq.com>\r\n> 今日看点"),
		},
	)
	msg, err := Parse(strings.NewReader(raw))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if got, want := msg.Text, "请深入调研第一条"; got != want {
		t.Errorf("Text = %q, want %q", got, want)
	}
	if !strings.Contains(msg.Quoted, "今日看点") {
		t.Errorf("Quoted = %q, want it to contain the quoted original", msg.Quoted)
	}
	if got, want := msg.From, "me@163.com"; got != want {
		t.Errorf("From = %q, want %q", got, want)
	}
}

func TestParseHTMLOnly(t *testing.T) {
	html := "<div>再展开讲讲第二条<br></div>" +
		"<div>在 2026年12月29日，bot 写道：</div>" +
		"<blockquote class=\"gmail_quote\"><div>今日看点<br>2. 乙公司完成融资</div></blockquote>" +
		"<div>-- 张三</div>"
	raw := buildMail(t,
		"From: Me@Example.com\r\nSubject: Re: hi\r\nMessage-ID: <x@y>",
		testPart{contentType: "text/html; charset=\"UTF-8\"", encoding: "base64", body: b64(html)},
	)
	msg, err := Parse(strings.NewReader(raw))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if got, want := msg.Text, "再展开讲讲第二条"; got != want {
		t.Errorf("Text = %q, want %q", got, want)
	}
	if !strings.Contains(msg.Quoted, "乙公司完成融资") {
		t.Errorf("Quoted = %q, want it to contain the blockquote", msg.Quoted)
	}
	if strings.Contains(msg.Quoted, "张三") || strings.Contains(msg.Text, "张三") {
		t.Errorf("content after the signature line should be dropped: Text=%q Quoted=%q", msg.Text, msg.Quoted)
	}
	if strings.Contains(msg.Quoted, "写道") {
		t.Errorf("the separator line should be dropped: Quoted=%q", msg.Quoted)
	}
}

func TestParseSkipsAttachments(t *testing.T) {
	raw := buildMail(t,
		"From: me@example.com\r\nSubject: Re: hi\r\nMessage-ID: <x@y>",
		testPart{
			contentType: "text/plain; charset=\"UTF-8\"",
			disposition: "attachment; filename=\"notes.txt\"",
			body:        "this is an attachment, not the reply",
		},
		testPart{contentType: "text/plain; charset=\"UTF-8\"", body: "这是回信正文"},
	)
	msg, err := Parse(strings.NewReader(raw))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if got, want := msg.Text, "这是回信正文"; got != want {
		t.Errorf("Text = %q, want %q", got, want)
	}
}

func TestParseMalformedIDs(t *testing.T) {
	raw := buildMail(t,
		strings.Join([]string{
			"From: nobody",
			"Message-ID: not-an-id",
			"In-Reply-To: see <a@b.com> for context",
			"References: junk <r1@b.com> junk <r2@b.com>",
		}, "\r\n"),
		testPart{contentType: "text/plain", body: "hi"},
	)
	msg, err := Parse(strings.NewReader(raw))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if msg.ID != "" {
		t.Errorf("ID = %q, want empty for a malformed Message-ID", msg.ID)
	}
	if got, want := msg.InReplyTo, "<a@b.com>"; got != want {
		t.Errorf("InReplyTo = %q, want the token picked from the malformed field %q", got, want)
	}
	wantRefs := []string{"<r1@b.com>", "<r2@b.com>"}
	if fmt.Sprint(msg.References) != fmt.Sprint(wantRefs) {
		t.Errorf("References = %q, want %q", msg.References, wantRefs)
	}
	if msg.From != "" {
		t.Errorf("From = %q, want empty for an unparsable address", msg.From)
	}
}

func TestParseRejectsNonMail(t *testing.T) {
	if _, err := Parse(strings.NewReader("this is not a mail message")); err == nil {
		t.Error("Parse should fail on input without mail headers")
	}
}

func TestParseFetched(t *testing.T) {
	// The fetch response keys the body by the section as the server names it.
	section := &imap.BodySectionName{Peek: true}
	key, err := imap.ParseBodySectionName("BODY[]")
	if err != nil {
		t.Fatalf("parse section name: %v", err)
	}
	rawMail := buildMail(t,
		"From: me@example.com\r\nSubject: Re: hi\r\nMessage-ID: <x@y>",
		testPart{contentType: "text/plain", body: "hi"},
	)

	t.Run("parses the body and sets the uid", func(t *testing.T) {
		raw := &imap.Message{Uid: 7, Body: map[*imap.BodySectionName]imap.Literal{
			key: bytes.NewReader([]byte(rawMail)),
		}}
		msg := parseFetched(raw, section)
		if msg.UID != 7 || msg.From != "me@example.com" || msg.Text != "hi" {
			t.Errorf("parseFetched = %+v", msg)
		}
	})

	t.Run("missing body keeps the uid", func(t *testing.T) {
		msg := parseFetched(&imap.Message{Uid: 9}, section)
		if msg.UID != 9 || msg.Text != "" {
			t.Errorf("parseFetched = %+v, want the uid only", msg)
		}
	})

	t.Run("unparsable body keeps the uid", func(t *testing.T) {
		raw := &imap.Message{Uid: 11, Body: map[*imap.BodySectionName]imap.Literal{
			key: bytes.NewReader([]byte("garbage")),
		}}
		msg := parseFetched(raw, section)
		if msg.UID != 11 || msg.From != "" {
			t.Errorf("parseFetched = %+v, want the uid only", msg)
		}
	})
}

func TestSplitQuoted(t *testing.T) {
	cases := []struct {
		name    string
		text    string
		wantNew string
		wantOld string
	}{
		{
			name:    "no quote at all",
			text:    "请深入调研第二条\n谢谢",
			wantNew: "请深入调研第二条\n谢谢",
			wantOld: "",
		},
		{
			name:    "gmail chinese separator with angle quoted lines",
			text:    "请深入调研第二条\n\n在 2026年12月29日，bot <bot@qq.com> 写道：\n>> 今日看点\n> 2. 乙公司\n",
			wantNew: "请深入调研第二条",
			wantOld: "今日看点\n2. 乙公司",
		},
		{
			name:    "qq mail original message banner",
			text:    "再展开讲讲第一条\n\n\n------------------ 原始邮件 ------------------\n发件人: bot\n今日看点\n1. 甲公司",
			wantNew: "再展开讲讲第一条",
			wantOld: "今日看点\n1. 甲公司",
		},
		{
			name:    "outlook english banner with the headers of the quoted message",
			text:    "what about item 2?\n-----Original Message-----\nFrom: bot\nSent: Monday\nSubject: digest\nthe original body",
			wantNew: "what about item 2?",
			wantOld: "the original body",
		},
		{
			name:    "outlook header block instead of a banner",
			text:    "深入看看第一条\n______________________________\nFrom: bot <bot@qq.com>\nSent: Monday, December 28, 2026 8:00:00 AM\nTo: me\nSubject: digest\n今日看点",
			wantNew: "深入看看第一条",
			wantOld: "今日看点",
		},
		{
			name:    "outlook headers collapsed on one line by an html layout",
			text:    "深入看看第一条\n发件人: bot\t发送时间: 2026年12月28日\t收件人: me\n今日看点",
			wantNew: "深入看看第一条",
			wantOld: "今日看点",
		},
		{
			name:    "gmail english wrote line",
			text:    "dig into the second item\nOn Mon, Dec 28, 2026 at 8:00 AM InfoSentinel <bot@qq.com> wrote:\n> digest\n> item two",
			wantNew: "dig into the second item",
			wantOld: "digest\nitem two",
		},
		{
			name:    "signature is dropped",
			text:    "看看第三条\n-- \n张三\n> digest",
			wantNew: "看看第三条",
			wantOld: "",
		},
		{
			name:    "crlf line endings",
			text:    "看看第三条\r\n\r\n> digest\r\n> line",
			wantNew: "看看第三条",
			wantOld: "digest\nline",
		},
		{
			name:    "paragraphs of the new text are kept",
			text:    "第一段\n\n第二段\n> digest",
			wantNew: "第一段\n\n第二段",
			wantOld: "digest",
		},
		{
			name:    "html blockquote markers open and close",
			text:    "再展开讲讲\n" + quoteStart + "\n乙公司完成融资\n" + quoteEnd + "\n以上，谢谢",
			wantNew: "再展开讲讲\n以上，谢谢",
			wantOld: "乙公司完成融资",
		},
		{
			name:    "inline reply inside the quote leaves the new text empty",
			text:    "> 第一条：这里说的新模型是什么？\n> 第二条",
			wantNew: "",
			wantOld: "第一条：这里说的新模型是什么？\n第二条",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotNew, gotOld := SplitQuoted(tc.text)
			if gotNew != tc.wantNew {
				t.Errorf("new text = %q, want %q", gotNew, tc.wantNew)
			}
			if gotOld != tc.wantOld {
				t.Errorf("quoted = %q, want %q", gotOld, tc.wantOld)
			}
		})
	}
}

func TestImplicitTLS(t *testing.T) {
	cases := []struct {
		name string
		ssl  *bool
		port int
		want bool
	}{
		{"default port implies tls", nil, DefaultPort, true},
		{"143 means starttls", nil, 143, false},
		{"explicit ssl wins over the port", boolPtr(true), 143, true},
		{"explicit plain wins over the default port", boolPtr(false), DefaultPort, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := implicitTLS(tc.ssl, tc.port); got != tc.want {
				t.Errorf("implicitTLS(%v, %d) = %v, want %v", tc.ssl, tc.port, got, tc.want)
			}
		})
	}
}

func TestMarkQuoteBlocks(t *testing.T) {
	html := `<div>hi</div><blockquote class="gmail_quote" style="border:0">a<br>b</blockquote><div>bye</div>`
	want := "<div>hi</div>\n" + quoteStart + "\na<br>b\n" + quoteEnd + "\n<div>bye</div>"
	got := markQuoteBlocks(html)
	if got != want {
		t.Errorf("markQuoteBlocks = %q, want %q", got, want)
	}
	if strings.Contains(got, "blockquote") {
		t.Errorf("blockquote tags should be gone: %q", got)
	}
}

func TestBodiesReadError(t *testing.T) {
	// A part whose body cannot be read yields an empty string rather than failing the message.
	if got := readBody(errReader{}); got != "" {
		t.Errorf("readBody on a failing reader = %q, want empty", got)
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("boom") }

func boolPtr(b bool) *bool { return &b }
