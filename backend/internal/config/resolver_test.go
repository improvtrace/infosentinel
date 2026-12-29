package config

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/tomasgdl/infosentinel/backend/internal/repository"
)

// fakeSecrets 是内存版 SecretRepository。
type fakeSecrets struct {
	mu     sync.Mutex
	values map[string]string
	// failOn 非空时,读取该名称返回 err(模拟解密失败等非"不存在"的错误)。
	failOn string
	err    error
}

func (f *fakeSecrets) SetSecret(_ context.Context, name, plaintext string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.values[name] = plaintext
	return nil
}

func (f *fakeSecrets) GetSecret(_ context.Context, name string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if name == f.failOn {
		return "", f.err
	}
	v, ok := f.values[name]
	if !ok {
		return "", repository.ErrNotFound
	}
	return v, nil
}

func (f *fakeSecrets) DeleteSecret(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.values, name)
	return nil
}

func (f *fakeSecrets) ListSecrets(_ context.Context) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	names := make([]string, 0, len(f.values))
	for name := range f.values {
		names = append(names, name)
	}
	return names, nil
}

func newFakeSecrets(values map[string]string) *fakeSecrets {
	return &fakeSecrets{values: values}
}

const (
	deepSeekHost = "https://api.deepseek.com"
	otherHost    = "https://search.example.com"
)

func TestSearchAPIKey(t *testing.T) {
	dedicated := SearchAPIKeyName(repository.SearchProviderDeepSeek)
	cases := []struct {
		name    string
		secrets map[string]string
		// provider / llm 是提供方与模型服务的地址
		provider string
		llm      string
		want     string
	}{
		{
			name:     "专用密钥优先",
			secrets:  map[string]string{dedicated: "dedicated", NameLLMAPIKey: "llm"},
			provider: deepSeekHost,
			llm:      deepSeekHost,
			want:     "dedicated",
		},
		{
			name:     "与模型服务同主机时回退模型密钥",
			secrets:  map[string]string{NameLLMAPIKey: "llm"},
			provider: deepSeekHost,
			llm:      deepSeekHost,
			want:     "llm",
		},
		{
			name:     "同主机比较忽略路径、末尾斜杠与大小写",
			secrets:  map[string]string{NameLLMAPIKey: "llm"},
			provider: "https://API.deepseek.com/v1",
			llm:      deepSeekHost + "/",
			want:     "llm",
		},
		{
			name:     "主机不同不回退",
			secrets:  map[string]string{NameLLMAPIKey: "llm"},
			provider: otherHost,
			llm:      deepSeekHost,
			want:     "",
		},
		{
			name:     "同主机但模型密钥也未配置",
			secrets:  map[string]string{},
			provider: deepSeekHost,
			llm:      deepSeekHost,
			want:     "",
		},
		{
			name:     "地址无法解析不回退",
			secrets:  map[string]string{NameLLMAPIKey: "llm"},
			provider: "://bad url",
			llm:      deepSeekHost,
			want:     "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := NewResolver(newFakeSecrets(tc.secrets))
			got, err := r.SearchAPIKey(
				t.Context(),
				repository.SearchProviderConfig{Type: repository.SearchProviderDeepSeek, BaseURL: tc.provider},
				tc.llm,
			)
			if err != nil {
				t.Fatalf("不应报错: %v", err)
			}
			if got != tc.want {
				t.Errorf("SearchAPIKey() = %q,期望 %q", got, tc.want)
			}
		})
	}
}

func TestSearchAPIKeyPropagatesError(t *testing.T) {
	name := SearchAPIKeyName(repository.SearchProviderDeepSeek)
	secrets := newFakeSecrets(map[string]string{name: "dedicated"})
	secrets.failOn = name
	secrets.err = errors.New("解密失败")

	r := NewResolver(secrets)
	if _, err := r.SearchAPIKey(
		t.Context(),
		repository.SearchProviderConfig{Type: repository.SearchProviderDeepSeek, BaseURL: deepSeekHost},
		deepSeekHost,
	); !errors.Is(err, secrets.err) {
		t.Errorf("非“不存在”的错误应原样返回,得到 %v", err)
	}
}

func TestSearchAPIKeyName(t *testing.T) {
	if got, want := SearchAPIKeyName("deepseek"), "search.deepseek.api_key"; got != want {
		t.Errorf("SearchAPIKeyName() = %q,期望 %q", got, want)
	}
}

// TestSearchAPIKeyEndpointChain covers the resolution order of one endpoint:
// its own key, then the type-level default, then the model key on the same host.
func TestSearchAPIKeyEndpointChain(t *testing.T) {
	own, typed := SearchAPIKeyName("deepseek-2"), SearchAPIKeyName(repository.SearchProviderDeepSeek)
	cases := []struct {
		name     string
		secrets  map[string]string
		endpoint string // the address of the endpoint
		llm      string // the address of the model service
		want     string
	}{
		{"own key wins over the type default and the model key",
			map[string]string{own: "own", typed: "typed", NameLLMAPIKey: "llm"}, deepSeekHost, deepSeekHost, "own"},
		{"type default beats the model key on the same host",
			map[string]string{typed: "typed", NameLLMAPIKey: "llm"}, deepSeekHost, deepSeekHost, "typed"},
		{"type default applies on a host different from the model service",
			map[string]string{typed: "typed"}, otherHost, deepSeekHost, "typed"},
		{"model key is the last resort on the same host",
			map[string]string{NameLLMAPIKey: "llm"}, deepSeekHost, deepSeekHost, "llm"},
		{"different host and no search key gives an empty key",
			map[string]string{NameLLMAPIKey: "llm"}, otherHost, deepSeekHost, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := NewResolver(newFakeSecrets(tc.secrets))
			endpoint := repository.SearchProviderConfig{Name: "deepseek-2", Type: repository.SearchProviderDeepSeek, BaseURL: tc.endpoint}
			got, err := r.SearchAPIKey(t.Context(), endpoint, tc.llm)
			if err != nil {
				t.Fatalf("should not fail: %v", err)
			}
			if got != tc.want {
				t.Errorf("SearchAPIKey() = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestSearchAPIKeyOwnKeyError makes sure a failing read of the endpoint's own
// key is reported instead of silently falling back to another key.
func TestSearchAPIKeyOwnKeyError(t *testing.T) {
	own := SearchAPIKeyName("deepseek-2")
	secrets := newFakeSecrets(map[string]string{own: "own", SearchAPIKeyName(repository.SearchProviderDeepSeek): "typed"})
	secrets.failOn = own
	secrets.err = errors.New("decrypt failed")

	r := NewResolver(secrets)
	endpoint := repository.SearchProviderConfig{Name: "deepseek-2", Type: repository.SearchProviderDeepSeek, BaseURL: deepSeekHost}
	if _, err := r.SearchAPIKey(t.Context(), endpoint, deepSeekHost); !errors.Is(err, secrets.err) {
		t.Errorf("SearchAPIKey() error = %v, want the read error", err)
	}
}

// TestSearchAPIKeyNamelessEndpoint keeps the behaviour for a provider without
// an identifier: it resolves to the type-level key, as before identifiers existed.
func TestSearchAPIKeyNamelessEndpoint(t *testing.T) {
	r := NewResolver(newFakeSecrets(map[string]string{SearchAPIKeyName(repository.SearchProviderDeepSeek): "typed"}))
	got, err := r.SearchAPIKey(t.Context(),
		repository.SearchProviderConfig{Type: repository.SearchProviderDeepSeek, BaseURL: otherHost}, otherHost)
	if err != nil {
		t.Fatalf("should not fail: %v", err)
	}
	if got != "typed" {
		t.Errorf("SearchAPIKey() = %q, want the type-level key", got)
	}
}

func TestEmailPassword(t *testing.T) {
	cases := []struct {
		name     string
		secrets  map[string]string
		override string
		want     string
	}{
		{"the stored code", map[string]string{NameEmailPassword: "stored"}, "", "stored"},
		{"a form value wins", map[string]string{NameEmailPassword: "stored"}, "form value", "form value"},
		{"a code stored before the channels were split", map[string]string{NameSMTPPassword: "legacy"}, "", "legacy"},
		{"the new name wins over the old one", map[string]string{NameEmailPassword: "new", NameSMTPPassword: "legacy"}, "", "new"},
		{"nothing stored", map[string]string{}, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := NewResolver(newFakeSecrets(tc.secrets)).EmailPassword(t.Context(), tc.override, false)
			if err != nil {
				t.Fatalf("should not fail: %v", err)
			}
			if got != tc.want {
				t.Errorf("EmailPassword() = %q, want %q", got, tc.want)
			}
		})
	}

	t.Run("missing and required", func(t *testing.T) {
		if _, err := NewResolver(nil).EmailPassword(t.Context(), "", true); !errors.Is(err, ErrNotConfigured) {
			t.Errorf("expected ErrNotConfigured, got %v", err)
		}
	})
}

func TestEmailIMAPPassword(t *testing.T) {
	cases := []struct {
		name     string
		secrets  map[string]string
		override string
		want     string
	}{
		{"a form value wins", map[string]string{NameEmailIMAPPassword: "own", NameEmailPassword: "shared"}, "form value", "form value"},
		{"the code of the receiving mailbox", map[string]string{NameEmailIMAPPassword: "own", NameEmailPassword: "shared"}, "", "own"},
		{"the shared code when the mailbox has none", map[string]string{NameEmailPassword: "shared"}, "", "shared"},
		{"the shared code stored under the old name", map[string]string{NameSMTPPassword: "legacy"}, "", "legacy"},
		{"nothing stored", map[string]string{}, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := NewResolver(newFakeSecrets(tc.secrets)).EmailIMAPPassword(t.Context(), tc.override, false)
			if err != nil {
				t.Fatalf("should not fail: %v", err)
			}
			if got != tc.want {
				t.Errorf("EmailIMAPPassword() = %q, want %q", got, tc.want)
			}
		})
	}

	t.Run("missing and required", func(t *testing.T) {
		if _, err := NewResolver(nil).EmailIMAPPassword(t.Context(), "", true); !errors.Is(err, ErrNotConfigured) {
			t.Errorf("expected ErrNotConfigured, got %v", err)
		}
	})
}
