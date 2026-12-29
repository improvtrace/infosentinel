package mailbox

import (
	"bytes"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"log"
	"net"
	"strconv"
	"time"

	"github.com/emersion/go-imap"
	"github.com/emersion/go-imap/client"
)

// DefaultPort is the IMAP port used when Config.Port is 0; it implies implicit TLS.
const DefaultPort = 993

// networkTimeout bounds every network operation of one session, dialing included.
const networkTimeout = 30 * time.Second

// clientName is what the IMAP ID command reports.
const clientName = "InfoSentinel"

// discardLog drops the diagnostics the IMAP protocol layer prints for responses
// it does not understand (such as the server's answer to the ID command).
var discardLog = log.New(io.Discard, "", 0)

// imapMailbox is a Mailbox over a live IMAP account. Every call opens its own
// session: polls are minutes apart, so a fresh connection is cheap and there is
// no idle connection to go stale.
type imapMailbox struct {
	cfg Config
}

// Dial returns a Mailbox over the given IMAP account. Nothing is sent to the
// server until a method is called.
func Dial(cfg Config) Mailbox {
	return &imapMailbox{cfg: cfg}
}

// Check connects, logs in and selects the inbox, and returns the number of
// unread messages. It verifies an account without changing the mailbox.
func Check(ctx context.Context, cfg Config) (int, error) {
	var unseen int
	err := (&imapMailbox{cfg: cfg}).withSession(ctx, func(s *session) (err error) {
		unseen, err = s.countUnseen(ctx)
		return err
	})
	return unseen, err
}

// Unseen returns the UIDs of the unread messages of the inbox.
func (m *imapMailbox) Unseen(ctx context.Context) ([]uint32, error) {
	var uids []uint32
	err := m.withSession(ctx, func(s *session) (err error) {
		uids, err = s.searchUnseen(ctx)
		return err
	})
	return uids, err
}

// Fetch reads the messages with the given UIDs. They are fetched with a peek,
// so reading them does not set the \Seen flag: the receiver marks a message as
// seen only once it has been dealt with, and an interrupted run picks it up
// again.
func (m *imapMailbox) Fetch(ctx context.Context, uids []uint32) ([]Message, error) {
	if len(uids) == 0 {
		return []Message{}, nil
	}
	var msgs []Message
	err := m.withSession(ctx, func(s *session) (err error) {
		msgs, err = s.fetch(ctx, uids)
		return err
	})
	return msgs, err
}

// MarkSeen sets the \Seen flag on one message.
func (m *imapMailbox) MarkSeen(ctx context.Context, uid uint32) error {
	return m.withSession(ctx, func(s *session) error {
		return s.markSeen(ctx, uid)
	})
}

// Close is a no-op: sessions are opened per call and are already closed.
func (m *imapMailbox) Close() error {
	return nil
}

// withSession opens a session, runs fn and logs out again. The session is
// always closed, whatever fn returns.
func (m *imapMailbox) withSession(ctx context.Context, fn func(*session) error) error {
	s, err := m.open(ctx)
	if err != nil {
		return err
	}
	defer s.close()
	return fn(s)
}

// port returns the configured port, or DefaultPort when none is set.
func (m *imapMailbox) port() int {
	if m.cfg.Port == 0 {
		return DefaultPort
	}
	return m.cfg.Port
}

// addr returns the host and port the mailbox is reached at.
func (m *imapMailbox) addr() string {
	return net.JoinHostPort(m.cfg.Host, strconv.Itoa(m.port()))
}

// open connects to the server, logs in and selects the inbox.
func (m *imapMailbox) open(ctx context.Context) (*session, error) {
	s, err := m.connect(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.c.Login(m.cfg.Username, m.cfg.Password); err != nil {
		s.close()
		return nil, fmt.Errorf("login to %s as %q: %w", m.addr(), m.cfg.Username, err)
	}
	if err := s.identify(); err != nil {
		s.close()
		return nil, err
	}
	if _, err := s.c.Select(imap.InboxName, false); err != nil {
		s.close()
		return nil, fmt.Errorf("select inbox: %w", err)
	}
	return s, nil
}

// connect opens a connection that is encrypted for the whole session: implicit
// TLS when configured or implied by the port, otherwise STARTTLS. A server
// without STARTTLS is refused, since the password would be sent in the clear.
func (m *imapMailbox) connect(ctx context.Context) (*session, error) {
	addr := m.addr()
	dialer := ctxDialer{ctx: ctx, dialer: net.Dialer{Timeout: networkTimeout}}

	if implicitTLS(m.cfg.SSL, m.port()) {
		c, err := client.DialWithDialerTLS(dialer, addr, &tls.Config{ServerName: m.cfg.Host})
		if err != nil {
			return nil, fmt.Errorf("connect %s with TLS: %w", addr, err)
		}
		return m.newSession(c), nil
	}

	c, err := client.DialWithDialer(dialer, addr)
	if err != nil {
		return nil, fmt.Errorf("connect %s: %w", addr, err)
	}
	s := m.newSession(c)
	offered, err := c.SupportStartTLS()
	if err != nil {
		s.close()
		return nil, fmt.Errorf("query STARTTLS support: %w", err)
	}
	if !offered {
		s.close()
		return nil, fmt.Errorf("server %s does not offer STARTTLS, refusing to send the password in the clear", addr)
	}
	if err := c.StartTLS(&tls.Config{ServerName: m.cfg.Host}); err != nil {
		s.close()
		return nil, fmt.Errorf("start TLS with %s: %w", addr, err)
	}
	return s, nil
}

// newSession wraps a connected client with the session-wide settings.
func (m *imapMailbox) newSession(c *client.Client) *session {
	c.Timeout = networkTimeout
	if m.cfg.ErrorLog != nil {
		c.ErrorLog = m.cfg.ErrorLog
	} else {
		c.ErrorLog = discardLog
	}
	return &session{c: c}
}

// implicitTLS decides between implicit TLS and STARTTLS: an explicit setting
// wins, otherwise only DefaultPort implies implicit TLS.
func implicitTLS(ssl *bool, port int) bool {
	if ssl != nil {
		return *ssl
	}
	return port == DefaultPort
}

// session is one authenticated connection with the inbox selected.
type session struct {
	c *client.Client
}

// close logs out. A failure here is not reported: the work of the session is
// complete by then, and a connection the server did not ack is simply dropped.
func (s *session) close() {
	if s.c.Logout() == nil {
		return
	}
	s.c.Terminate()
}

// identify sends the IMAP ID command when the server offers it. QQ Mail
// refuses to serve a session that has not identified itself. A rejection is not
// an error: the server's answer to the next command tells whether it matters.
func (s *session) identify() error {
	offered, err := s.c.Support("ID")
	if err != nil {
		return fmt.Errorf("query ID capability: %w", err)
	}
	if !offered {
		return nil
	}
	if _, err := s.c.Execute(idCommand{}, nil); err != nil {
		return fmt.Errorf("send ID command: %w", err)
	}
	return nil
}

// idCommand is the IMAP ID command (RFC 2971).
type idCommand struct{}

func (idCommand) Command() *imap.Command {
	return &imap.Command{
		Name:      "ID",
		Arguments: []interface{}{[]interface{}{"name", clientName}},
	}
}

// searchUnseen returns the UIDs of the unread messages of the inbox.
func (s *session) searchUnseen(ctx context.Context) ([]uint32, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	criteria := imap.NewSearchCriteria()
	criteria.WithoutFlags = []string{imap.SeenFlag}
	uids, err := s.c.UidSearch(criteria)
	if err != nil {
		return nil, fmt.Errorf("search unseen messages: %w", err)
	}
	if uids == nil {
		return []uint32{}, nil
	}
	return uids, nil
}

// fetch reads the messages with the given UIDs. A message that cannot be
// parsed is returned with its UID only, so the caller can still deal with it.
func (s *session) fetch(ctx context.Context, uids []uint32) ([]Message, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	section := &imap.BodySectionName{Peek: true}
	items := []imap.FetchItem{imap.FetchUid, section.FetchItem()}
	set := new(imap.SeqSet)
	for _, uid := range uids {
		set.AddNum(uid)
	}

	// The client sends the messages on the channel and closes it when done.
	fetched := make(chan *imap.Message, len(uids))
	done := make(chan error, 1)
	go func() { done <- s.c.UidFetch(set, items, fetched) }()

	msgs := make([]Message, 0, len(uids))
	for raw := range fetched {
		msgs = append(msgs, parseFetched(raw, section))
	}
	if err := <-done; err != nil {
		return nil, fmt.Errorf("fetch messages: %w", err)
	}
	return msgs, nil
}

// parseFetched reads one fetched message. When it cannot be parsed, the
// message is returned with its UID only.
func parseFetched(raw *imap.Message, section *imap.BodySectionName) Message {
	msg := Message{UID: raw.Uid}
	body := raw.GetBody(section)
	if body == nil {
		return msg
	}
	rawMail, err := io.ReadAll(body)
	if err != nil {
		return msg
	}
	parsed, err := Parse(bytes.NewReader(rawMail))
	if err != nil {
		return msg
	}
	parsed.UID = raw.Uid
	return *parsed
}

// countUnseen returns how many unread messages the inbox holds.
func (s *session) countUnseen(ctx context.Context) (int, error) {
	uids, err := s.searchUnseen(ctx)
	if err != nil {
		return 0, err
	}
	return len(uids), nil
}

// markSeen adds the \Seen flag to one message.
func (s *session) markSeen(ctx context.Context, uid uint32) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	set := new(imap.SeqSet)
	set.AddNum(uid)
	if err := s.c.UidStore(set, imap.AddFlags, []interface{}{imap.SeenFlag}, nil); err != nil {
		return fmt.Errorf("mark message %d as seen: %w", uid, err)
	}
	return nil
}

// ctxDialer dials with a context, so connecting honours cancellation.
type ctxDialer struct {
	ctx    context.Context
	dialer net.Dialer
}

func (d ctxDialer) Dial(network, addr string) (net.Conn, error) {
	return d.dialer.DialContext(d.ctx, network, addr)
}
