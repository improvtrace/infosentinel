// Package tools implements the content collection tools (Eino InvokableTool)
// that the agent can call.
package tools

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// SeenStore records the URLs that have already been collected, for dedup across
// runs so that email content does not repeat every day. The state is persisted as
// JSON files retaining the most recent retainDays days of records; several state
// files can be associated with it (when subscriptions are collected in groups by
// intent, several topics within a group share one collection and one dedup state).
type SeenStore struct {
	paths      []string
	retainDays int

	mu   sync.Mutex
	seen map[string]time.Time // url -> time first seen
}

type seenStateOnDisk struct {
	Seen map[string]time.Time `json:"seen"`
}

// NewSeenStore creates a dedup state store backed by a single state file.
// Records older than retainDays are cleaned up on Save. An empty path means
// in-memory mode (mainly for tests).
func NewSeenStore(path string, retainDays int) (*SeenStore, error) {
	return NewSeenStoreMulti([]string{path}, retainDays)
}

// NewSeenStoreMulti creates a dedup state store associated with multiple state
// files: it loads every file and merges the seen URLs (keeping the earliest time
// for the same URL), so that several topics in a group can share one collection.
// An empty paths, or one containing an empty path, means in-memory mode (mainly
// for tests).
func NewSeenStoreMulti(paths []string, retainDays int) (*SeenStore, error) {
	s := &SeenStore{
		paths:      paths,
		retainDays: retainDays,
		seen:       make(map[string]time.Time),
	}
	for _, p := range paths {
		if p == "" {
			s.paths = nil
			return s, nil
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, fmt.Errorf("read dedup state file %s: %w", p, err)
		}
		var st seenStateOnDisk
		if err := json.Unmarshal(raw, &st); err != nil {
			return nil, fmt.Errorf("parse dedup state file %s: %w", p, err)
		}
		for u, t := range st.Seen {
			if old, ok := s.seen[u]; !ok || t.Before(old) {
				s.seen[u] = t
			}
		}
	}
	return s, nil
}

// Filter returns the subset of urls that has not been seen yet (without changing state).
func (s *SeenStore) Filter(urls []string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	out := make([]string, 0, len(urls))
	for _, u := range urls {
		if _, ok := s.seen[u]; !ok {
			out = append(out, u)
		}
	}
	return out
}

// Mark marks urls as seen.
func (s *SeenStore) Mark(urls []string, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, u := range urls {
		if _, ok := s.seen[u]; !ok {
			s.seen[u] = now
		}
	}
}

// Save writes the state back to all associated state files and cleans up expired
// records. It is a no-op when there are no associated files.
func (s *SeenStore) Save(now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if len(s.paths) == 0 {
		return nil
	}
	if s.retainDays > 0 {
		cutoff := now.AddDate(0, 0, -s.retainDays)
		for u, t := range s.seen {
			if t.Before(cutoff) {
				delete(s.seen, u)
			}
		}
	}
	raw, err := json.MarshalIndent(&seenStateOnDisk{Seen: s.seen}, "", "  ")
	if err != nil {
		return fmt.Errorf("serialize dedup state: %w", err)
	}
	for _, p := range s.paths {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return fmt.Errorf("create state directory: %w", err)
		}
		if err := os.WriteFile(p, raw, 0o644); err != nil {
			return fmt.Errorf("write dedup state file %s: %w", p, err)
		}
	}
	return nil
}
