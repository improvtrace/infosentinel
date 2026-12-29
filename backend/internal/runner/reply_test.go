package runner

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tomasgdl/infosentinel/backend/internal/artifact"
	"github.com/tomasgdl/infosentinel/backend/internal/config"
	"github.com/tomasgdl/infosentinel/backend/internal/pusher"
	"github.com/tomasgdl/infosentinel/backend/internal/repository"
	"github.com/tomasgdl/infosentinel/backend/pkg/mailbox"
)

// researchBody is the HTML fragment the model stub returns as the report body,
// and researchReport is the whole answer: a title line, then the body.
const researchBody = "<section><h2>背景</h2><p>乙公司完成 2 亿元融资。</p></section>"

const researchReport = "乙公司融资的来龙去脉\n" + researchBody

// researchBackend is a stub that serves both the model and the search service.
// With fail set, every request answers 500.
type researchBackend struct {
	base string
	fail bool
	// requests counts the requests that arrived.
	requests atomic.Int64
	// onRequest, when set, runs at the start of every request.
	onRequest func()
}

// newResearchBackend starts the stub and closes it with the test.
func newResearchBackend(t *testing.T, fail bool) *researchBackend {
	t.Helper()
	b := &researchBackend{fail: fail}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b.requests.Add(1)
		if b.onRequest != nil {
			b.onRequest()
		}
		if fail {
			http.Error(w, "upstream unavailable", http.StatusInternalServerError)
			return
		}
		var body string
		switch r.URL.Path {
		case "/chat/completions":
			content, err := json.Marshal(researchReport)
			if err != nil {
				t.Errorf("encode the report: %v", err)
			}
			body = `{"id":"chatcmpl-1","object":"chat.completion","created":1700000000,"model":"m",` +
				`"choices":[{"index":0,"message":{"role":"assistant","content":` + string(content) + `},"finish_reason":"stop"}],` +
				`"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4}}`
		case "/v1/tools/search":
			body = `{"results":[{"title":"t","url":"https://a.com/x"}]}`
		default:
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if _, err := io.WriteString(w, body); err != nil {
			t.Errorf("write response %s: %v", r.URL.Path, err)
		}
	}))
	t.Cleanup(srv.Close)
	b.base = srv.URL
	return b
}

// fakeRuns is an in-memory RunRepository.
type fakeRuns struct {
	mu      sync.Mutex
	next    int64
	records map[int64]repository.RunRecord
}

// newFakeRunsWith returns a repository holding the given records.
func newFakeRunsWith(recs ...repository.RunRecord) *fakeRuns {
	runs := &fakeRuns{records: make(map[int64]repository.RunRecord, len(recs))}
	for _, rec := range recs {
		runs.records[rec.ID] = rec
	}
	return runs
}

func (f *fakeRuns) StartRun(_ context.Context, subscription, trigger string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.next++
	f.records[f.next] = repository.RunRecord{
		ID:           f.next,
		Subscription: subscription,
		Trigger:      trigger,
		Status:       repository.RunStatusRunning,
		StartedAt:    time.Now(),
	}
	return f.next, nil
}

func (f *fakeRuns) FinishRun(_ context.Context, id int64, result repository.RunResult) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	rec, ok := f.records[id]
	if !ok {
		return nil
	}
	rec.FinishedAt = time.Now()
	rec.Duration = result.Duration
	if result.Err != nil {
		rec.Status = repository.RunStatusFailed
		rec.Error = result.Err.Error()
	} else {
		rec.Status = repository.RunStatusSuccess
		rec.Subject, rec.Body, rec.Artifacts = result.Subject, result.Body, result.Artifacts
	}
	f.records[id] = rec
	return nil
}

func (f *fakeRuns) FailStaleRuns(_ context.Context, reason string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for id, rec := range f.records {
		if rec.Status == repository.RunStatusRunning {
			rec.Status, rec.Error = repository.RunStatusFailed, reason
			f.records[id] = rec
			n++
		}
	}
	return n, nil
}

func (f *fakeRuns) ListRuns(_ context.Context, subscription string, _ int) ([]repository.RunRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]repository.RunRecord, 0, len(f.records))
	for _, rec := range f.records {
		if subscription == "" || rec.Subscription == subscription {
			out = append(out, rec)
		}
	}
	return out, nil
}

func (f *fakeRuns) GetRun(_ context.Context, id int64) (repository.RunRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rec, ok := f.records[id]
	if !ok {
		return repository.RunRecord{}, repository.ErrNotFound
	}
	return rec, nil
}

func (f *fakeRuns) CountRuns(_ context.Context) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.records), nil
}

// replyRecords returns the records created by reply jobs.
func (f *fakeRuns) replyRecords(t *testing.T) []repository.RunRecord {
	t.Helper()
	all, err := f.ListRuns(t.Context(), "", 0)
	if err != nil {
		t.Fatalf("ListRuns: %v", err)
	}
	out := make([]repository.RunRecord, 0, len(all))
	for _, rec := range all {
		if rec.Trigger == repository.RunTriggerReply {
			out = append(out, rec)
		}
	}
	return out
}

// capturedReply records what the test seam was asked to send.
type capturedReply struct {
	calls int
	to    string
	space string
	msg   *pusher.Message
}

// newReplyRunner builds a runner for the reply tests: SMTP mode, one
// subscription with a space, and secrets for the stub backend.
func newReplyRunner(base string) (*Runner, *capturedReply) {
	cfg := &repository.Config{
		Subscriptions: []repository.Subscription{{
			Name: "日报", Topics: []string{"t1"}, Synthesis: repository.DefaultSynthesis,
			Cron: "0 8 * * *", Targets: []string{"mail"}, Space: "默认空间",
		}},
		LLM:    repository.LLMConfig{BaseURL: base, Model: "test-model", TimeoutSec: 10},
		Search: oneProvider(base),
		Mailer: repository.MailerConfig{
			Type: repository.MailerTypeSMTP,
			Smtp: repository.SmtpConfig{Host: "smtp.qq.com", From: "bot@qq.com"},
		},
		Inbound: repository.InboundConfig{Enabled: true, ReplyTo: "replies@qq.com"},
	}
	secrets := config.NewResolver(&fakeSecretRepo{values: map[string]string{
		config.NameLLMAPIKey:    "k",
		config.NameSMTPPassword: "smtp-pass",
	}})
	rn := New(cfg, secrets, artifact.NewSpaces(), "", nil)
	sent := &capturedReply{}
	rn.sendReply = func(_ context.Context, to, space string, msg *pusher.Message) (*pusher.Result, error) {
		sent.calls++
		sent.to, sent.space, sent.msg = to, space, msg
		return &pusher.Result{Detail: "sent"}, nil
	}
	return rn, sent
}

// reportRun is a successful report run with the given ID.
func reportRun(id int64) repository.RunRecord {
	return repository.RunRecord{
		ID: id, Subscription: "日报", Trigger: repository.RunTriggerSchedule,
		Status: repository.RunStatusSuccess, Subject: "今日看点",
		Body: "<section><p>1. 甲公司发布新模型</p><p>2. 乙公司完成融资</p></section>",
	}
}

// sampleReply is a reply to the mail of the run origID.
func sampleReply(origID int64) mailbox.Message {
	return mailbox.Message{
		UID:        5,
		ID:         "<CAM123@mail.gmail.com>",
		InReplyTo:  pusher.MintMessageID(origID, "bot@qq.com"),
		References: []string{"<root@qq.com>", pusher.MintMessageID(origID, "bot@qq.com")},
		From:       "me@qq.com",
		Subject:    "Re: [InfoSentinel] 今日看点",
		Text:       "第二条那个乙公司融资再深入调研一下",
		Quoted:     "2. 乙公司完成融资",
		SentAt:     time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC),
	}
}

func TestReplyJobAnswersInThread(t *testing.T) {
	stub := newResearchBackend(t, false)
	rn, sent := newReplyRunner(stub.base)
	runs := newFakeRunsWith(reportRun(42))
	msg := sampleReply(42)

	if err := rn.ReplyJob(msg, runs)(t.Context()); err != nil {
		t.Fatalf("ReplyJob: %v", err)
	}

	if sent.calls != 1 {
		t.Fatalf("the answer should be sent once, sent %d times", sent.calls)
	}
	if sent.to != "me@qq.com" {
		t.Errorf("answer goes to %q, want the reply sender", sent.to)
	}
	if sent.space != "默认空间" {
		t.Errorf("answer is archived in space %q, want the space of the subscription", sent.space)
	}
	got := sent.msg
	if want := "Re: [InfoSentinel] 今日看点"; got.Subject != want {
		t.Errorf("Subject = %q, want %q", got.Subject, want)
	}
	wantRefs := "<root@qq.com> " + msg.References[1] + " <CAM123@mail.gmail.com>"
	if got.References != wantRefs {
		t.Errorf("References = %q, want %q", got.References, wantRefs)
	}
	if got.InReplyTo != msg.ID {
		t.Errorf("InReplyTo = %q, want the Message-ID of the reply %q", got.InReplyTo, msg.ID)
	}
	if got.Subscription != "日报" {
		t.Errorf("Subscription = %q, want the subscription of the report", got.Subscription)
	}
	// The answer carries the ID of its own run record, so a follow-up reply matches it.
	answerRun, ok := pusher.RunIDFromMessageID(got.MessageID)
	if !ok {
		t.Fatalf("Message-ID %q does not encode a run record", got.MessageID)
	}
	for _, want := range []string{
		"<h2>你的问题</h2>",
		"第二条那个乙公司融资再深入调研一下",
		"<h2>你引用的内容</h2>",
		"2. 乙公司完成融资",
		"针对报告《今日看点》",
		"<h2>背景</h2>",
		"乙公司完成 2 亿元融资。",
	} {
		if !strings.Contains(got.Body, want) {
			t.Errorf("answer body lacks %q:\n%s", want, got.Body)
		}
	}

	// The job is recorded under the subscription of the report, with the reply trigger.
	recs := runs.replyRecords(t)
	if len(recs) != 1 {
		t.Fatalf("want one reply record, got %+v", recs)
	}
	rec := recs[0]
	if rec.ID != answerRun {
		t.Errorf("record ID = %d, want the one in the Message-ID %d", rec.ID, answerRun)
	}
	if rec.Subscription != "日报" || rec.Trigger != repository.RunTriggerReply {
		t.Errorf("record = %s/%s, want 日报/%s", rec.Subscription, rec.Trigger, repository.RunTriggerReply)
	}
	if rec.Status != repository.RunStatusSuccess || rec.Subject != "乙公司融资的来龙去脉" || rec.Body != got.Body {
		t.Errorf("record does not hold what was sent: %+v", rec)
	}
	if rn.AnyRunning() {
		t.Error("the slot should be released when the job ends")
	}
}

func TestReplyJobDropsUnmatchedReplies(t *testing.T) {
	cases := []struct {
		name string
		msg  mailbox.Message
		runs *fakeRuns
	}{
		{
			name: "answers a mail of someone else",
			msg:  mailbox.Message{UID: 1, ID: "<x@me>", InReplyTo: "<other@qq.com>", From: "me@qq.com"},
			runs: newFakeRunsWith(reportRun(42)),
		},
		{
			name: "answers a mail without a run record",
			msg:  mailbox.Message{UID: 2, ID: "<x@me>", InReplyTo: pusher.MintMessageID(0, "bot@qq.com"), From: "me@qq.com"},
			runs: newFakeRunsWith(reportRun(42)),
		},
		{
			name: "answers a record that is gone",
			msg:  sampleReply(77),
			runs: newFakeRunsWith(reportRun(42)),
		},
		{
			name: "answers a run that produced no report",
			msg:  sampleReply(9),
			runs: newFakeRunsWith(repository.RunRecord{ID: 9, Subscription: "日报", Status: repository.RunStatusFailed}),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stub := newResearchBackend(t, false)
			rn, sent := newReplyRunner(stub.base)

			// A dropped reply is not an error: there is nothing to retry.
			if err := rn.ReplyJob(tc.msg, tc.runs)(t.Context()); err != nil {
				t.Fatalf("ReplyJob should drop the reply, got %v", err)
			}
			if sent.calls != 0 {
				t.Errorf("nothing should be sent, sent %d times", sent.calls)
			}
			if recs := tc.runs.replyRecords(t); len(recs) != 0 {
				t.Errorf("no run record should be created, got %+v", recs)
			}
			if n := stub.requests.Load(); n != 0 {
				t.Errorf("no model request should be made, got %d", n)
			}
		})
	}
}

func TestReplyJobWithoutRunRepository(t *testing.T) {
	stub := newResearchBackend(t, false)
	rn, sent := newReplyRunner(stub.base)
	if err := rn.ReplyJob(sampleReply(42), nil)(t.Context()); err != nil {
		t.Fatalf("without a run repository the reply is dropped, got %v", err)
	}
	if sent.calls != 0 {
		t.Errorf("nothing should be sent, sent %d times", sent.calls)
	}
}

func TestReplyJobFailuresAreRecorded(t *testing.T) {
	cases := []struct {
		name   string
		mailer string
		fail   bool
		want   string
	}{
		{name: "research fails", mailer: repository.MailerTypeSMTP, fail: true, want: "research failed"},
		{name: "in-app message mode cannot answer", mailer: repository.MailerTypeInbox, fail: false, want: "smtp"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stub := newResearchBackend(t, tc.fail)
			rn, sent := newReplyRunner(stub.base)
			rn.cfg.Mailer.Type = tc.mailer
			runs := newFakeRunsWith(reportRun(42))

			err := rn.ReplyJob(sampleReply(42), runs)(t.Context())
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ReplyJob error = %v, want it to contain %q", err, tc.want)
			}
			if sent.calls != 0 {
				t.Errorf("nothing should be sent when the job fails, sent %d times", sent.calls)
			}
			// The failure lands in a record of its own, under the report's subscription.
			recs := runs.replyRecords(t)
			if len(recs) != 1 {
				t.Fatalf("want one reply record, got %+v", recs)
			}
			rec := recs[0]
			if rec.Subscription != "日报" || rec.Status != repository.RunStatusFailed || !strings.Contains(rec.Error, tc.want) {
				t.Errorf("failed job record = %+v", rec)
			}
			if rn.AnyRunning() {
				t.Error("the slot should be released when the job ends")
			}
		})
	}
}

func TestReplyJobRejectsTheSameReplyTwiceWhileRunning(t *testing.T) {
	arrived := make(chan struct{}, 4)
	release := make(chan struct{})
	stub := newResearchBackend(t, true)
	stub.onRequest = func() {
		arrived <- struct{}{}
		<-release
	}
	rn, _ := newReplyRunner(stub.base)
	runs := newFakeRunsWith(reportRun(42))
	msg := sampleReply(42)

	done := make(chan error, 1)
	go func() { done <- rn.ReplyJob(msg, runs)(t.Context()) }()
	<-arrived // the first job is now inside the research

	err := rn.ReplyJob(msg, runs)(t.Context())
	if err == nil || !strings.Contains(err.Error(), "正在运行中") {
		t.Errorf("the same reply must not run twice, got %v", err)
	}
	if !rn.AnyRunning() {
		t.Error("a running reply job must block a config reload")
	}

	close(release)
	select {
	case err := <-done:
		if err == nil {
			t.Error("the first job should fail against the failing stub")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the first job did not finish")
	}
	if rn.AnyRunning() {
		t.Error("the slot should be released when the job ends")
	}
}

func TestReplySubject(t *testing.T) {
	cases := map[string]string{
		"[InfoSentinel] 今日看点":           "Re: [InfoSentinel] 今日看点",
		"Re: [InfoSentinel] 今日看点":       "Re: [InfoSentinel] 今日看点",
		"RE: 回复: 答复: [InfoSentinel] 看点": "Re: [InfoSentinel] 看点",
		"回复：今日看点":                       "Re: 今日看点",
		"":                              "Re: InfoSentinel",
	}
	for in, want := range cases {
		if got := replySubject(in); got != want {
			t.Errorf("replySubject(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestThreadReferences(t *testing.T) {
	msg := mailbox.Message{ID: "<b@me>", References: []string{"<a@root>"}}
	if got, want := threadReferences(msg), "<a@root> <b@me>"; got != want {
		t.Errorf("threadReferences = %q, want %q", got, want)
	}
	// The input slice must not be changed.
	if len(msg.References) != 1 {
		t.Errorf("References of the message were modified: %q", msg.References)
	}
	if got := threadReferences(mailbox.Message{}); got != "" {
		t.Errorf("a reply without IDs gives %q, want empty", got)
	}
}

func TestReplyBody(t *testing.T) {
	orig := &repository.RunRecord{Subject: "今日看点", Body: "<p>x</p>"}

	t.Run("question and quote come before the report", func(t *testing.T) {
		msg := mailbox.Message{Text: "第一行\n第二行 <b>", Quoted: "引用"}
		got := replyBody(msg, orig, researchBody)
		for _, want := range []string{
			"<h2>你的问题</h2><blockquote>第一行<br>第二行 &lt;b&gt;</blockquote>",
			"<h2>你引用的内容</h2><blockquote>引用</blockquote>",
			"<section><h2>背景</h2>",
		} {
			if !strings.Contains(got, want) {
				t.Errorf("body lacks %q:\n%s", want, got)
			}
		}
	})

	t.Run("an empty reply explains itself", func(t *testing.T) {
		got := replyBody(mailbox.Message{}, orig, researchBody)
		if !strings.Contains(got, "没有写明具体问题") {
			t.Errorf("body should explain that the reply was empty:\n%s", got)
		}
	})

	t.Run("a markdown report is converted", func(t *testing.T) {
		got := replyBody(mailbox.Message{Text: "问题"}, orig, "## 标题\n正文")
		if !strings.Contains(got, "<h2>标题</h2>") || strings.Contains(got, "## 标题") {
			t.Errorf("markdown report should be rendered as HTML:\n%s", got)
		}
	})
}

func TestReplySlotKey(t *testing.T) {
	if got, want := replySlotKey(mailbox.Message{ID: "<a@b>", UID: 3}), "reply <a@b>"; got != want {
		t.Errorf("replySlotKey = %q, want %q", got, want)
	}
	if got, want := replySlotKey(mailbox.Message{UID: 3}), "reply uid=3"; got != want {
		t.Errorf("replySlotKey = %q, want %q", got, want)
	}
}
