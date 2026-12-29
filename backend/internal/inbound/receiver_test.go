package inbound

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tomasgdl/infosentinel/backend/internal/repository"
	"github.com/tomasgdl/infosentinel/backend/pkg/mailbox"
)

// fakeMailbox is an in-memory Mailbox. Reading does not change any flag: only
// MarkSeen does, like a peek fetch on a real server.
type fakeMailbox struct {
	mu sync.Mutex
	// mails holds the messages by UID.
	mails map[uint32]mailbox.Message
	// unseen is the list of unread UIDs.
	unseen []uint32
	// marked lists the UIDs MarkSeen was called with, in order.
	marked []uint32
	// fetches records the UID list of every Fetch call, in order.
	fetches [][]uint32
	// failUnseenFor is how many Unseen calls still fail.
	failUnseenFor int
	// failMark makes MarkSeen fail while set.
	failMark error
}

func newFakeMailbox() *fakeMailbox {
	return &fakeMailbox{mails: make(map[uint32]mailbox.Message)}
}

// add stores a message and makes it unread.
func (f *fakeMailbox) add(msg mailbox.Message) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mails[msg.UID] = msg
	f.unseen = append(f.unseen, msg.UID)
}

func (f *fakeMailbox) Unseen(_ context.Context) ([]uint32, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failUnseenFor > 0 {
		f.failUnseenFor--
		return nil, errors.New("mailbox offline")
	}
	return append([]uint32{}, f.unseen...), nil
}

func (f *fakeMailbox) Fetch(_ context.Context, uids []uint32) ([]mailbox.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fetches = append(f.fetches, append([]uint32{}, uids...))
	msgs := make([]mailbox.Message, 0, len(uids))
	for _, uid := range uids {
		if msg, ok := f.mails[uid]; ok {
			msgs = append(msgs, msg)
		}
	}
	return msgs, nil
}

func (f *fakeMailbox) MarkSeen(_ context.Context, uid uint32) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failMark != nil {
		return f.failMark
	}
	f.marked = append(f.marked, uid)
	kept := make([]uint32, 0, len(f.unseen))
	for _, u := range f.unseen {
		if u != uid {
			kept = append(kept, u)
		}
	}
	f.unseen = kept
	return nil
}

func (*fakeMailbox) Close() error { return nil }

// snapshot returns copies of the recorded state.
func (f *fakeMailbox) snapshot() (marked []uint32, fetches [][]uint32) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]uint32{}, f.marked...), append([][]uint32{}, f.fetches...)
}

// setFailUnseen makes the next n Unseen calls fail.
func (f *fakeMailbox) setFailUnseen(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failUnseenFor = n
}

func (f *fakeMailbox) setFailMark(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failMark = err
}

// testConfig is a config with two admissible senders and a mailbox of our own.
func testConfig() *repository.Config {
	return &repository.Config{
		Targets: []repository.Target{
			{Name: "mail", Type: "email", To: "Me@Example.com, Bob <bob@example.org>"},
		},
		Mailer: repository.MailerConfig{
			Type: repository.MailerTypeSMTP,
			Smtp: repository.SmtpConfig{From: "InfoSentinel <bot@qq.com>"},
		},
		Inbound: repository.InboundConfig{
			Enabled: true,
			Imap:    repository.ImapConfig{Host: "imap.qq.com", Username: "bot@qq.com"},
			ReplyTo: "replies@qq.com",
		},
	}
}

// reply is an admissible reply from the given sender.
func reply(uid uint32, from string) mailbox.Message {
	return mailbox.Message{
		UID:       uid,
		ID:        "<client-" + string(rune('a'+uid)) + "@me>",
		InReplyTo: "<infosentinel.run.7.ab@qq.com>",
		From:      from,
		Subject:   "Re: [InfoSentinel] 今日看点",
		Text:      "再深入调研一下",
	}
}

// harness is a running receiver over a fake mailbox.
type harness struct {
	r       *Receiver
	mb      *fakeMailbox
	handled chan mailbox.Message // every message the handler received
}

// startReceiver builds a receiver that polls quickly, starts it and stops it
// with the test. handle, when set, decides how the handler answers.
func startReceiver(t *testing.T, mb *fakeMailbox, handle func(ctx context.Context, msg mailbox.Message) error) *harness {
	t.Helper()
	handled := make(chan mailbox.Message, 32)
	r, err := New(Options{
		Cfg: testConfig(),
		Handle: func(ctx context.Context, msg mailbox.Message) error {
			handled <- msg
			if handle != nil {
				return handle(ctx, msg)
			}
			return nil
		},
		Dial:         func(context.Context) (mailbox.Mailbox, error) { return mb, nil },
		PollInterval: 10 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	r.Start()
	t.Cleanup(func() { <-r.Stop().Done() })
	return &harness{r: r, mb: mb, handled: handled}
}

// waitHandled returns the next handled message, failing the test on timeout.
func (h *harness) waitHandled(t *testing.T) mailbox.Message {
	t.Helper()
	select {
	case msg := <-h.handled:
		return msg
	case <-time.After(5 * time.Second):
		t.Fatal("no message was handled in time")
		return mailbox.Message{}
	}
}

// assertNotHandled fails when another message is handled within a short wait.
func (h *harness) assertNotHandled(t *testing.T) {
	t.Helper()
	select {
	case msg := <-h.handled:
		t.Fatalf("message %+v should not have been handled", msg)
	case <-time.After(150 * time.Millisecond):
	}
}

// waitFor polls cond until it holds, failing the test on timeout.
func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("condition did not hold in time")
}

func TestReceiverHandlesAdmissibleReply(t *testing.T) {
	mb := newFakeMailbox()
	mb.add(reply(1, "me@example.com")) // lower case, as the parser delivers it
	h := startReceiver(t, mb, nil)

	got := h.waitHandled(t)
	if got.UID != 1 {
		t.Errorf("handled UID %d, want 1", got.UID)
	}
	// The reply is marked as seen once the job is done.
	waitFor(t, func() bool {
		marked, _ := mb.snapshot()
		return len(marked) == 1 && marked[0] == 1
	})
}

func TestReceiverLeavesOtherMailAlone(t *testing.T) {
	mb := newFakeMailbox()
	stranger := reply(1, "someone@example.net")
	own := reply(2, "bot@qq.com") // the research answers land in the same inbox
	ownReplyTo := reply(3, "replies@qq.com")
	noThread := reply(4, "me@example.com")
	noThread.InReplyTo = ""
	noID := reply(5, "me@example.com")
	noID.ID = ""
	admissible := reply(6, "bob@example.org") // a display-name target, parsed
	for _, msg := range []mailbox.Message{stranger, own, ownReplyTo, noThread, noID, admissible} {
		mb.add(msg)
	}
	h := startReceiver(t, mb, nil)

	if got := h.waitHandled(t); got.UID != 6 {
		t.Fatalf("handled UID %d, want the admissible reply 6", got.UID)
	}
	waitFor(t, func() bool {
		marked, _ := mb.snapshot()
		return len(marked) == 1
	})
	// Only our reply is marked as seen; the other mail keeps its read state.
	marked, fetches := mb.snapshot()
	if len(marked) != 1 || marked[0] != 6 {
		t.Errorf("marked = %v, want only the admissible reply [6]", marked)
	}
	// The ignored mail is not fetched again on later polls: it stays unread, so
	// the search keeps returning it, but the receiver remembers it.
	for i, fetched := range fetches[1:] {
		if len(fetched) != 0 {
			t.Errorf("poll %d fetched %v again, want nothing", i+2, fetched)
		}
	}
	h.assertNotHandled(t)
}

func TestReceiverMarksSeenAfterFailure(t *testing.T) {
	mb := newFakeMailbox()
	mb.add(reply(1, "me@example.com"))
	h := startReceiver(t, mb, func(context.Context, mailbox.Message) error {
		return errors.New("research failed")
	})

	if got := h.waitHandled(t); got.UID != 1 {
		t.Fatalf("handled UID %d, want 1", got.UID)
	}
	// A failed job is not retried: the failure is on record, the mail is done.
	waitFor(t, func() bool {
		marked, _ := mb.snapshot()
		return len(marked) == 1 && marked[0] == 1
	})
	h.assertNotHandled(t)
}

func TestReceiverDoesNotHandleTwiceWhenMarkingFails(t *testing.T) {
	mb := newFakeMailbox()
	mb.setFailMark(errors.New("store failed"))
	mb.add(reply(1, "me@example.com"))
	mb.add(reply(2, "me@example.com"))
	h := startReceiver(t, mb, nil)

	first, second := h.waitHandled(t), h.waitHandled(t)
	if first.UID == second.UID {
		t.Fatalf("the same reply was handled twice: %d", first.UID)
	}
	// Neither could be marked, yet neither is handed over again in this process.
	h.assertNotHandled(t)
}

func TestReceiverLeavesCancelledJobUnread(t *testing.T) {
	mb := newFakeMailbox()
	mb.add(reply(1, "me@example.com"))
	block := func(ctx context.Context, _ mailbox.Message) error {
		<-ctx.Done() // the research is still running when the service stops
		return ctx.Err()
	}
	h := startReceiver(t, mb, block)

	if got := h.waitHandled(t); got.UID != 1 {
		t.Fatalf("handled UID %d, want 1", got.UID)
	}
	select {
	case <-h.r.Stop().Done():
	case <-time.After(5 * time.Second):
		t.Fatal("Stop did not finish in time")
	}
	// Nothing was completed, so the message must be picked up again after a restart.
	if marked, _ := mb.snapshot(); len(marked) != 0 {
		t.Errorf("a cancelled job must leave the reply unread, marked %v", marked)
	}
}

func TestReceiverSurvivesPollErrors(t *testing.T) {
	mb := newFakeMailbox()
	mb.add(reply(1, "me@example.com"))
	mb.setFailUnseen(3) // the mailbox is unreachable for a few polls
	h := startReceiver(t, mb, nil)

	if got := h.waitHandled(t); got.UID != 1 {
		t.Fatalf("handled UID %d, want 1", got.UID)
	}
}

func TestNewRequiresConfigAndHandler(t *testing.T) {
	if _, err := New(Options{Handle: func(context.Context, mailbox.Message) error { return nil }}); err == nil {
		t.Error("a receiver without config should not build")
	}
	if _, err := New(Options{Cfg: testConfig()}); err == nil {
		t.Error("a receiver without handler should not build")
	}
}

func TestAdmit(t *testing.T) {
	r, err := New(Options{Cfg: testConfig(), Handle: func(context.Context, mailbox.Message) error { return nil }})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	cases := map[string]struct {
		msg  mailbox.Message
		want bool
	}{
		"recipient of a target":          {reply(1, "me@example.com"), true},
		"recipient given with a name":    {reply(2, "bob@example.org"), true},
		"a stranger":                     {reply(3, "someone@example.net"), false},
		"the sender address":             {reply(4, "bot@qq.com"), false},
		"the reply-to address":           {reply(5, "replies@qq.com"), false},
		"no sender":                      {mailbox.Message{UID: 6, ID: "<x@y>", InReplyTo: "<z@w>"}, false},
		"no Message-ID":                  {func() mailbox.Message { m := reply(7, "me@example.com"); m.ID = ""; return m }(), false},
		"answers nothing":                {func() mailbox.Message { m := reply(8, "me@example.com"); m.InReplyTo = ""; return m }(), false},
		"no mailbox UID":                 {mailbox.Message{ID: "<x@y>", InReplyTo: "<z@w>", From: "me@example.com"}, false},
		"address case is normalized":     {reply(9, "ME@EXAMPLE.COM"), false}, // the parser delivers lower case; anything else is not admitted
		"a reply that answers something": {reply(10, "me@example.com"), true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := r.admit(tc.msg); got != tc.want {
				t.Errorf("admit(%+v) = %v, want %v", tc.msg, got, tc.want)
			}
		})
	}
}

func TestSenderSets(t *testing.T) {
	cfg := testConfig()
	r, err := New(Options{Cfg: cfg, Handle: func(context.Context, mailbox.Message) error { return nil }})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	for _, addr := range []string{"me@example.com", "bob@example.org"} {
		if _, ok := r.admissible[addr]; !ok {
			t.Errorf("admissible senders lack %q: %v", addr, r.admissible)
		}
	}
	for _, addr := range []string{"bot@qq.com", "replies@qq.com"} {
		if _, ok := r.own[addr]; !ok {
			t.Errorf("own addresses lack %q: %v", addr, r.own)
		}
	}
	if len(r.admissible) != 2 || len(r.own) != 2 {
		t.Errorf("sets hold more than the bare addresses: admissible=%v own=%v", r.admissible, r.own)
	}
}

func TestAddressList(t *testing.T) {
	cases := map[string][]string{
		"a@x.com":                        {"a@x.com"},
		"a@x.com, B <b@Y.com>":           {"a@x.com", "b@y.com"},
		"InfoSentinel <bot@qq.com>":      {"bot@qq.com"},
		"login":                          nil, // an IMAP login name is not an address
		"":                               nil,
		"not an address at all <x@y, z>": nil,
	}
	for in, want := range cases {
		got := addressList(in)
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("addressList(%q) = %q, want %q", in, got, want)
		}
	}
}
