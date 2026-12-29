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

func TestIMAPPassword(t *testing.T) {
	t.Run("stored value", func(t *testing.T) {
		r := NewResolver(newFakeSecrets(map[string]string{NameIMAPPassword: "stored"}))
		got, err := r.IMAPPassword(t.Context(), "", true)
		if err != nil {
			t.Fatalf("should not fail: %v", err)
		}
		if got != "stored" {
			t.Errorf("IMAPPassword() = %q, want %q", got, "stored")
		}
	})

	t.Run("override wins", func(t *testing.T) {
		r := NewResolver(nil)
		got, err := r.IMAPPassword(t.Context(), "form value", false)
		if err != nil {
			t.Fatalf("should not fail: %v", err)
		}
		if got != "form value" {
			t.Errorf("IMAPPassword() = %q, want the override", got)
		}
	})

	t.Run("missing and required", func(t *testing.T) {
		r := NewResolver(newFakeSecrets(map[string]string{}))
		if _, err := r.IMAPPassword(t.Context(), "", true); !errors.Is(err, ErrNotConfigured) {
			t.Errorf("expected ErrNotConfigured, got %v", err)
		}
	})

	t.Run("missing and optional", func(t *testing.T) {
		r := NewResolver(newFakeSecrets(map[string]string{}))
		got, err := r.IMAPPassword(t.Context(), "", false)
		if err != nil || got != "" {
			t.Errorf("IMAPPassword() = %q, %v; want empty value and no error", got, err)
		}
	})
}
