package search

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// fakeProvider is a provider for tests: it answers with fn and counts its calls.
type fakeProvider struct {
	name  string
	calls int
	fn    func(q Query) ([]Result, error)
}

func (f *fakeProvider) Name() string { return f.name }

func (f *fakeProvider) Search(_ context.Context, q Query) ([]Result, error) {
	f.calls++
	return f.fn(q)
}

func fail(err error) func(Query) ([]Result, error) {
	return func(Query) ([]Result, error) { return nil, err }
}

func succeed(n int) func(Query) ([]Result, error) {
	return func(Query) ([]Result, error) {
		return make([]Result, n), nil
	}
}

func TestValidType(t *testing.T) {
	cases := []struct {
		name    string
		in      string
		support bool
	}{
		{"supported type", TypeDeepSeek, true},
		{"unknown type", "bingo", false},
		{"empty", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ValidType(tc.in); got != tc.support {
				t.Errorf("ValidType(%q) = %v, want %v", tc.in, got, tc.support)
			}
		})
	}
}

func TestQueryCountOf(t *testing.T) {
	cases := []struct {
		name string
		in   int
		want int
	}{
		{"unspecified uses the default", 0, DefaultCount},
		{"negative uses the default", -3, DefaultCount},
		{"specified count is used", 25, 25},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := (Query{Count: tc.in}).CountOf()
			if got != tc.want {
				t.Errorf("CountOf() = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestNew(t *testing.T) {
	t.Run("builds by type", func(t *testing.T) {
		p, err := New(TypeDeepSeek, Config{BaseURL: DefaultDeepSeekBaseURL, APIKey: "k"})
		if err != nil {
			t.Fatalf("should build successfully: %v", err)
		}
		if p.Name() != TypeDeepSeek {
			t.Errorf("Name() = %q, want %q", p.Name(), TypeDeepSeek)
		}
	})
	t.Run("unknown type is an error", func(t *testing.T) {
		if _, err := New("bingo", Config{}); err == nil {
			t.Fatal("an unknown type should return an error")
		}
	})
}

func TestChainSearch(t *testing.T) {
	t.Run("no fall back when the first succeeds", func(t *testing.T) {
		first := &fakeProvider{name: "a", fn: succeed(3)}
		second := &fakeProvider{name: "b", fn: succeed(9)}
		ch := NewChain(first, second)

		res, err := ch.Search(context.Background(), Query{Text: "x"})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(res) != 3 {
			t.Errorf("want the first provider's 3 results, got %d", len(res))
		}
		if second.calls != 0 {
			t.Errorf("second provider should not be called when the first succeeds, called %d times", second.calls)
		}
	})

	t.Run("no fall back on an empty result", func(t *testing.T) {
		first := &fakeProvider{name: "a", fn: succeed(0)}
		second := &fakeProvider{name: "b", fn: succeed(5)}
		ch := NewChain(first, second)

		res, err := ch.Search(context.Background(), Query{Text: "x"})
		if err != nil {
			t.Fatalf("an empty result is not an error: %v", err)
		}
		if len(res) != 0 || second.calls != 0 {
			t.Errorf("an empty result should be returned as is without falling back, got %d "+
				"results, second provider called %d times", len(res), second.calls)
		}
	})

	t.Run("falls back to the next provider on error", func(t *testing.T) {
		first := &fakeProvider{name: "a", fn: fail(errors.New("connection timed out"))}
		second := &fakeProvider{name: "b", fn: succeed(4)}
		ch := NewChain(first, second)

		res, err := ch.Search(context.Background(), Query{Text: "x"})
		if err != nil {
			t.Fatalf("should succeed by falling back: %v", err)
		}
		if len(res) != 4 || second.calls != 1 {
			t.Errorf("want the second provider's 4 results, got %d, second provider called %d times",
				len(res), second.calls)
		}
	})

	t.Run("errors are combined when all fail", func(t *testing.T) {
		ch := NewChain(
			&fakeProvider{name: "a", fn: fail(errors.New("a is down"))},
			&fakeProvider{name: "b", fn: fail(errors.New("b is down"))},
		)

		_, err := ch.Search(context.Background(), Query{Text: "x"})
		if err == nil {
			t.Fatal("an error is expected when all fail")
		}
		for _, want := range []string{"a: ", "a is down", "b: ", "b is down"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("combined error %q does not contain %q", err.Error(), want)
			}
		}
	})

	t.Run("no providers", func(t *testing.T) {
		_, err := NewChain().Search(context.Background(), Query{Text: "x"})
		if !errors.Is(err, ErrNoProviders) {
			t.Errorf("want ErrNoProviders, got %v", err)
		}
	})
}

// TestChainCircuitOpen verifies the circuit breaker: once a provider's consecutive failures
// reach the limit it is no longer requested and the chain falls back to the next provider
// directly; a single success resets the consecutive failures.
func TestChainCircuitOpen(t *testing.T) {
	t.Run("skipped once the limit is reached", func(t *testing.T) {
		first := &fakeProvider{name: "a", fn: fail(errors.New("connection timed out"))}
		second := &fakeProvider{name: "b", fn: succeed(1)}
		ch := NewChain(first, second)

		for range breakerLimit {
			if _, err := ch.Search(context.Background(), Query{Text: "x"}); err != nil {
				t.Fatalf("should succeed after falling back: %v", err)
			}
		}
		if first.calls != breakerLimit {
			t.Fatalf("the first provider should be attempted every time before the limit, called %d times",
				first.calls)
		}

		if _, err := ch.Search(context.Background(), Query{Text: "x"}); err != nil {
			t.Fatalf("should succeed by falling back once the circuit is open: %v", err)
		}
		if first.calls != breakerLimit {
			t.Errorf("the first provider should not be requested once the circuit is open, called %d times",
				first.calls)
		}
	})

	t.Run("a single provider returns ErrCircuitOpen once its circuit is open", func(t *testing.T) {
		ch := NewChain(&fakeProvider{name: "a", fn: fail(errors.New("connection timed out"))})
		for i := range breakerLimit {
			if _, err := ch.Search(context.Background(), Query{Text: "x"}); err == nil {
				t.Fatalf("call %d (before the limit) should return the provider's error", i+1)
			}
		}
		_, err := ch.Search(context.Background(), Query{Text: "x"})
		if !errors.Is(err, ErrCircuitOpen) {
			t.Fatalf("want ErrCircuitOpen, got %v", err)
		}
		if !strings.Contains(err.Error(), "connection timed out") {
			t.Errorf("the circuit-open error should carry the cause of the first failure, got %q", err.Error())
		}
	})

	t.Run("a success resets consecutive failures", func(t *testing.T) {
		var flaky fakeProvider
		flaky.fn = func(Query) ([]Result, error) {
			if flaky.calls%2 == 1 {
				return nil, errors.New("transient failure")
			}
			return nil, nil
		}
		ch := NewChain(&flaky)

		// Failures and successes alternate: the consecutive failure count never reaches the
		// limit, so the circuit should not open
		const calls = (breakerLimit + 1) * 2
		for i := 1; i <= calls; i++ {
			_, err := ch.Search(context.Background(), Query{Text: "x"})
			if errors.Is(err, ErrCircuitOpen) {
				t.Fatalf("call %d should not open the circuit: %v", i, err)
			}
		}
		if flaky.calls != calls {
			t.Errorf("every call should reach the provider, got %d calls, want %d", flaky.calls, calls)
		}
	})
}

func TestChainAccessors(t *testing.T) {
	empty := NewChain()
	if empty.Len() != 0 || len(empty.Providers()) != 0 {
		t.Errorf("an empty chain should have no providers, Len = %d", empty.Len())
	}

	ch := NewChain(&fakeProvider{name: "a", fn: succeed(0)}, &fakeProvider{name: "b", fn: succeed(0)})
	if ch.Len() != 2 {
		t.Errorf("Len() = %d, want 2", ch.Len())
	}
	if got := ch.Name(); got != "a,b" {
		t.Errorf("Name() = %q, want %q (the chain itself is also a Provider)", got, "a,b")
	}
	var _ Provider = ch // the chain satisfies the Provider interface
	got := ch.Providers()
	got[0] = nil // a copy is returned, so mutating it must not affect the chain
	if ch.Providers()[0] == nil {
		t.Error("Providers() should return a copy")
	}
}
