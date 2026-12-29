package mailbox

import (
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"

	_ "github.com/emersion/go-message/charset" // decodes GBK and the other charsets mail clients use
	"github.com/emersion/go-message/mail"

	"github.com/tomasgdl/infosentinel/backend/pkg/htmltext"
)

// Caps on what is kept of a message: the research prompt carries both, so
// neither may grow without bound.
const (
	maxTextChars   = 8000
	maxQuotedChars = 2000
)

// Parse reads a raw MIME message into a Message: decoded headers, and the text
// the sender wrote split from the quoted earlier message. The UID is not set.
// A text/plain part is preferred; a message that only has text/html is
// converted to text.
func Parse(r io.Reader) (*Message, error) {
	mr, err := mail.CreateReader(r)
	if err != nil {
		return nil, fmt.Errorf("read mail: %w", err)
	}
	h := &mr.Header

	msg := &Message{
		ID:         bracket(msgID(h)),
		InReplyTo:  firstMsgID(msgIDs(h, "In-Reply-To")),
		References: msgIDs(h, "References"),
		From:       senderAddress(h),
		Subject:    subject(h),
	}
	if sentAt, err := h.Date(); err == nil {
		msg.SentAt = sentAt
	}

	plain, htmlBody, err := bodies(mr)
	if err != nil {
		return nil, err
	}
	switch {
	case plain != "":
		msg.Text, msg.Quoted = SplitQuoted(plain)
	case htmlBody != "":
		msg.Text, msg.Quoted = SplitQuoted(htmltext.Text(markQuoteBlocks(htmlBody)))
	}
	msg.Text = htmltext.Truncate(msg.Text, maxTextChars)
	msg.Quoted = htmltext.Truncate(msg.Quoted, maxQuotedChars)
	return msg, nil
}

// msgIDTokenRe picks the angle-bracketed msg-ids out of a raw header value.
var msgIDTokenRe = regexp.MustCompile(`<[^<>\s]+>`)

// msgID reads the Message-ID header. A missing or malformed field gives an
// empty string.
func msgID(h *mail.Header) string {
	id, err := h.MessageID()
	if err != nil {
		return firstMsgID(msgIDTokenRe.FindAllString(h.Get("Message-Id"), -1))
	}
	return id
}

// msgIDs reads a list of Message-IDs from a header such as References. A
// malformed field falls back to picking the angle-bracketed tokens out of it.
func msgIDs(h *mail.Header, key string) []string {
	ids, err := h.MsgIDList(key)
	if err != nil {
		return msgIDTokenRe.FindAllString(h.Get(key), -1)
	}
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		out = append(out, bracket(id))
	}
	return out
}

// firstMsgID returns the first id of a list, or an empty string.
func firstMsgID(ids []string) string {
	if len(ids) == 0 {
		return ""
	}
	return ids[0]
}

// bracket wraps a msg-id in angle brackets; an empty input stays empty.
func bracket(id string) string {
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

// senderAddress returns the bare lower-case address of the first From entry;
// a missing or unparsable field gives an empty string.
func senderAddress(h *mail.Header) string {
	addrs, err := h.AddressList("From")
	if err != nil || len(addrs) == 0 || addrs[0] == nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(addrs[0].Address))
}

// subject decodes the Subject header. A malformed encoding falls back to the
// raw value, which is still better than nothing.
func subject(h *mail.Header) string {
	decoded, err := h.Subject()
	if err == nil {
		return decoded
	}
	return h.Get("Subject")
}

// bodies reads the first text/plain and the first text/html part of the
// message. Attachments and forwarded messages are skipped.
func bodies(mr *mail.Reader) (plain, htmlBody string, err error) {
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			return plain, htmlBody, nil
		}
		if err != nil {
			return "", "", fmt.Errorf("read part: %w", err)
		}
		inline, ok := part.Header.(*mail.InlineHeader)
		if !ok {
			continue
		}
		mediaType, _, err := inline.Header.ContentType()
		if err != nil {
			continue
		}
		switch mediaType {
		case "text/plain":
			if plain == "" {
				plain = readBody(part.Body)
			}
		case "text/html":
			if htmlBody == "" {
				htmlBody = readBody(part.Body)
			}
		}
	}
}

// readBody reads a part into a UTF-8 string. A part whose charset is unknown
// yields an empty string: the library refuses to decode it, and guessing
// would only produce mojibake.
func readBody(r io.Reader) string {
	b, err := io.ReadAll(r)
	if err != nil {
		return ""
	}
	return string(b)
}

// quoteStart and quoteEnd mark the boundaries of a quoted block in HTML mail,
// which has no line prefix for quoted text. They are private-use characters
// that do not occur in real content and survive the HTML → text conversion.
const (
	quoteStart = "\uE000"
	quoteEnd   = "\uE001"
)

var (
	blockquoteOpenRe  = regexp.MustCompile(`(?i)<blockquote\b[^>]*>`)
	blockquoteCloseRe = regexp.MustCompile(`(?i)</blockquote\s*>`)
)

// markQuoteBlocks replaces the blockquote tags of an HTML reply with markers,
// so the quoted block can be told apart after the conversion to text.
func markQuoteBlocks(s string) string {
	s = blockquoteOpenRe.ReplaceAllString(s, "\n"+quoteStart+"\n")
	return blockquoteCloseRe.ReplaceAllString(s, "\n"+quoteEnd+"\n")
}

// separatorRes match the whole line a mail client puts in front of the message
// it quotes: the "original message" banner of QQ Mail, NetEase, Outlook and
// Foxmail, and the "wrote:" line of Gmail and Apple Mail.
var separatorRes = []*regexp.Regexp{
	regexp.MustCompile(`^-{2,}\s*(原始邮件|原邮件|Original Message|Original Appointment|Forwarded Message|转发邮件)\s*-*\s*$`),
	regexp.MustCompile(`^在.{2,120}写道[:：]?$`),
	regexp.MustCompile(`^On .{5,200} wrote:\s*$`),
}

// Outlook lists the headers of the quoted message instead of drawing a banner:
// a From line together with a Sent line marks the start of the quote. The two
// may sit on one line when the HTML layout turned them into a table row.
var (
	quotedFromLineRe   = regexp.MustCompile(`^(From|发件人|寄件人)\s*[:：]`)
	quotedDateTokenRe  = regexp.MustCompile(`(?i)(Sent|发送时间|Date)\s*[:：]`)
	quotedHeaderLineRe = regexp.MustCompile(`(?i)^(From|发件人|寄件人|Sent|发送时间|To|收件人|Cc|抄送|Subject|主题|Date|日期)\s*[:：]`)
	// quotedHeaderWindow is how many lines below the From line the Sent line may be.
	quotedHeaderWindow = 3
	// ruleLineRe matches the line of underscores Outlook draws above the quoted headers.
	ruleLineRe = regexp.MustCompile(`^[_=]{5,}$`)
)

// signatureRe matches the line that starts a signature: the "-- " separator of
// plain text, and the "-- Name" form that survives the HTML → text conversion.
var signatureRe = regexp.MustCompile(`^--( |$)`)

// markerReplacer strips the blockquote markers from a line.
var markerReplacer = strings.NewReplacer(quoteStart, "", quoteEnd, "")

// SplitQuoted separates what the sender wrote from the earlier message that
// was quoted back. Quoted text is what starts with ">" or follows a separator
// line, and it runs to the end of the message; a blockquote of HTML mail ends
// again at its closing marker. Separator lines, the headers of the quoted
// message and a signature are dropped from both sides.
func SplitQuoted(text string) (fresh, quoted string) {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	var body, quote []string
	latched := false // text quoting, which runs to the end of the message
	depth := 0       // blockquote markers, which close again
	inHeader := false

	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if signatureRe.MatchString(trimmed) {
			break
		}
		if ruleLineRe.MatchString(trimmed) {
			continue
		}
		if strings.Contains(trimmed, quoteEnd) {
			depth--
		}
		if strings.Contains(trimmed, quoteStart) {
			depth++
		}
		if depth < 0 {
			depth = 0
		}
		stripped := markerReplacer.Replace(trimmed)
		if stripped == "" {
			// A marker line is layout only. Other blank lines keep the paragraphs of the sender's text apart.
			if trimmed != stripped || latched || depth > 0 || len(body) == 0 {
				continue
			}
			body = append(body, "")
			continue
		}
		if latched || depth > 0 {
			// The lines right after a separator list the headers of the quoted message.
			if inHeader && quotedHeaderLineRe.MatchString(stripped) {
				continue
			}
			inHeader = false
			quote = append(quote, strings.TrimLeft(stripped, "> "))
			continue
		}
		if isSeparator(lines, i) {
			latched, inHeader = true, true
			continue
		}
		if strings.HasPrefix(stripped, ">") {
			latched = true
			quote = append(quote, strings.TrimLeft(stripped, "> "))
			continue
		}
		body = append(body, stripped)
	}
	return joinLines(body), joinLines(quote)
}

// isSeparator reports whether lines[i] starts the quoted message.
func isSeparator(lines []string, i int) bool {
	line := strings.TrimSpace(lines[i])
	for _, re := range separatorRes {
		if re.MatchString(line) {
			return true
		}
	}
	if !quotedFromLineRe.MatchString(line) {
		return false
	}
	if quotedDateTokenRe.MatchString(line) {
		return true
	}
	for _, follow := range lines[i+1 : min(i+1+quotedHeaderWindow, len(lines))] {
		if quotedDateTokenRe.MatchString(strings.TrimSpace(follow)) {
			return true
		}
	}
	return false
}

// joinLines trims the lines and collapses runs of blank ones.
func joinLines(lines []string) string {
	for i := range lines {
		lines[i] = strings.TrimSpace(lines[i])
	}
	text := strings.Join(lines, "\n")
	for strings.Contains(text, "\n\n\n") {
		text = strings.ReplaceAll(text, "\n\n\n", "\n\n")
	}
	return strings.TrimSpace(text)
}
