// reply.go runs the reply-driven research job: an email reply is matched to the
// report it answers, researched in depth, and answered in the same thread. The
// guard and the run record follow RecordedJob, so the job shows up in the run
// history of the subscription and blocks a config reload while it runs.
package runner

import (
	"context"
	"errors"
	"fmt"
	"html"
	"regexp"
	"strings"

	"github.com/tomasgdl/infosentinel/backend/internal/agent"
	"github.com/tomasgdl/infosentinel/backend/internal/pusher"
	"github.com/tomasgdl/infosentinel/backend/internal/repository"
	"github.com/tomasgdl/infosentinel/backend/pkg/htmltext"
	"github.com/tomasgdl/infosentinel/backend/pkg/mailbox"
	"github.com/tomasgdl/infosentinel/backend/pkg/render"
)

// replySender delivers the answer to a reply: to the reply sender, archived in
// the given artifact space.
type replySender func(ctx context.Context, to, space string, msg *pusher.Message) (*pusher.Result, error)

// quotedPreviewChars caps the quoted fragment repeated in the answer.
const quotedPreviewChars = 1000

// ReplyJob returns the function that researches a reply and answers it. A reply
// that does not answer one of the mails this service sent is dropped with a log
// line and no run record; everything after that is recorded like a subscription
// run, under the subscription of the report that was replied to.
func (r *Runner) ReplyJob(msg mailbox.Message, runs repository.RunRepository) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		orig, ok := r.correlate(ctx, msg, runs)
		if !ok {
			return nil
		}
		return r.withSlot([]string{replySlotKey(msg)}, func() error {
			return r.recorded(ctx, orig.Subscription, repository.RunTriggerReply, runs, func(ctx context.Context, runID int64) (*agent.Digest, []string, error) {
				return r.answerReply(ctx, msg, orig, runID)
			})
		})
	}
}

// replySlotKey is the concurrency key of a reply job: one job per reply, so a
// message delivered twice never runs twice at the same time.
func replySlotKey(msg mailbox.Message) string {
	if msg.ID != "" {
		return "reply " + msg.ID
	}
	return fmt.Sprintf("reply uid=%d", msg.UID)
}

// correlate finds the run record of the mail the reply answers. It reports
// false, with a log line, when there is nothing to research: the reply carries
// none of this service's Message-IDs, the record is gone, or the original run
// produced no report.
func (r *Runner) correlate(ctx context.Context, msg mailbox.Message, runs repository.RunRepository) (*repository.RunRecord, bool) {
	if runs == nil {
		r.log.Warnw("reply ignored, no run repository", "from", msg.From)
		return nil, false
	}
	runID, ok := pusher.RunIDFromMessageID(msg.InReplyTo)
	if !ok {
		r.log.Infow("reply ignored, it answers no pushed report",
			"from", msg.From, "subject", msg.Subject)
		return nil, false
	}
	rec, err := runs.GetRun(ctx, runID)
	switch {
	case errors.Is(err, repository.ErrNotFound):
		r.log.Warnw("reply ignored, the answered run record is gone", "from", msg.From, "run", runID)
		return nil, false
	case err != nil:
		r.log.Warnw("reply ignored, reading the run record failed", "run", runID, "error", err)
		return nil, false
	case rec.Status != repository.RunStatusSuccess:
		r.log.Warnw("reply ignored, the answered run produced no report",
			"from", msg.From, "run", runID, "status", rec.Status)
		return nil, false
	}
	return &rec, true
}

// answerReply researches the question of the reply and sends the report back
// into the thread. It returns what was sent, for the run record.
func (r *Runner) answerReply(ctx context.Context, msg mailbox.Message, orig *repository.RunRecord, runID int64) (*agent.Digest, []string, error) {
	if !r.cfg.Email.Enabled {
		return nil, nil, errors.New("reply research needs the email channel to be on")
	}
	apiKey, err := r.secrets.LLMAPIKey(ctx)
	if err != nil {
		return nil, nil, err
	}
	// The authorization code is resolved before the research starts: a missing
	// one must fail at once, not after minutes of work.
	emailPassword, err := r.secrets.EmailPassword(ctx, "", true)
	if err != nil {
		return nil, nil, fmt.Errorf("resolve mailbox authorization code: %w", err)
	}
	// Built per job like a subscription run, so the circuit breaker starts fresh.
	searchChain, err := BuildSearchChain(ctx, SearchDeps{Cfg: r.cfg, Secrets: r.secrets, Log: r.log})
	if err != nil {
		return nil, nil, err
	}

	digest, err := agent.Research(ctx, r.cfg, agent.ResearchOptions{
		APIKey:   apiKey,
		Provider: searchChain,
		Request: agent.ResearchRequest{
			Question:      msg.Text,
			Quoted:        msg.Quoted,
			ReportSubject: orig.Subject,
			ReportBody:    orig.Body,
		},
		Log: r.log,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("research failed: %w", err)
	}
	r.log.Infow("reply research completed",
		"subscription", orig.Subscription, "run", runID, "subject", digest.Subject)

	body := replyBody(msg, orig, digest.Body)
	answer := &pusher.Message{
		Subscription: orig.Subscription,
		Subject:      replySubject(msg.Subject),
		Body:         body,
		MessageID:    pusher.MintMessageID(runID, r.cfg.Email.Address),
		InReplyTo:    msg.ID,
		References:   threadReferences(msg),
	}
	res, err := r.deliverReply(ctx, msg.From, r.replySpace(orig.Subscription), emailPassword, answer)
	if err != nil {
		return nil, nil, fmt.Errorf("send reply: %w", err)
	}
	r.log.Infow("reply answered",
		"subscription", orig.Subscription, "run", runID, "to", msg.From, "detail", res.Detail)
	return &agent.Digest{Subject: digest.Subject, Body: body}, res.Artifacts, nil
}

// deliverReply sends the answer with the test seam when one is set, otherwise
// through the built-in sender.
func (r *Runner) deliverReply(ctx context.Context, to, space, emailPassword string, msg *pusher.Message) (*pusher.Result, error) {
	if r.sendReply != nil {
		return r.sendReply(ctx, to, space, msg)
	}
	return r.defaultSendReply(ctx, to, space, emailPassword, msg)
}

// defaultSendReply sends the answer through the built-in sender and archives a
// copy in the given space when there is one; a failed archive does not undo the
// sent reply, its reason is appended to the detail. The reply goes to the sender
// only and carries no title prefix: the subject is the one of the thread.
func (r *Runner) defaultSendReply(ctx context.Context, to, space, emailPassword string, msg *pusher.Message) (*pusher.Result, error) {
	target := &repository.Target{Name: "reply", Type: "email", To: to}
	p, err := pusher.NewEmail(target, &r.cfg.Email, emailPassword)
	if err != nil {
		return nil, err
	}
	res, err := p.Push(ctx, msg)
	if err != nil || space == "" {
		return res, err
	}
	archive, err := pusher.NewInbox(r.spaces, space).Push(ctx, msg)
	if err != nil {
		res.Detail += fmt.Sprintf(" (archive failed: %v)", err)
		return res, nil
	}
	res.Artifacts = append(res.Artifacts, archive.Artifacts...)
	res.Detail += "; " + archive.Detail
	return res, nil
}

// replySpace returns the artifact space of a subscription; empty when the
// subscription has none or no longer exists.
func (r *Runner) replySpace(subscription string) string {
	if sub := r.cfg.SubscriptionByName(subscription); sub != nil {
		return sub.Space
	}
	return ""
}

// replyTo returns the address replies to a report should be sent to; empty
// means the sender address. It is only set while reply research is on.
func (r *Runner) replyTo() string {
	if r.cfg.Email.Reply.Enabled {
		return r.cfg.Email.Reply.ReplyTo
	}
	return ""
}

// threadReferences lists the thread before the answer: what the reply cited,
// then the reply itself. RFC 5322 puts the parent's References first and its
// Message-ID last.
func threadReferences(msg mailbox.Message) string {
	refs := make([]string, 0, len(msg.References)+1)
	refs = append(refs, msg.References...)
	if msg.ID != "" {
		refs = append(refs, msg.ID)
	}
	return strings.Join(refs, " ")
}

// replyPrefixRe matches the reply markers mail clients put in front of a subject.
var replyPrefixRe = regexp.MustCompile(`^\s*((?i:re|回复|答复)\s*[:：]\s*)+`)

// replySubject builds the subject of an answer: the subject of the thread with
// a single "Re:", whatever the client wrote in the reply.
func replySubject(subject string) string {
	base := strings.TrimSpace(replyPrefixRe.ReplaceAllString(strings.TrimSpace(subject), ""))
	if base == "" {
		base = "InfoSentinel"
	}
	return "Re: " + base
}

// replyBody puts the question in front of the report, so the mail, the archive
// and the run record all show what was asked. The result is an HTML fragment.
func replyBody(msg mailbox.Message, orig *repository.RunRecord, report string) string {
	question := strings.TrimSpace(msg.Text)
	quoted := strings.TrimSpace(msg.Quoted)

	var b strings.Builder
	b.WriteString(`<section class="reply-context">`)
	if question != "" {
		fmt.Fprintf(&b, "<h2>你的问题</h2><blockquote>%s</blockquote>", escapeLines(question))
	}
	if quoted != "" {
		fmt.Fprintf(&b, "<h2>你引用的内容</h2><blockquote>%s</blockquote>",
			escapeLines(htmltext.Truncate(quoted, quotedPreviewChars)))
	}
	if question == "" && quoted == "" {
		b.WriteString("<blockquote>你在回信中没有写明具体问题,以下是对整份报告的进一步调研。</blockquote>")
	}
	fmt.Fprintf(&b, "<p>针对报告《%s》</p>", html.EscapeString(orig.Subject))
	b.WriteString("</section>\n")
	b.WriteString(render.Fragment(report))
	return b.String()
}

// escapeLines escapes text for HTML and keeps its line breaks.
func escapeLines(text string) string {
	return strings.ReplaceAll(html.EscapeString(text), "\n", "<br>")
}
