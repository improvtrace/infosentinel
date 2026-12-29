// model.go 是数据库业务配置的模型层:类型定义、校验与查找辅助。
//
// 业务配置(topics/targets/subscriptions/llm/inbox/email/server/storage/search/runtime)全部存于 SQLite,
// 本文件提供运行时结构与校验;内置默认值由 repository/migrate 在迁移时初始化。
// 采集信息源没有全局配置:五个内置工具常驻,源地址等由主题提示词描述;
// 搜索服务是采集基础设施(可配置的提供方),不是信息源。
package repository

import (
	"errors"
	"fmt"
	"net/mail"
	"regexp"
	"strings"
	"time"

	"github.com/robfig/cron/v3"

	"github.com/tomasgdl/infosentinel/backend/pkg/mailbox"
	"github.com/tomasgdl/infosentinel/backend/pkg/search"
	"github.com/tomasgdl/infosentinel/backend/pkg/storage"
)

// Config 是 infosentinel 的运行时顶层业务配置(由数据库组装)。
type Config struct {
	// Topics 是主题列表,每项一段 prompt。
	Topics []Topic `json:"topics"`

	// Targets 是推送目标(通道)列表。
	Targets []Target `json:"targets"`

	// Subscriptions 是订阅列表:{名称, 主题列表, cron, 推送目标, 产物空间}。
	Subscriptions []Subscription `json:"subscriptions"`

	// Server 是 serve 模式的 Web 管理界面配置。
	Server ServerConfig `json:"server"`

	// LLM 是模型服务配置(OpenAI 兼容协议),全局共用。
	LLM LLMConfig `json:"llm"`

	// Inbox is the in-app message channel.
	Inbox InboxConfig `json:"inbox"`

	// Email is the email channel: sending and reply research.
	Email EmailConfig `json:"email"`

	// Storage 是产物空间全局配置:可同时配置多个空间(本地磁盘/SFTP/FTP),订阅按名引用。
	Storage StorageConfig `json:"storage"`

	// Search 是网页搜索服务配置(采集基础设施,不是信息源):提供方按顺序回退。
	Search SearchConfig `json:"search"`

	// Runtime 是运行参数(调度时区等)。
	Runtime RuntimeConfig `json:"runtime"`
}

// Finalize 做完整校验(供从数据库组装的配置使用);先补默认值。
func (c *Config) Finalize() error {
	c.Storage.finalize()   // 缺省补 local 与默认分桶参数(兼容无 storage 段的旧库)
	c.Search.finalize()    // 缺省补默认搜索提供方(兼容无 search 段的旧库)
	c.Email.FillDefaults() // 补端口 / 轮询间隔 / 深研步数,并按邮箱域名预填服务器
	return c.Validate()
}

// Topic 是主题:一段外部撰写的 prompt,agent 据此采集与生成报告。
type Topic struct {
	// Name 是主题唯一标识,供订阅引用。
	Name string `json:"name"`
	// Prompt 是主题指令:关注什么、如何取舍、报告怎么写。
	Prompt string `json:"prompt"`
}

// Target 是推送目标(通道)。当前支持 email;后续可扩展 webhook 等。
type Target struct {
	// Name 是目标唯一标识,供订阅引用。
	Name string `json:"name"`
	// Type 是通道类型,当前仅支持 "email"。
	Type string `json:"type"`
	// To 是收件邮箱(email 通道必填)。
	To string `json:"to"`
	// SubjectPrefix 是邮件标题前缀。
	SubjectPrefix string `json:"subject_prefix"`
}

// Subscription 是订阅:{名称, 主题列表, 合成提示词, cron, 推送目标, 产物空间}。
// 名称即订阅的唯一标识;订阅与主题多对多(一个订阅可关联多个主题,一个主题
// 可被多个订阅引用),与产物空间一对一(不选则站内信无投递目标)。
type Subscription struct {
	// Name 是订阅唯一标识。
	Name string `json:"name"`
	// Topics 引用主题名列表(每个主题独立采集与去重,报告最终合并为一份)。
	Topics []string `json:"topics"`
	// Synthesis 是合成提示词:多主题报告合并为一份最终报告的指令。
	Synthesis string `json:"synthesis"`
	// Cron 是单个 cron 表达式(五段),订阅的定时调度。
	Cron string `json:"cron"`
	// Targets 引用推送目标名,可多个。
	Targets []string `json:"targets"`
	// Space 引用产物空间名(单个);空表示不写产物空间(纯 SMTP 推送)。
	Space string `json:"space"`
}

// DefaultSynthesis 是合成提示词的默认值(新建订阅为空时回填)。
// 默认让合成报告直接输出 HTML 正文片段:推送与产物最终都是 HTML,
// 由模型直接产出结构化片段可获得比 Markdown 转换更丰富的排版。
const DefaultSynthesis = "你是资讯编辑。请把多份主题报告合并为一份最终报告:去除重复与冗余,按主题分节或按重要性排序,保留每条的原文链接与一句话摘要,开头用一段导语概括本期整体看点。第一行只写总标题纯文本;从第二行起用中文 HTML 片段撰写正文(<section>/<h2>/<p>/<ul>/<table> 等内容级标签,不含 <html>/<body>/<style>/<script>),链接用 <a> 标签原样保留。"

// ServerConfig 是 serve 模式的 Web 管理界面配置。
type ServerConfig struct {
	// Enabled 是否启用;未配置时默认开启(nil → true)。
	Enabled *bool `json:"enabled"`
	// Addr 是监听地址;默认仅本机 127.0.0.1:8080。
	Addr string `json:"addr"`
}

// IsEnabled 返回是否启用 Web 管理界面(未配置视为启用)。
func (s ServerConfig) IsEnabled() bool { return s.Enabled == nil || *s.Enabled }

// LLMConfig 是 OpenAI 兼容模型服务配置。
type LLMConfig struct {
	// BaseURL 是 API 根地址,例如 https://api.deepseek.com 或 https://open.bigmodel.cn/api/paas/v4。
	BaseURL string `json:"base_url"`
	// Model 是模型名,例如 deepseek-chat。
	Model string `json:"model"`
	// Temperature 是采样温度。
	Temperature float32 `json:"temperature"`
	// TimeoutSec 是单次模型请求超时。
	TimeoutSec int `json:"timeout_sec"`
	// MaxStep 是 agent 循环的最大步数(防止失控)。
	MaxStep int `json:"max_step"`
	// Thinking 是思考模式:enabled / disabled;空表示不下发该参数,由服务端默认决定。
	Thinking string `json:"thinking,omitempty"`
	// ReasoningEffort 是思考模式的投入程度:low / high / max;空表示不下发。
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
}

// 思考模式取值(对应 OpenAI 兼容协议的 thinking.type)。
const (
	ThinkingEnabled  = "enabled"
	ThinkingDisabled = "disabled"
)

// InboxConfig is the in-app message channel: reports are written to the artifact
// space the subscription is linked to and read in the web console.
type InboxConfig struct {
	// Enabled turns the channel on. A subscription is delivered to its artifact
	// space, once per run, when both the channel and the space are set.
	Enabled bool `json:"enabled"`
}

// EmailConfig is the email channel: one mailbox account sends the reports over
// SMTP and, when reply research is on, receives the replies over IMAP.
type EmailConfig struct {
	// Enabled turns the channel on: reports are emailed to every push target of
	// the subscription. At least one delivery channel must be enabled.
	Enabled bool `json:"enabled"`
	// Address is the mailbox account. It is the sender address of outgoing mail
	// and, unless Smtp.Username or Imap.Username is set, the login name of both
	// servers. Its domain selects the servers that finalize prefills.
	Address string `json:"address"`
	// Smtp is the outgoing server.
	Smtp SmtpConfig `json:"smtp"`
	// Imap is the incoming server; it is only used when reply research is on.
	Imap ImapConfig `json:"imap"`
	// Reply is the reply-driven research feature.
	Reply ReplyConfig `json:"reply"`
}

// SmtpConfig is the outgoing SMTP server of the mailbox.
type SmtpConfig struct {
	// Host is the SMTP server address, such as smtp.qq.com.
	Host string `json:"host"`
	// Port is the SMTP port; 0 means 465 (implicit TLS). 587 usually means STARTTLS, with ssl: false.
	Port int `json:"port"`
	// Username is the login name; empty means the address of the mailbox.
	Username string `json:"username,omitempty"`
	// SSL selects implicit TLS; nil means auto by port: 465 → true, others → false (STARTTLS).
	SSL *bool `json:"ssl"`
}

// LoginName returns the name to log in with: the username, or the address of
// the mailbox when the username is not set.
func (c SmtpConfig) LoginName(address string) string {
	if c.Username != "" {
		return c.Username
	}
	return address
}

// ImapConfig is the incoming IMAP server of the mailbox.
type ImapConfig struct {
	// Host is the IMAP server address, such as imap.qq.com.
	Host string `json:"host"`
	// Port is the IMAP port; 0 means 993 (implicit TLS). 143 usually means STARTTLS, with ssl: false.
	Port int `json:"port"`
	// Username is the login name; empty means the address of the mailbox. Set it
	// when the mailbox that receives replies is a different account.
	Username string `json:"username,omitempty"`
	// SSL selects implicit TLS; nil means auto by port: 993 → true, others → false (STARTTLS).
	SSL *bool `json:"ssl"`
}

// LoginName returns the name to log in with: the username, or the address of
// the mailbox when the username is not set.
func (c ImapConfig) LoginName(address string) string {
	if c.Username != "" {
		return c.Username
	}
	return address
}

// MailboxConfig maps the settings and the resolved password to the connection
// data of the mailbox client; address is the account the login name falls back to.
func (c ImapConfig) MailboxConfig(address, password string) mailbox.Config {
	return mailbox.Config{
		Host:     c.Host,
		Port:     c.Port,
		Username: c.LoginName(address),
		Password: password,
		SSL:      c.SSL,
	}
}

// ReplyConfig is the reply-driven research feature: a user replies to a pushed
// report by email, the reply is received from the mailbox, researched in depth
// and answered in the same thread. It requires the email channel to be on.
type ReplyConfig struct {
	// Enabled turns the feature on.
	Enabled bool `json:"enabled"`
	// PollIntervalSec is the interval between inbox polls; 0 means the default.
	PollIntervalSec int `json:"poll_interval_sec"`
	// MaxStep is the agent loop budget of one research run; 0 means the default.
	MaxStep int `json:"max_step"`
	// ReplyTo is the address replies should be sent to when it differs from the
	// sender address; empty means no Reply-To header. Set it together with
	// Imap.Username when the mailbox that receives replies is another account.
	ReplyTo string `json:"reply_to,omitempty"`
}

// Defaults and bounds of the email channel.
const (
	// DefaultSMTPPort is the SMTP port used when none is configured (implicit TLS).
	DefaultSMTPPort = 465
	// DefaultIMAPPort is the IMAP port used when none is configured (implicit TLS).
	DefaultIMAPPort = 993
	// DefaultReplyPollIntervalSec is the inbox poll interval used when none is configured.
	DefaultReplyPollIntervalSec = 60
	// MinReplyPollIntervalSec is the shortest poll interval accepted.
	MinReplyPollIntervalSec = 15
	// DefaultReplyMaxStep is the research step budget used when none is configured.
	DefaultReplyMaxStep = 30
	// MaxReplyMaxStep is the largest research step budget accepted.
	MaxReplyMaxStep = 100
)

// FillDefaults fills the defaults of the email channel and prefills the servers
// of a recognized provider. Only empty fields are touched, so servers entered
// by hand are kept. It is exported for the settings connectivity test, which
// runs on form values that were never saved and so never finalized.
func (e *EmailConfig) FillDefaults() {
	if p, ok := mailbox.PresetFor(e.Address); ok {
		if e.Smtp.Host == "" {
			e.Smtp.Host, e.Smtp.Port = p.SMTP.Host, p.SMTP.Port
		}
		if e.Imap.Host == "" {
			e.Imap.Host, e.Imap.Port = p.IMAP.Host, p.IMAP.Port
		}
	}
	if e.Smtp.Port == 0 {
		e.Smtp.Port = DefaultSMTPPort
	}
	if e.Imap.Port == 0 {
		e.Imap.Port = DefaultIMAPPort
	}
	if e.Reply.PollIntervalSec == 0 {
		e.Reply.PollIntervalSec = DefaultReplyPollIntervalSec
	}
	if e.Reply.MaxStep == 0 {
		e.Reply.MaxStep = DefaultReplyMaxStep
	}
}

// Validate checks the email channel. A disabled channel is valid as it is (its
// settings are kept for when it is turned on), except that reply research
// cannot run without it.
func (e EmailConfig) Validate() error {
	if e.Reply.Enabled && !e.Enabled {
		return errors.New("email.reply.enabled requires email.enabled: only real email can be replied to")
	}
	if !e.Enabled {
		return nil
	}
	// A bare address is required: the same string is the login name by default.
	if addr, err := mail.ParseAddress(e.Address); err != nil || addr.Address != e.Address {
		return fmt.Errorf("email.address must be a single address, got %q", e.Address)
	}
	if e.Smtp.Host == "" {
		return errors.New("email.smtp.host is required when email.enabled is set (it is prefilled from a known provider domain)")
	}
	if e.Smtp.Port < 1 || e.Smtp.Port > 65535 {
		return fmt.Errorf("email.smtp.port must be a valid port, got %d", e.Smtp.Port)
	}
	if !e.Reply.Enabled {
		return nil
	}
	if e.Imap.Host == "" {
		return errors.New("email.imap.host is required when email.reply.enabled is set (it is prefilled from a known provider domain)")
	}
	if e.Imap.Port < 1 || e.Imap.Port > 65535 {
		return fmt.Errorf("email.imap.port must be a valid port, got %d", e.Imap.Port)
	}
	if e.Reply.PollIntervalSec < MinReplyPollIntervalSec {
		return fmt.Errorf("email.reply.poll_interval_sec must be >= %d, got %d", MinReplyPollIntervalSec, e.Reply.PollIntervalSec)
	}
	if e.Reply.MaxStep < 1 || e.Reply.MaxStep > MaxReplyMaxStep {
		return fmt.Errorf("email.reply.max_step must be between 1 and %d, got %d", MaxReplyMaxStep, e.Reply.MaxStep)
	}
	if e.Reply.ReplyTo != "" {
		if _, err := mail.ParseAddress(e.Reply.ReplyTo); err != nil {
			return fmt.Errorf("email.reply.reply_to is not a valid address %q: %w", e.Reply.ReplyTo, err)
		}
	}
	return nil
}

// DefaultSpaceName 是产物空间的缺省空间名(旧库包装与空配置回填时使用)。
const DefaultSpaceName = "默认空间"

// StorageConfig 是产物空间全局配置:可同时配置多个空间,订阅按名引用其中之一。
type StorageConfig struct {
	// Spaces 是产物空间列表。
	Spaces []StorageSpace `json:"spaces"`

	// 以下扁平字段为旧库单空间 JSON 的兼容读取(omitempty:序列化时不输出;
	// 加载后由 finalize 包装进 Spaces 并清空),新配置不应再写入这些字段。
	Type       string      `json:"type,omitempty"`
	Path       string      `json:"path,omitempty"`
	PeriodDays int         `json:"period_days,omitempty"`
	MaxDirs    int         `json:"max_dirs,omitempty"`
	SFTP       StorageSFTP `json:"sftp,omitempty"`
	FTP        StorageFTP  `json:"ftp,omitempty"`
}

// StorageSpace 是一个产物空间配置(存储驱动 + 分桶保留策略)。
type StorageSpace struct {
	// Name 是空间唯一标识,供订阅引用。
	Name string `json:"name"`
	// Type 是存储驱动类型:local(本地磁盘)/ sftp / ftp。
	Type string `json:"type"`
	// Path 是产物路径(页面配置,相对存储根目录;空为根目录)。
	// 本地磁盘实际路径 = 引导配置 storage.base_dir(绝对路径) + 本路径。
	Path string `json:"path"`
	// PeriodDays 是分桶周期:每 m 天的产物保存到同一个子目录(以周期起始日期命名)。
	PeriodDays int `json:"period_days"`
	// MaxDirs 是最多保留的分桶子目录数,超出自动删除最旧的。
	MaxDirs int `json:"max_dirs"`
	// SFTP 是 type=sftp 时的连接配置。
	SFTP StorageSFTP `json:"sftp"`
	// FTP 是 type=ftp 时的连接配置。
	FTP StorageFTP `json:"ftp"`
}

// StorageSFTP 是 SFTP 驱动配置。
type StorageSFTP struct {
	// Host 是 SFTP 服务地址。
	Host string `json:"host"`
	// Port 是端口;0 取默认 22。
	Port int `json:"port"`
	// Username 是登录用户名。
	Username string `json:"username"`
	// KeyPath 是私钥文件路径(可选,与密码二选一或并存)。
	KeyPath string `json:"key_path"`
	// HostKey 是期望的远端公钥(authorized_keys 单行格式;空则不校验指纹)。
	HostKey string `json:"host_key"`
	// BaseDir 是远端基础目录(空为登录目录)。
	BaseDir string `json:"base_dir"`
}

// StorageFTP 是 FTP 驱动配置。
type StorageFTP struct {
	// Host 是 FTP 服务地址。
	Host string `json:"host"`
	// Port 是端口;0 取默认 21。
	Port int `json:"port"`
	// Username 是登录用户名(空按匿名)。
	Username string `json:"username"`
	// BaseDir 是远端基础目录(空为登录目录)。
	BaseDir string `json:"base_dir"`
	// TLS 是否使用 FTPS(显式 TLS)。
	TLS bool `json:"tls"`
}

// 产物空间存储驱动类型。
const (
	StorageTypeLocal = "local"
	StorageTypeSFTP  = "sftp"
	StorageTypeFTP   = "ftp"
)

// finalize 补齐产物空间配置:旧库单空间扁平 JSON 包装为一个空间;无任何空间时
// 回填一个本地默认空间(与旧版"缺省补 local"行为一致);逐空间补缺省值。
// 兼容扁平字段在包装后清空,持久化时只保留 Spaces 列表。
func (s *StorageConfig) finalize() {
	if len(s.Spaces) == 0 && s.hasLegacy() {
		s.Spaces = []StorageSpace{{
			Name:       DefaultSpaceName,
			Type:       s.Type,
			Path:       s.Path,
			PeriodDays: s.PeriodDays,
			MaxDirs:    s.MaxDirs,
			SFTP:       s.SFTP,
			FTP:        s.FTP,
		}}
	}
	s.Type, s.Path, s.PeriodDays, s.MaxDirs = "", "", 0, 0
	s.SFTP, s.FTP = StorageSFTP{}, StorageFTP{}
	if len(s.Spaces) == 0 {
		s.Spaces = []StorageSpace{{Name: DefaultSpaceName, Type: StorageTypeLocal}}
	}
	for i := range s.Spaces {
		s.Spaces[i].finalize()
	}
}

// hasLegacy 判断是否存在旧库单空间扁平配置(非零即视为有)。
func (s *StorageConfig) hasLegacy() bool {
	return s.Type != "" || s.Path != "" || s.PeriodDays > 0 || s.MaxDirs > 0
}

// finalize 补齐单个产物空间的缺省值:类型缺省 local,分桶参数缺省 1 天 / 30 个。
func (s *StorageSpace) finalize() {
	if s.Type == "" {
		s.Type = StorageTypeLocal
	}
	if s.PeriodDays < 1 {
		s.PeriodDays = 1
	}
	if s.MaxDirs < 1 {
		s.MaxDirs = 30
	}
}

// Validate 校验产物空间全局配置。
func (s *StorageConfig) Validate() error {
	if len(s.Spaces) == 0 {
		return fmt.Errorf("storage.spaces 不能为空:请至少配置一个产物空间")
	}
	if err := validateUnique(spaceNames(s.Spaces), "storage.space"); err != nil {
		return err
	}
	for i := range s.Spaces {
		if err := s.Spaces[i].Validate(); err != nil {
			return err
		}
	}
	return nil
}

// Validate 校验单个产物空间配置。
func (s *StorageSpace) Validate() error {
	if s.Name == "" {
		return fmt.Errorf("storage.space.name 不能为空")
	}
	switch s.Type {
	case StorageTypeLocal, StorageTypeSFTP, StorageTypeFTP:
	default:
		return fmt.Errorf("产物空间 %q 的 type 仅支持 local / sftp / ftp,当前为 %q", s.Name, s.Type)
	}
	if _, err := storage.CleanRel(s.Path); err != nil {
		return fmt.Errorf("产物空间 %q 的 path 不合法: %w", s.Name, err)
	}
	if s.PeriodDays < 1 {
		return fmt.Errorf("产物空间 %q 的 period_days 必须 >= 1,当前为 %d", s.Name, s.PeriodDays)
	}
	if s.MaxDirs < 1 {
		return fmt.Errorf("产物空间 %q 的 max_dirs 必须 >= 1,当前为 %d", s.Name, s.MaxDirs)
	}
	if s.Type == StorageTypeSFTP && s.SFTP.Host == "" {
		return fmt.Errorf("产物空间 %q(type=sftp)必须配置 sftp.host", s.Name)
	}
	if s.Type == StorageTypeFTP && s.FTP.Host == "" {
		return fmt.Errorf("产物空间 %q(type=ftp)必须配置 ftp.host", s.Name)
	}
	return nil
}

// 搜索服务提供方类型与内置默认地址:取值定义在 pkg/search,这里是配置层的引用名。
const (
	SearchProviderDeepSeek = search.TypeDeepSeek
	DefaultSearchBaseURL   = search.DefaultDeepSeekBaseURL
)

// SearchProviderConfig is one endpoint of the search service.
type SearchProviderConfig struct {
	// Name is the stable identifier of the endpoint within the list. The service
	// generates it when the endpoint is first saved and never shows it in the UI;
	// the key of the endpoint is stored as search.<name>.api_key, so removing or
	// reordering other endpoints never moves a key to a different endpoint.
	Name string `json:"name,omitempty"`
	// Type 是提供方类型,当前仅支持 deepseek。
	Type string `json:"type"`
	// BaseURL 是提供方 API 根地址。
	BaseURL string `json:"base_url"`
}

// providerNamePattern limits the identifier of an endpoint: it becomes part of
// a secret name (search.<name>.api_key).
const providerNamePattern = `^[a-z0-9][a-z0-9._-]{0,63}$`

var providerNameRe = regexp.MustCompile(providerNamePattern)

// SearchConfig 是网页搜索服务配置:提供方按顺序回退(前一个出错时尝试下一个)。
type SearchConfig struct {
	// Providers 是提供方列表,顺序即回退顺序。
	Providers []SearchProviderConfig `json:"providers"`
}

// finalize backfills the built-in default when no endpoint is configured (one
// DeepSeek endpoint) and generates the identifier of endpoints that have none
// (endpoints stored before identifiers existed). The identifier derives from
// the type: the first deepseek endpoint is "deepseek", so its key name
// search.deepseek.api_key is the one the old type-keyed scheme stored, and
// existing keys keep working after the upgrade.
func (s *SearchConfig) finalize() {
	if len(s.Providers) == 0 {
		s.Providers = []SearchProviderConfig{{
			Type:    SearchProviderDeepSeek,
			BaseURL: DefaultSearchBaseURL,
		}}
	}
	taken := make(map[string]bool, len(s.Providers))
	for _, p := range s.Providers {
		if p.Name != "" {
			taken[p.Name] = true
		}
	}
	for i := range s.Providers {
		if s.Providers[i].Name == "" {
			s.Providers[i].Name = nextProviderName(s.Providers[i].Type, taken)
		}
	}
}

// nextProviderName returns the first free identifier derived from base: base
// itself, then base-2, base-3 and so on. A base that cannot be used (empty or
// outside the pattern) falls back to "provider"; Validate reports the type.
func nextProviderName(base string, taken map[string]bool) string {
	if !providerNameRe.MatchString(base) {
		base = "provider"
	}
	for n := 1; ; n++ {
		name := base
		if n > 1 {
			name = fmt.Sprintf("%s-%d", base, n)
		}
		if !taken[name] {
			taken[name] = true
			return name
		}
	}
}

// Validate 校验搜索服务配置。
func (s SearchConfig) Validate() error {
	if len(s.Providers) == 0 {
		return fmt.Errorf("search.providers 不能为空:请至少配置一个搜索服务提供方")
	}
	seen := make(map[string]bool, len(s.Providers))
	for i, p := range s.Providers {
		if err := p.Validate(); err != nil {
			return fmt.Errorf("search.providers[%d]: %w", i, err)
		}
		// An empty name means "not assigned yet" (Finalize assigns it); a set
		// name must be usable in a secret name and unique within the list.
		if p.Name == "" {
			continue
		}
		if !providerNameRe.MatchString(p.Name) {
			return fmt.Errorf("search.providers[%d].name %q must match %s", i, p.Name, providerNamePattern)
		}
		if seen[p.Name] {
			return fmt.Errorf("search.providers[%d].name %q is already used by another provider", i, p.Name)
		}
		seen[p.Name] = true
	}
	return nil
}

// Validate 校验单个搜索服务提供方。
func (p SearchProviderConfig) Validate() error {
	if !search.ValidType(p.Type) {
		return fmt.Errorf("type 仅支持 %s,当前为 %q", SearchProviderDeepSeek, p.Type)
	}
	if !strings.Contains(p.BaseURL, "://") {
		return fmt.Errorf("base_url 必须是完整的 API 根地址(含协议),当前为 %q", p.BaseURL)
	}
	return nil
}

// RuntimeConfig 是运行参数。
type RuntimeConfig struct {
	// Timezone 是定时调度使用的时区(IANA 名称,如 Asia/Shanghai);空表示系统本地时区。
	Timezone string `json:"timezone,omitempty"`
}

// Validate 校验运行参数。
func (r RuntimeConfig) Validate() error {
	if r.Timezone == "" {
		return nil
	}
	if _, err := time.LoadLocation(r.Timezone); err != nil {
		return fmt.Errorf("runtime.timezone 不是合法的时区名称 %q: %v", r.Timezone, err)
	}
	return nil
}

// Validate 检查配置合法性,返回发现的第一个问题。
// 数据库内容由 migrate 内置种子与 Web 界面维护,这里只校验不填充默认值。
func (c *Config) Validate() error {
	if len(c.Topics) == 0 {
		return fmt.Errorf("topics 不能为空:请至少定义一个主题(一段 prompt)")
	}
	if len(c.Targets) == 0 {
		return fmt.Errorf("targets 不能为空:请至少配置一个推送目标")
	}

	if err := validateUnique(topicNames(c.Topics), "topic"); err != nil {
		return err
	}
	for _, t := range c.Topics {
		if t.Name == "" {
			return fmt.Errorf("topic.name 不能为空")
		}
		if t.Prompt == "" {
			return fmt.Errorf("topic %q 的 prompt 不能为空:主题必须是一段 prompt", t.Name)
		}
	}

	if err := validateUnique(targetNames(c.Targets), "target"); err != nil {
		return err
	}
	for _, t := range c.Targets {
		if t.Name == "" {
			return fmt.Errorf("target.name 不能为空")
		}
		switch t.Type {
		case "email":
			if t.To == "" {
				return fmt.Errorf("target %q(type=email)缺少 to:收件邮箱", t.Name)
			}
		default:
			return fmt.Errorf("target %q 的 type 仅支持 email,当前为 %q", t.Name, t.Type)
		}
	}

	// 订阅:允许为空(全部退订是合法状态);名称唯一,主题/推送目标/产物空间引用必须完整。
	// 订阅与主题多对多:同一主题可被多个订阅引用。
	if err := validateUnique(subscriptionNames(c.Subscriptions), "subscription"); err != nil {
		return err
	}
	spaces := spaceSet(c.Storage.Spaces)
	topics := topicSet(c.Topics)
	targets := targetSet(c.Targets)
	for _, s := range c.Subscriptions {
		if len(s.Topics) == 0 {
			return fmt.Errorf("订阅 %q 未关联任何主题", s.Name)
		}
		seenTopic := map[string]struct{}{}
		for _, ref := range s.Topics {
			if _, ok := topics[ref]; !ok {
				return fmt.Errorf("订阅 %q 引用了不存在的 topic %q", s.Name, ref)
			}
			if _, dup := seenTopic[ref]; dup {
				return fmt.Errorf("订阅 %q 的 topics 中 %q 重复", s.Name, ref)
			}
			seenTopic[ref] = struct{}{}
		}
		if s.Synthesis == "" {
			return fmt.Errorf("订阅 %q 的 synthesis 不能为空:多主题报告需合成提示词合并", s.Name)
		}
		if len(s.Targets) == 0 {
			return fmt.Errorf("订阅 %q 未配置任何 targets", s.Name)
		}
		seen := map[string]struct{}{}
		for _, ref := range s.Targets {
			if _, ok := targets[ref]; !ok {
				return fmt.Errorf("订阅 %q 引用了不存在的 target %q", s.Name, ref)
			}
			if _, dup := seen[ref]; dup {
				return fmt.Errorf("订阅 %q 的 targets 中 %q 重复", s.Name, ref)
			}
			seen[ref] = struct{}{}
		}
		if s.Space != "" {
			if _, ok := spaces[s.Space]; !ok {
				return fmt.Errorf("订阅 %q 引用了不存在的产物空间 %q", s.Name, s.Space)
			}
		}
		if _, err := cron.ParseStandard(s.Cron); err != nil {
			return fmt.Errorf("订阅 %q 的 cron 表达式 %q 不合法: %v", s.Name, s.Cron, err)
		}
	}

	// 模型服务:零值会让 agent 在任务执行时才失败,这里显式拦截
	if c.LLM.BaseURL == "" {
		return fmt.Errorf("llm.base_url 不能为空:OpenAI 兼容 API 根地址")
	}
	if c.LLM.Model == "" {
		return fmt.Errorf("llm.model 不能为空:模型名")
	}
	if c.LLM.TimeoutSec <= 0 {
		return fmt.Errorf("llm.timeout_sec 必须大于 0")
	}
	if c.LLM.MaxStep <= 0 {
		return fmt.Errorf("llm.max_step 必须大于 0")
	}
	if err := c.LLM.ValidateThinking(); err != nil {
		return err
	}

	if err := c.Storage.Validate(); err != nil {
		return err
	}
	if err := c.Search.Validate(); err != nil {
		return err
	}
	// Delivery channels: at least one must be on for a report to reach anyone;
	// the rest is checked by the channel itself.
	if !c.Inbox.Enabled && !c.Email.Enabled {
		return errors.New("at least one delivery channel (inbox or email) must be enabled")
	}
	if err := c.Email.Validate(); err != nil {
		return err
	}
	return c.Runtime.Validate()
}

// ValidateThinking 校验思考模式配置:取值必须是协议认可的枚举;effort 只在开启思考时有意义。
func (l LLMConfig) ValidateThinking() error {
	switch l.Thinking {
	case "", ThinkingEnabled, ThinkingDisabled:
	default:
		return fmt.Errorf("llm.thinking 仅支持 %s / %s,当前为 %q", ThinkingEnabled, ThinkingDisabled, l.Thinking)
	}
	switch l.ReasoningEffort {
	case "", "low", "high", "max":
	default:
		return fmt.Errorf("llm.reasoning_effort 仅支持 low / high / max,当前为 %q", l.ReasoningEffort)
	}
	if l.ReasoningEffort != "" && l.Thinking != ThinkingEnabled {
		return fmt.Errorf("llm.reasoning_effort 只在 llm.thinking 为 %s 时生效", ThinkingEnabled)
	}
	return nil
}

// TopicByName 按名称查找主题,找不到返回 nil。
func (c *Config) TopicByName(name string) *Topic {
	for i := range c.Topics {
		if c.Topics[i].Name == name {
			return &c.Topics[i]
		}
	}
	return nil
}

// TargetByName 按名称查找推送目标,找不到返回 nil。
func (c *Config) TargetByName(name string) *Target {
	for i := range c.Targets {
		if c.Targets[i].Name == name {
			return &c.Targets[i]
		}
	}
	return nil
}

// SubscriptionByName 按名称查找订阅,找不到返回 nil。
func (c *Config) SubscriptionByName(name string) *Subscription {
	for i := range c.Subscriptions {
		if c.Subscriptions[i].Name == name {
			return &c.Subscriptions[i]
		}
	}
	return nil
}

// ---- 名称辅助 ----

func topicNames(ts []Topic) []string {
	out := make([]string, len(ts))
	for i, t := range ts {
		out[i] = t.Name
	}
	return out
}

func targetNames(ts []Target) []string {
	out := make([]string, len(ts))
	for i, t := range ts {
		out[i] = t.Name
	}
	return out
}

func subscriptionNames(ss []Subscription) []string {
	out := make([]string, len(ss))
	for i, s := range ss {
		out[i] = s.Name
	}
	return out
}

func spaceNames(ss []StorageSpace) []string {
	out := make([]string, len(ss))
	for i, s := range ss {
		out[i] = s.Name
	}
	return out
}

func spaceSet(ss []StorageSpace) map[string]struct{} {
	m := make(map[string]struct{}, len(ss))
	for _, s := range ss {
		m[s.Name] = struct{}{}
	}
	return m
}

func topicSet(ts []Topic) map[string]struct{} {
	m := make(map[string]struct{}, len(ts))
	for _, t := range ts {
		m[t.Name] = struct{}{}
	}
	return m
}

func targetSet(ts []Target) map[string]struct{} {
	m := make(map[string]struct{}, len(ts))
	for _, t := range ts {
		m[t.Name] = struct{}{}
	}
	return m
}

// validateUnique 检查名称列表无重复、无空名。
func validateUnique(names []string, kind string) error {
	seen := map[string]struct{}{}
	for _, n := range names {
		if n == "" {
			return fmt.Errorf("%s.name 不能为空", kind)
		}
		if _, ok := seen[n]; ok {
			return fmt.Errorf("%s 名字重复: %q", kind, n)
		}
		seen[n] = struct{}{}
	}
	return nil
}
