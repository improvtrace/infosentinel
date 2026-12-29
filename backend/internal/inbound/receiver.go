// Package inbound receives replies to pushed reports. It polls an IMAP
// mailbox for unread mail, keeps the ones that may trigger a research job, and
// hands each of them to a handler one at a time. Parsing the mail and matching
// it to a report are done elsewhere; this package owns the polling loop, the
// authorization of senders and the seen flags.
//
// Mail that is not a reply to one of our reports is left alone, unread: the
// mailbox may well be the user's own, and its read state is theirs.
package inbound

import (
	"context"
	"errors"
	"fmt"
	netmail "net/mail"
	"strings"
	"sync"
	"time"

	klog "github.com/go-kratos/kratos/v2/log"

	"github.com/tomasgdl/infosentinel/backend/internal/config"
	"github.com/tomasgdl/infosentinel/backend/internal/repository"
	"github.com/tomasgdl/infosentinel/backend/pkg/logger"
	"github.com/tomasgdl/infosentinel/backend/pkg/mailbox"
)

// Options holds what a receiver needs.
type Options struct {
	// Cfg is the effective config: the targets give the admissible senders,
	// the inbound section gives the mailbox.
	Cfg *repository.Config
	// Secrets resolves the password of the mailbox, on every dial.
	Secrets *config.Resolver
	// Handle researches one reply and answers it. It runs on the worker, one
	// message at a time; when it returns, the reply is done, successful or not.
	Handle func(ctx context.Context, msg mailbox.Message) error
	// Dial opens the mailbox; tests inject a fake. nil opens the configured IMAP account.
	Dial func(ctx context.Context) (mailbox.Mailbox, error)
	// PollInterval overrides the configured interval; zero means the config value.
	PollInterval time.Duration
	// Log records the polls and the jobs; may be nil.
	Log *klog.Helper
}

// queueSize caps the replies waiting for the worker. Beyond it a poll is
// skipped and the mail stays unread until there is room.
const queueSize = 50

// maxTrackedUIDs bounds the set of messages already looked at in this process.
// Past it the set starts over: old mail is only looked at again, never handled twice.
const maxTrackedUIDs = 10000

// Receiver polls the inbox and runs the handler on each admissible reply.
type Receiver struct {
	cfg          *repository.Config
	dial         func(ctx context.Context) (mailbox.Mailbox, error)
	handle       func(ctx context.Context, msg mailbox.Message) error
	pollInterval time.Duration
	log          *klog.Helper

	// admissible holds the bare addresses a reply may come from: the recipients
	// of the email targets. own holds the addresses this service sends from.
	admissible map[string]bool
	own        map[string]bool

	queue   chan mailbox.Message
	baseCtx context.Context
	cancel  context.CancelFunc
	wg      sync.WaitGroup

	mu      sync.Mutex
	known   map[uint32]struct{} // UIDs already looked at: ignored, or handled and marked seen
	started bool
}

// New builds a receiver. Nothing runs until Start.
func New(opt Options) (*Receiver, error) {
	if opt.Cfg == nil {
		return nil, fmt.Errorf("inbound: config is required")
	}
	if opt.Handle == nil {
		return nil, fmt.Errorf("inbound: handler is required")
	}
	log := opt.Log
	if log == nil {
		log = logger.NewDiscard()
	}
	dial := opt.Dial
	if dial == nil {
		dial = defaultDial(opt.Cfg, opt.Secrets)
	}
	baseCtx, cancel := context.WithCancel(context.Background())
	return &Receiver{
		cfg:          opt.Cfg,
		dial:         dial,
		handle:       opt.Handle,
		pollInterval: opt.PollInterval,
		log:          log,
		admissible:   admissibleSenders(opt.Cfg),
		own:          ownAddresses(opt.Cfg),
		known:        make(map[uint32]struct{}),
		queue:        make(chan mailbox.Message, queueSize),
		baseCtx:      baseCtx,
		cancel:       cancel,
	}, nil
}

// defaultDial opens the configured IMAP account. The password is resolved on
// every dial rather than once, so a receiver built before the code was entered
// starts working as soon as it is.
func defaultDial(cfg *repository.Config, secrets *config.Resolver) func(ctx context.Context) (mailbox.Mailbox, error) {
	return func(ctx context.Context) (mailbox.Mailbox, error) {
		password, err := secrets.EmailIMAPPassword(ctx, "", true)
		if err != nil {
			return nil, fmt.Errorf("resolve IMAP authorization code: %w", err)
		}
		return mailbox.Dial(cfg.Email.Imap.MailboxConfig(cfg.Email.Address, password)), nil
	}
}

// Start begins polling and starts the worker. It returns at once. Calling it
// again on a running receiver does nothing.
func (r *Receiver) Start() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.started {
		return
	}
	r.started = true
	r.wg.Add(2)
	go r.pollLoop()
	go r.workLoop()
}

// Stop cancels the poll loop and the worker and returns a context that closes
// once both have exited. A reply being researched is cancelled: its record is
// closed by the handler and the message stays unread, so it is picked up again
// after the restart.
func (r *Receiver) Stop() context.Context {
	r.cancel()
	done, cancel := context.WithCancel(context.Background())
	go func() {
		defer cancel()
		r.wg.Wait()
	}()
	return done
}

// interval returns how often the inbox is polled.
func (r *Receiver) interval() time.Duration {
	if r.pollInterval > 0 {
		return r.pollInterval
	}
	secs := r.cfg.Email.Reply.PollIntervalSec
	if secs <= 0 {
		secs = repository.DefaultReplyPollIntervalSec
	}
	return time.Duration(secs) * time.Second
}

// pollLoop polls right away and then on every tick until Stop.
func (r *Receiver) pollLoop() {
	defer r.wg.Done()
	r.poll()
	ticker := time.NewTicker(r.interval())
	defer ticker.Stop()
	for {
		select {
		case <-r.baseCtx.Done():
			return
		case <-ticker.C:
			r.poll()
		}
	}
}

// poll reads what is new in the inbox and queues the admissible replies.
func (r *Receiver) poll() {
	if len(r.queue) >= queueSize {
		r.log.Warnw("inbound queue is full, poll skipped", "queued", len(r.queue))
		return
	}
	var msgs []mailbox.Message
	err := r.withMailbox(func(mb mailbox.Mailbox) error {
		uids, err := mb.Unseen(r.baseCtx)
		if err != nil {
			return err
		}
		msgs, err = mb.Fetch(r.baseCtx, r.unknown(uids))
		return err
	})
	if err != nil {
		r.log.Warnw("inbound poll failed", "error", err)
		return
	}

	admitted := 0
	for _, msg := range msgs {
		if !r.admit(msg) {
			r.remember(msg.UID)
			continue
		}
		if r.enqueue(msg) {
			admitted++
		}
	}
	if len(msgs) > 0 {
		r.log.Infow("inbound poll completed", "fetched", len(msgs), "admitted", admitted)
	}
}

// withMailbox opens a session, runs fn and closes it again. A failing close
// is joined into the error: the work of the session may well have been done.
func (r *Receiver) withMailbox(fn func(mb mailbox.Mailbox) error) error {
	mb, err := r.dial(r.baseCtx)
	if err != nil {
		return err
	}
	return errors.Join(fn(mb), mb.Close())
}

// unknown returns the UIDs this receiver has not looked at yet.
func (r *Receiver) unknown(uids []uint32) []uint32 {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.known) > maxTrackedUIDs {
		r.known = make(map[uint32]struct{})
	}
	fresh := make([]uint32, 0, len(uids))
	for _, uid := range uids {
		if _, seen := r.known[uid]; !seen {
			fresh = append(fresh, uid)
		}
	}
	return fresh
}

// remember marks a message as looked at, so it is not fetched again.
func (r *Receiver) remember(uid uint32) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.known[uid] = struct{}{}
}

// enqueue queues a reply for the worker and marks it as looked at. A queue
// that filled up in the meantime leaves the message for a later poll.
func (r *Receiver) enqueue(msg mailbox.Message) bool {
	select {
	case r.queue <- msg:
		r.remember(msg.UID)
		return true
	default:
		r.log.Warnw("inbound queue is full, message left unread", "uid", msg.UID, "from", msg.From)
		return false
	}
}

// admit reports whether a message may trigger research: it comes from a
// recipient of a push target, is not our own mail, and can be answered in
// its thread. Why a message is turned down is logged once per message.
func (r *Receiver) admit(msg mailbox.Message) bool {
	reason := ""
	switch {
	case msg.UID == 0:
		reason = "no mailbox UID"
	case msg.From == "":
		reason = "no sender"
	case r.own[msg.From]:
		reason = "sent by this service"
	case !r.admissible[msg.From]:
		reason = "sender is not a push target"
	case msg.ID == "":
		reason = "no Message-ID to answer"
	case msg.InReplyTo == "":
		reason = "answers nothing"
	}
	if reason == "" {
		return true
	}
	r.log.Infow("inbound message ignored", "uid", msg.UID, "from", msg.From, "subject", msg.Subject, "reason", reason)
	return false
}

// workLoop handles one queued reply at a time until Stop.
func (r *Receiver) workLoop() {
	defer r.wg.Done()
	for {
		select {
		case <-r.baseCtx.Done():
			return
		case msg := <-r.queue:
			r.process(msg)
		}
	}
}

// process runs the handler on one reply and marks it as seen once the reply is
// done, successful or not: a failed job is on record, and retrying it forever
// would only burn the model budget. A cancelled job is different: nothing was
// finished, so the message is left unread for the next start.
func (r *Receiver) process(msg mailbox.Message) {
	start := time.Now()
	err := r.handle(r.baseCtx, msg)
	if errors.Is(err, context.Canceled) {
		r.log.Infow("reply job cancelled, left for the next start", "uid", msg.UID, "from", msg.From)
		return
	}
	if err != nil {
		r.log.Warnw("reply job failed", "uid", msg.UID, "from", msg.From, "error", err)
	} else {
		r.log.Infow("reply job completed", "uid", msg.UID, "from", msg.From,
			"duration", time.Since(start).Round(time.Millisecond).String())
	}
	if err := r.withMailbox(func(mb mailbox.Mailbox) error {
		return mb.MarkSeen(r.baseCtx, msg.UID)
	}); err != nil {
		// The message stays unread; this process remembers it, a restart picks it up once more.
		r.log.Warnw("marking the reply as seen failed", "uid", msg.UID, "error", err)
	}
}

// admissibleSenders lists the bare addresses replies may come from: every
// recipient of an email target.
func admissibleSenders(cfg *repository.Config) map[string]bool {
	set := make(map[string]bool)
	for _, t := range cfg.Targets {
		if t.Type != "email" {
			continue
		}
		for _, addr := range addressList(t.To) {
			set[addr] = true
		}
	}
	return set
}

// ownAddresses lists the addresses this service sends from or answers to: the
// sender, the reply address and the mailbox login when it is an address.
func ownAddresses(cfg *repository.Config) map[string]bool {
	set := make(map[string]bool)
	for _, raw := range []string{cfg.Email.Address, cfg.Email.Reply.ReplyTo, cfg.Email.Imap.Username} {
		for _, addr := range addressList(raw) {
			set[addr] = true
		}
	}
	return set
}

// addressList parses the bare lower-case addresses of a header value such as
// "a@x.com, B <b@y.com>". A value without an @ is a login name, not an address.
func addressList(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" || !strings.Contains(raw, "@") {
		return nil
	}
	addrs, err := netmail.ParseAddressList(raw)
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(addrs))
	for _, addr := range addrs {
		if addr == nil {
			continue
		}
		if bare := strings.ToLower(strings.TrimSpace(addr.Address)); bare != "" {
			out = append(out, bare)
		}
	}
	return out
}
