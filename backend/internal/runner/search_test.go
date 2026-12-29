package runner

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/tomasgdl/infosentinel/backend/internal/config"
	"github.com/tomasgdl/infosentinel/backend/internal/repository"
	"github.com/tomasgdl/infosentinel/backend/pkg/search"
)

// fakeSecretRepo 是内存版 SecretRepository。
type fakeSecretRepo struct {
	values map[string]string
	// failOn 非空时读取该名称返回 err(模拟解密失败)。
	failOn string
	err    error
}

func (f *fakeSecretRepo) SetSecret(_ context.Context, name, plaintext string) error {
	f.values[name] = plaintext
	return nil
}

func (f *fakeSecretRepo) GetSecret(_ context.Context, name string) (string, error) {
	if name == f.failOn {
		return "", f.err
	}
	v, ok := f.values[name]
	if !ok {
		return "", repository.ErrNotFound
	}
	return v, nil
}

func (f *fakeSecretRepo) DeleteSecret(_ context.Context, name string) error {
	delete(f.values, name)
	return nil
}

func (f *fakeSecretRepo) ListSecrets(_ context.Context) ([]string, error) {
	names := make([]string, 0, len(f.values))
	for name := range f.values {
		names = append(names, name)
	}
	return names, nil
}

// newSearchStub 启动搜索服务替身,返回其地址与收到的鉴权头(每次请求投递一条)。
func newSearchStub(t *testing.T) (string, <-chan string) {
	t.Helper()
	auths := make(chan string, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auths <- r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		if _, err := io.WriteString(w, `{"results":[{"title":"t","url":"https://a.com/x"}]}`); err != nil {
			t.Errorf("写响应: %v", err)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL, auths
}

func oneProvider(baseURL string) repository.SearchConfig {
	return repository.SearchConfig{Providers: []repository.SearchProviderConfig{
		{Name: repository.SearchProviderDeepSeek, Type: repository.SearchProviderDeepSeek, BaseURL: baseURL},
	}}
}

// twoProviders builds a chain of two endpoints of the same type; the second is
// named deepseek-2, as Finalize would name it.
func twoProviders(first, second string) repository.SearchConfig {
	return repository.SearchConfig{Providers: []repository.SearchProviderConfig{
		{Name: repository.SearchProviderDeepSeek, Type: repository.SearchProviderDeepSeek, BaseURL: first},
		{Name: "deepseek-2", Type: repository.SearchProviderDeepSeek, BaseURL: second},
	}}
}

func TestBuildSearchChain(t *testing.T) {
	t.Run("与模型服务同主机时复用模型密钥", func(t *testing.T) {
		base, auths := newSearchStub(t)
		repo := &fakeSecretRepo{values: map[string]string{config.NameLLMAPIKey: "llm-key"}}
		cfg := &repository.Config{LLM: repository.LLMConfig{BaseURL: base}, Search: oneProvider(base)}

		chain, err := BuildSearchChain(t.Context(), SearchDeps{Cfg: cfg, Secrets: config.NewResolver(repo)})
		if err != nil {
			t.Fatalf("BuildSearchChain: %v", err)
		}
		if chain.Len() != 1 {
			t.Fatalf("应构建 1 个提供方,得到 %d", chain.Len())
		}
		if _, err := chain.Search(t.Context(), search.Query{Text: "x"}); err != nil {
			t.Fatalf("Search: %v", err)
		}
		if got := <-auths; got != "Bearer llm-key" {
			t.Errorf("鉴权头 = %q,期望使用模型密钥", got)
		}
	})

	t.Run("缺密钥的提供方被跳过而不报错", func(t *testing.T) {
		base, _ := newSearchStub(t)
		cfg := &repository.Config{LLM: repository.LLMConfig{BaseURL: "https://other.example.com"}, Search: oneProvider(base)}

		chain, err := BuildSearchChain(t.Context(), SearchDeps{Cfg: cfg, Secrets: config.NewResolver(&fakeSecretRepo{})})
		if err != nil {
			t.Fatalf("缺密钥不应报错: %v", err)
		}
		if chain.Len() != 0 {
			t.Errorf("缺密钥的提供方应被跳过,得到 %d 个", chain.Len())
		}
		if _, err := chain.Search(t.Context(), search.Query{Text: "x"}); !errors.Is(err, search.ErrNoProviders) {
			t.Errorf("空链搜索应返回 ErrNoProviders,得到 %v", err)
		}
	})

	t.Run("form key replaces the stored key of its provider", func(t *testing.T) {
		base, auths := newSearchStub(t)
		cfg := &repository.Config{Search: oneProvider(base)}
		dep := SearchDeps{Cfg: cfg, SecretOverrides: map[int]string{0: "form-key"}}

		chain, err := BuildSearchChain(t.Context(), dep)
		if err != nil {
			t.Fatalf("BuildSearchChain: %v", err)
		}
		if _, err := chain.Search(t.Context(), search.Query{Text: "x"}); err != nil {
			t.Fatalf("Search: %v", err)
		}
		if got := <-auths; got != "Bearer form-key" {
			t.Errorf("authorization header = %q, want the form key", got)
		}
	})

	t.Run("each endpoint gets its own key", func(t *testing.T) {
		// The first endpoint records the key it was called with and fails, so the
		// chain falls through to the second one.
		firstAuths := make(chan string, 8)
		first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			firstAuths <- r.Header.Get("Authorization")
			w.WriteHeader(http.StatusInternalServerError)
		}))
		t.Cleanup(first.Close)
		second, secondAuths := newSearchStub(t)

		cfg := &repository.Config{Search: twoProviders(first.URL, second)}
		repo := &fakeSecretRepo{values: map[string]string{
			config.SearchAPIKeyName("deepseek-2"):                      "stored-second",
			config.SearchAPIKeyName(repository.SearchProviderDeepSeek): "stored-first",
		}}
		dep := SearchDeps{Cfg: cfg, Secrets: config.NewResolver(repo), SecretOverrides: map[int]string{0: "form-first"}}

		chain, err := BuildSearchChain(t.Context(), dep)
		if err != nil {
			t.Fatalf("BuildSearchChain: %v", err)
		}
		if chain.Len() != 2 {
			t.Fatalf("chain has %d providers, want 2", chain.Len())
		}
		if _, err := chain.Search(t.Context(), search.Query{Text: "x"}); err != nil {
			t.Fatalf("Search: %v", err)
		}
		if got := <-firstAuths; got != "Bearer form-first" {
			t.Errorf("first endpoint authorization = %q, want the form key", got)
		}
		if got := <-secondAuths; got != "Bearer stored-second" {
			t.Errorf("second endpoint authorization = %q, want its own stored key", got)
		}
	})

	t.Run("密钥解析失败时返回错误", func(t *testing.T) {
		base, _ := newSearchStub(t)
		name := config.SearchAPIKeyName(repository.SearchProviderDeepSeek)
		repo := &fakeSecretRepo{values: map[string]string{name: "x"}, failOn: name, err: errors.New("解密失败")}
		cfg := &repository.Config{Search: oneProvider(base)}

		_, err := BuildSearchChain(t.Context(), SearchDeps{Cfg: cfg, Secrets: config.NewResolver(repo)})
		if !errors.Is(err, repo.err) {
			t.Errorf("解析失败应原样返回,得到 %v", err)
		}
	})
}
