package runner

import (
	"strings"
	"testing"

	"github.com/tomasgdl/infosentinel/backend/internal/artifact"
	"github.com/tomasgdl/infosentinel/backend/internal/pusher"
	"github.com/tomasgdl/infosentinel/backend/internal/repository"
	"github.com/tomasgdl/infosentinel/backend/pkg/storage"
)

// newDeliverRunner builds a runner on a local artifact space named 默认空间.
func newDeliverRunner(t *testing.T, cfg *repository.Config) (*Runner, *artifact.Spaces) {
	t.Helper()
	store, err := storage.New(storage.Config{Type: storage.TypeLocal, Root: t.TempDir()})
	if err != nil {
		t.Fatalf("storage.New: %v", err)
	}
	mgr, err := artifact.New(artifact.Options{Store: store})
	if err != nil {
		t.Fatalf("artifact.New: %v", err)
	}
	spaces := artifact.NewSpaces()
	spaces.Add(&repository.StorageSpace{Name: repository.DefaultSpaceName, Type: repository.StorageTypeLocal}, mgr)
	return New(cfg, nil, spaces, "", nil), spaces
}

// deliverConfig returns a config with two email push targets and a subscription
// that has both of them and the artifact space.
func deliverConfig() *repository.Config {
	return &repository.Config{
		Targets: []repository.Target{
			{Name: "a", Type: "email", To: "a@example.com"},
			{Name: "b", Type: "email", To: "b@example.com"},
		},
		Subscriptions: []repository.Subscription{{
			Name: "日报", Targets: []string{"a", "b"}, Space: repository.DefaultSpaceName,
		}},
	}
}

// deliveryMessage is a report ready to be delivered.
func deliveryMessage() *pusher.Message {
	return &pusher.Message{Subscription: "日报", Subject: "标题", Body: "<p>正文</p>"}
}

func TestDeliverInboxWritesOneCopyRegardlessOfTargets(t *testing.T) {
	// Two push targets used to mean two copies in the artifact space; the in-app
	// copy belongs to the subscription, not to a target.
	cfg := deliverConfig()
	cfg.Inbox.Enabled = true
	rn, spaces := newDeliverRunner(t, cfg)

	artifacts, err := rn.deliver(t.Context(), &cfg.Subscriptions[0], deliveryMessage(), "")
	if err != nil {
		t.Fatalf("deliver: %v", err)
	}
	files, err := spaces.List(t.Context())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(files) != 1 || len(artifacts) != 1 {
		t.Errorf("want one in-app copy, got %d files and %d DSNs", len(files), len(artifacts))
	}
}

func TestDeliverInboxOffWithNoSpaceIsAnError(t *testing.T) {
	// The inbox channel is on but the subscription has no space, and email is
	// off: the report would reach nobody, which must not pass as a success.
	cfg := deliverConfig()
	cfg.Inbox.Enabled = true
	cfg.Subscriptions[0].Space = ""
	rn, spaces := newDeliverRunner(t, cfg)

	_, err := rn.deliver(t.Context(), &cfg.Subscriptions[0], deliveryMessage(), "")
	if err == nil || !strings.Contains(err.Error(), "delivered to no channel") {
		t.Fatalf("deliver error = %v, want the no-channel error", err)
	}
	if files, err := spaces.List(t.Context()); err != nil || len(files) != 0 {
		t.Errorf("nothing should be written, got %v (%v)", files, err)
	}
}

func TestDeliverEmailTriesEveryTargetAndJoinsErrors(t *testing.T) {
	// The SMTP server refuses connections, so every target fails; a failing
	// target must not stop the others, and the in-app copy must still be written.
	cfg := deliverConfig()
	cfg.Inbox.Enabled = true
	cfg.Email = repository.EmailConfig{
		Enabled: true,
		Address: "bot@example.com",
		Smtp:    repository.SmtpConfig{Host: "127.0.0.1", Port: 1}, // nothing listens on port 1
	}
	rn, spaces := newDeliverRunner(t, cfg)

	artifacts, err := rn.deliver(t.Context(), &cfg.Subscriptions[0], deliveryMessage(), "code")
	if err == nil {
		t.Fatal("deliver succeeded although the SMTP server is unreachable")
	}
	for _, ref := range []string{`push to "a"`, `push to "b"`} {
		if !strings.Contains(err.Error(), ref) {
			t.Errorf("error %q does not mention %s: every target must be tried", err, ref)
		}
	}
	if len(artifacts) != 1 {
		t.Errorf("the in-app copy must be written even when email fails, got %v", artifacts)
	}
	if files, err := spaces.List(t.Context()); err != nil || len(files) != 1 {
		t.Errorf("want the in-app copy on disk, got %v (%v)", files, err)
	}
}

func TestDeliverUnknownTargetIsReported(t *testing.T) {
	cfg := deliverConfig()
	cfg.Email = repository.EmailConfig{
		Enabled: true,
		Address: "bot@example.com",
		Smtp:    repository.SmtpConfig{Host: "127.0.0.1", Port: 1},
	}
	cfg.Subscriptions[0].Targets = []string{"ghost"}
	rn, _ := newDeliverRunner(t, cfg)

	_, err := rn.deliver(t.Context(), &cfg.Subscriptions[0], deliveryMessage(), "code")
	if err == nil || !strings.Contains(err.Error(), `push target "ghost" does not exist`) {
		t.Fatalf("deliver error = %v, want the unknown target", err)
	}
}
