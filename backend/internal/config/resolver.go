package config

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/tomasgdl/infosentinel/backend/internal/repository"
)

// 敏感数据名称。
const (
	NameLLMAPIKey = "llm.api_key"
	// NameEmailPassword is the authorization code of the mailbox account, shared
	// by SMTP and IMAP unless NameEmailIMAPPassword is set.
	NameEmailPassword = "email.password"
	// NameEmailIMAPPassword is the code of the receiving mailbox when it is not
	// the sending one; empty means the shared code.
	NameEmailIMAPPassword = "email.imap.password"
	// NameSMTPPassword is the code name of the mailer row from before delivery
	// was split into channels; it is the fallback of NameEmailPassword.
	NameSMTPPassword = "smtp.password"
	// NameStoragePassword 是旧版单产物空间时代的登录密码名;仍作为
	// 逐空间密码缺失时的回退(升级后无需重新录入密码)。
	NameStoragePassword = "storage.password"
)

// SpacePasswordName 返回某产物空间的 SFTP/FTP 登录密码名(逐空间隔离)。
func SpacePasswordName(space string) string {
	return "storage." + space + ".password"
}

// SearchAPIKeyName returns the key name of one search endpoint. The identifier
// of an endpoint is its name; when that is the type (as for the first endpoint
// of a type), the same name is the type-level default key that the old
// type-keyed scheme stored.
func SearchAPIKeyName(providerName string) string {
	return "search." + providerName + ".api_key"
}

// Resolver 解析运行时敏感数据:仅从数据库密文读取(AES-GCM)。
//
// 约定名称:
//   - llm.api_key                模型 API Key
//   - email.password             邮箱账号的授权码,发信与收信共用(回退旧版 smtp.password)
//   - email.imap.password        收信邮箱与发件邮箱不同时,收信邮箱自己的授权码
//   - storage.<space>.password   某产物空间的 SFTP/FTP 登录密码(回退 storage.password)
//   - search.<name>.api_key      the key of one search endpoint (falls back to the
//     type-level default search.<type>.api_key, then to llm.api_key on the same host)
//
// 业务配置不读环境变量,Web 界面“全局设置”是唯一入口;
// 写入的值加密存储于数据库(主密钥为引导层的 INFOSENTINEL_ENCRYPT_KEY)。
type Resolver struct {
	repo repository.SecretRepository
}

// ErrNotConfigured 表示要求的敏感数据尚未录入(与解密失败等原因区分开)。
var ErrNotConfigured = errors.New("未配置")

// NewResolver 创建解析器;repo 可为 nil(此时所有敏感数据视为未配置)。
func NewResolver(repo repository.SecretRepository) *Resolver {
	return &Resolver{repo: repo}
}

// LLMAPIKey 返回模型 API Key(数据库密文)。
func (r *Resolver) LLMAPIKey(ctx context.Context) (string, error) {
	return r.ResolveWith(ctx, NameLLMAPIKey, "模型 API Key", "", true)
}

// EmailPassword returns the authorization code of the mailbox account: override
// (a form value) → email.password → smtp.password, the name of the mailer row
// from before delivery was split into channels, so a code saved then keeps working.
func (r *Resolver) EmailPassword(ctx context.Context, override string, required bool) (string, error) {
	v, err := r.ResolveWith(ctx, NameEmailPassword, "邮箱授权码", override, false)
	if err != nil {
		return "", err
	}
	if v != "" {
		return v, nil
	}
	return r.ResolveWith(ctx, NameSMTPPassword, "邮箱授权码", "", required)
}

// EmailIMAPPassword returns the code to log into the receiving mailbox: override
// → email.imap.password when the receiving mailbox has its own code → the shared
// code of the account. required is false when the caller only probes.
func (r *Resolver) EmailIMAPPassword(ctx context.Context, override string, required bool) (string, error) {
	v, err := r.ResolveWith(ctx, NameEmailIMAPPassword, "IMAP 授权码", override, false)
	if err != nil {
		return "", err
	}
	if v != "" {
		return v, nil
	}
	return r.EmailPassword(ctx, "", required)
}

// StoragePassword 返回某产物空间的 SFTP/FTP 登录密码:override → 逐空间密文 →
// 旧版 storage.password 密文。
// 均缺失时返回空串(本地驱动/私钥登录无需密码,密码缺失错误由驱动在使用时报出)。
func (r *Resolver) StoragePassword(ctx context.Context, space, override string) (string, error) {
	if override != "" {
		return override, nil
	}
	v, err := r.ResolveWith(ctx, SpacePasswordName(space), "SFTP/FTP 密码", "", false)
	if err != nil {
		return "", err
	}
	if v != "" {
		return v, nil
	}
	// 旧库只有全局 storage.password,逐空间密码缺失时回退,升级无需重录
	return r.ResolveWith(ctx, NameStoragePassword, "SFTP/FTP 密码", "", false)
}

// SearchAPIKey returns the key of one search endpoint, falling back in order:
//  1. the endpoint's own ciphertext, search.<name>.api_key;
//  2. the type-level default, search.<type>.api_key. The old scheme stored one
//     key per type, so the other endpoints of that type keep sharing it after
//     the upgrade and need no re-entry (the first endpoint of a type is named
//     after the type, so both names are the same for it);
//  3. llm.api_key when the endpoint has the same host as the model service
//     (same account, no need to enter the key twice).
//
// It returns an empty string when none exists: search is only one of the
// collection channels, and a missing key must not block the rest of a run.
func (r *Resolver) SearchAPIKey(ctx context.Context, provider repository.SearchProviderConfig, llmBaseURL string) (string, error) {
	v, err := r.ResolveWith(ctx, SearchAPIKeyName(provider.Name), "搜索服务 API Key", "", false)
	if err != nil {
		return "", err
	}
	if v != "" {
		return v, nil
	}
	if provider.Name != provider.Type {
		v, err = r.ResolveWith(ctx, SearchAPIKeyName(provider.Type), "搜索服务 API Key", "", false)
		if err != nil {
			return "", err
		}
		if v != "" {
			return v, nil
		}
	}
	if !sameHost(provider.BaseURL, llmBaseURL) {
		return "", nil
	}
	return r.ResolveWith(ctx, NameLLMAPIKey, "模型 API Key", "", false)
}

// sameHost 比较两个地址的主机名(含端口)是否相同,忽略协议、路径、末尾斜杠与大小写;
// 任一地址无法解析或没有主机时视为不同。
func sameHost(a, b string) bool {
	pa, err := url.Parse(a)
	if err != nil {
		return false
	}
	pb, err := url.Parse(b)
	if err != nil {
		return false
	}
	return pa.Host != "" && strings.EqualFold(pa.Host, pb.Host)
}

// ResolveWith 按 override → 数据库密文 的顺序解析敏感数据。
// override 非空时直接使用(供"测试"端点传入表单值,不落库);
// 均缺失时 required 为 true 返回明确错误,为 false 返回空串。
func (r *Resolver) ResolveWith(ctx context.Context, secretName, label, override string, required bool) (string, error) {
	if override != "" {
		return override, nil
	}
	if r == nil {
		r = &Resolver{} // 未注入仓库:所有敏感数据视为未配置
	}
	if r.repo != nil {
		v, err := r.repo.GetSecret(ctx, secretName)
		if err == nil {
			return v, nil
		}
		if !errors.Is(err, repository.ErrNotFound) {
			return "", err
		}
	}
	if required {
		return "", fmt.Errorf("%s%w:请在 Web 界面“配置 → 全局设置”中填写并加密保存", label, ErrNotConfigured)
	}
	return "", nil
}

// Has 判断某敏感数据是否已配置(不返回值,供界面展示)。
func (r *Resolver) Has(ctx context.Context, name string) bool {
	if r.repo == nil {
		return false
	}
	_, err := r.repo.GetSecret(ctx, name)
	return err == nil
}
