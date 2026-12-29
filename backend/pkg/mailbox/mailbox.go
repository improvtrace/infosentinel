// Package mailbox receives replies over IMAP and turns them into plain data.
// It hides the IMAP client behind a small interface (so the receiver can be
// tested with a fake) and parses a raw MIME message into the headers and the
// text the sender wrote. It has no dependencies on the application's internal
// packages: the configuration is passed in as plain values.
package mailbox

import (
	"context"
	"time"
)

// Config is the connection data of one IMAP account: the settings section plus
// the resolved password.
type Config struct {
	Host     string
	Port     int // 0 means DefaultPort
	Username string
	Password string
	// SSL selects implicit TLS; nil means auto by port: DefaultPort → true,
	// otherwise the session is upgraded with STARTTLS.
	SSL *bool
	// ErrorLog receives the diagnostics of the IMAP protocol layer, such as
	// responses it does not understand. nil discards them.
	ErrorLog interface {
		Printf(format string, v ...interface{})
		Println(v ...interface{})
	}
}

// Message is one received email, reduced to what reply handling needs.
type Message struct {
	// UID is the mailbox-wide stable identifier of the message, used to mark it
	// as seen later. Zero when the message was not read from a mailbox.
	UID uint32
	// ID is the Message-ID of this message, angle brackets included; empty when absent.
	ID string
	// InReplyTo is the Message-ID of the message this one answers.
	InReplyTo string
	// References lists the Message-IDs of the thread before this message.
	References []string
	// From is the bare sender address, lower case; empty when the header is
	// missing or unparsable.
	From string
	// Subject is the decoded subject.
	Subject string
	// Text is what the sender wrote, without the quoted earlier message.
	Text string
	// Quoted is the part of the earlier message the sender quoted back; it may be empty.
	Quoted string
	// SentAt is the Date header, zero when absent or unparsable.
	SentAt time.Time
}

// Mailbox is one IMAP account. A call opens a session, does its work and logs
// out, so the methods are independent of each other and nothing has to be
// closed between them.
type Mailbox interface {
	// Unseen returns the UIDs of the unread messages of the inbox, oldest first.
	Unseen(ctx context.Context) ([]uint32, error)
	// Fetch reads the messages with the given UIDs without changing their flags.
	// A message that cannot be parsed is returned with its UID only.
	Fetch(ctx context.Context, uids []uint32) ([]Message, error)
	// MarkSeen sets the \Seen flag on one message.
	MarkSeen(ctx context.Context, uid uint32) error
	// Close releases the mailbox. Sessions are per call, so there is nothing to close.
	Close() error
}
