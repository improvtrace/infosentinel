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
	NameLLMAPIKey    = "llm.api_key"
	NameSMTPPassword = "smtp.password"
	// NameIMAPPassword is the password / authorization code of the mailbox that receives replies.
	NameIMAPPassword = "imap.password"
	// NameStoragePassword 是旧版单产物空间时代的登录密码名;仍作为
	// 逐空间密码缺失时的回退(升级后无需重新录入密码)。
	NameStoragePassword = "storage.password"
)

// SpacePasswordName 返回某产物空间的 SFTP/FTP 登录密码名(逐空间隔离)。
func SpacePasswordName(space string) string {
	return "storage." + space + ".password"
}

// SearchAPIKeyName 返回某个搜索服务提供方的密钥名。
func SearchAPIKeyName(providerType string) string {
	return "search." + providerType + ".api_key"
}

// Resolver 解析运行时敏感数据:仅从数据库密文读取(AES-GCM)。
//
// 约定名称:
//   - llm.api_key                模型 API Key
//   - smtp.password              SMTP 授权码
//   - imap.password              收信邮箱(回信深研)的 IMAP 密码/授权码
//   - storage.<space>.password   某产物空间的 SFTP/FTP 登录密码(回退 storage.password)
//   - search.<type>.api_key      某搜索服务提供方的密钥(与模型服务同主机时回退 llm.api_key)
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

// SMTPPassword 返回 SMTP 密码/授权码(数据库密文)。
func (r *Resolver) SMTPPassword(ctx context.Context) (string, error) {
	return r.ResolveWith(ctx, NameSMTPPassword, "SMTP 密码/授权码", "", true)
}

// IMAPPassword returns the password / authorization code of the mailbox that
// receives replies. required is false when the caller only probes (the feature
// may be disabled or the password not entered yet).
func (r *Resolver) IMAPPassword(ctx context.Context, override string, required bool) (string, error) {
	return r.ResolveWith(ctx, NameIMAPPassword, "IMAP 密码/授权码", override, required)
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

// SearchAPIKey 返回某个搜索服务提供方的密钥:优先逐提供方密文 search.<type>.api_key;
// 提供方与模型服务同主机时回退 llm.api_key(同一账号,无需重复录入)。
// 都没有时返回空串:搜索只是采集渠道之一,缺密钥不应阻止其余流程。
func (r *Resolver) SearchAPIKey(ctx context.Context, provider repository.SearchProviderConfig, llmBaseURL string) (string, error) {
	v, err := r.ResolveWith(ctx, SearchAPIKeyName(provider.Type), "搜索服务 API Key", "", false)
	if err != nil {
		return "", err
	}
	if v != "" {
		return v, nil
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
