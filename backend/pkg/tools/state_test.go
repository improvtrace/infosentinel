package tools

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSeenStoreFilterMarkSave(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	now := time.Now()

	s1, err := NewSeenStore(path, 7)
	if err != nil {
		t.Fatalf("NewSeenStore: %v", err)
	}
	fresh := s1.Filter([]string{"a", "b", "c"})
	if len(fresh) != 3 {
		t.Fatalf("initially nothing should have been seen, got %v", fresh)
	}
	s1.Mark([]string{"a", "b"}, now)
	if got := s1.Filter([]string{"a", "b", "c"}); len(got) != 1 || got[0] != "c" {
		t.Fatalf("after Mark only c should remain, got %v", got)
	}
	if err := s1.Save(now); err != nil {
		t.Fatalf("Save: %v", err)
	}

	// Reloading should preserve the state
	s2, err := NewSeenStore(path, 7)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if got := s2.Filter([]string{"a", "b", "c"}); len(got) != 1 || got[0] != "c" {
		t.Fatalf("after persisting only c should remain, got %v", got)
	}

	// Expired entries are cleaned up: a record from 8 days ago should be removed
	s2.Mark([]string{"old"}, now.AddDate(0, 0, -8))
	if err := s2.Save(now); err != nil {
		t.Fatalf("Save (cleanup): %v", err)
	}
	s3, err := NewSeenStore(path, 7)
	if err != nil {
		t.Fatalf("third load: %v", err)
	}
	if got := s3.Filter([]string{"old"}); len(got) != 1 {
		t.Fatalf("records older than the retention period should have been removed, got %v", got)
	}
}

func TestSeenStoreMemoryMode(t *testing.T) {
	s, err := NewSeenStore("", 7) // empty path → in-memory only
	if err != nil {
		t.Fatalf("NewSeenStore (memory mode): %v", err)
	}
	s.Mark([]string{"x"}, time.Now())
	if err := s.Save(time.Now()); err != nil {
		t.Fatalf("Save in memory mode should be a no-op: %v", err)
	}
}

func TestSeenStoreMultiMergeAndSave(t *testing.T) {
	dir := t.TempDir()
	pathA := filepath.Join(dir, "a.json")
	pathB := filepath.Join(dir, "b.json")
	now := time.Now()

	// The state each of the two topics already has: shared is on both sides
	// (earlier in b), and each side has its own exclusive entry
	sa, err := NewSeenStore(pathA, 7)
	if err != nil {
		t.Fatalf("NewSeenStore(a): %v", err)
	}
	sa.Mark([]string{"shared", "only-a"}, now)
	if err := sa.Save(now); err != nil {
		t.Fatalf("Save(a): %v", err)
	}
	sb, err := NewSeenStore(pathB, 7)
	if err != nil {
		t.Fatalf("NewSeenStore(b): %v", err)
	}
	sb.Mark([]string{"shared", "only-b"}, now.Add(-time.Hour))
	if err := sb.Save(now); err != nil {
		t.Fatalf("Save(b): %v", err)
	}

	// Merged load: an entry seen in either file counts as seen
	merged, err := NewSeenStoreMulti([]string{pathA, pathB}, 7)
	if err != nil {
		t.Fatalf("NewSeenStoreMulti: %v", err)
	}
	if got := merged.Filter([]string{"shared", "only-a", "only-b", "new"}); len(got) != 1 || got[0] != "new" {
		t.Fatalf("after merging only new should remain unseen, got %v", got)
	}
	merged.Mark([]string{"new"}, now)
	if err := merged.Save(now); err != nil {
		t.Fatalf("Save of the merged state: %v", err)
	}

	// Saving should write back to every file: loading any single file yields the
	// complete merged state
	for _, p := range []string{pathA, pathB} {
		s, err := NewSeenStore(p, 7)
		if err != nil {
			t.Fatalf("reload %s: %v", p, err)
		}
		if got := s.Filter([]string{"shared", "only-a", "only-b", "new"}); len(got) != 0 {
			t.Errorf("merged state was not written back to %s, still unseen: %v", p, got)
		}
	}

	// Contains an empty path → in-memory mode, Save is a no-op
	mm, err := NewSeenStoreMulti([]string{""}, 7)
	if err != nil {
		t.Fatalf("NewSeenStoreMulti (memory mode): %v", err)
	}
	mm.Mark([]string{"x"}, now)
	if err := mm.Save(now); err != nil {
		t.Fatalf("Save in memory mode should be a no-op: %v", err)
	}
}

func TestTruncateAndStripHTML(t *testing.T) {
	if got := stripHTML("<p>Hello <b>世界</b>!\n</p>"); got != "Hello 世界!" {
		t.Errorf("stripHTML = %q", got)
	}
	long := make([]rune, 100)
	for i := range long {
		long[i] = '字'
	}
	got := truncate(string(long), 10)
	if len([]rune(got)) != 11 { // 10 characters + the ellipsis
		t.Errorf("truncate length = %d", len([]rune(got)))
	}
	if got := truncate("short", 10); got != "short" {
		t.Errorf("short text should not be truncated: %q", got)
	}
}

func TestFriendlyResult(t *testing.T) {
	got := friendlyResult(map[string]any{"items": []string{}})
	if got != `{"items":[]}` {
		t.Errorf("friendlyResult = %q", got)
	}
	if _, err := os.Stat("no-such-file"); !os.IsNotExist(err) {
		t.Error("sanity")
	}
}
