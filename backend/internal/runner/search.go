// search.go 构建搜索服务:把配置里的提供方列表变成带熔断与回退的搜索链。
package runner

import (
	"context"
	"fmt"

	klog "github.com/go-kratos/kratos/v2/log"

	"github.com/tomasgdl/infosentinel/backend/internal/config"
	"github.com/tomasgdl/infosentinel/backend/internal/repository"
	"github.com/tomasgdl/infosentinel/backend/pkg/search"
)

// SearchDeps 是构建搜索链所需的依赖。
type SearchDeps struct {
	// Cfg 是当前生效的配置(搜索提供方列表与模型服务地址)。
	Cfg *repository.Config
	// Secrets 解析提供方密钥;可为 nil(视为未配置)。
	Secrets *config.Resolver
	// Log 记录被跳过的提供方;可为 nil。
	Log *klog.Helper
	// SecretOverrides maps the index of a provider to a key typed in the settings
	// form (the connectivity test, not persisted); it replaces the stored key
	// of that provider. May be nil.
	SecretOverrides map[int]string
}

// BuildSearchChain 按配置构建搜索提供方链。熔断以调用方的作用域为界,
// 所以每次运行重新构建:上一轮的失败不会让这一轮一开始就跳过搜索。
// 某个提供方配置不完整(如缺密钥)时跳过并记录:搜索只是采集渠道之一,不阻止运行。
func BuildSearchChain(ctx context.Context, dep SearchDeps) (*search.Chain, error) {
	providers := make([]search.Provider, 0, len(dep.Cfg.Search.Providers))
	for i, p := range dep.Cfg.Search.Providers {
		key := dep.SecretOverrides[i]
		if key == "" {
			resolved, err := dep.Secrets.SearchAPIKey(ctx, p, dep.Cfg.LLM.BaseURL)
			if err != nil {
				return nil, fmt.Errorf("解析搜索服务密钥(%s): %w", p.Type, err)
			}
			key = resolved
		}
		provider, err := search.New(p.Type, search.Config{BaseURL: p.BaseURL, APIKey: key})
		if err != nil {
			if dep.Log != nil {
				dep.Log.Warnw("search provider unavailable, skipped",
					"provider", p.Name, "type", p.Type, "reason", err.Error())
			}
			continue
		}
		providers = append(providers, provider)
	}
	return search.NewChain(providers...), nil
}
