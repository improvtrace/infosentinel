package mailbox

import "strings"

// Server is one mail server: a host and the port to use with it.
type Server struct {
	Host string `json:"host"`
	Port int    `json:"port"`
}

// Preset holds the servers of one mailbox provider. TLS follows the port, as
// everywhere else in the service: 465 and 993 are implicit TLS, 587 is STARTTLS.
type Preset struct {
	// Name is the provider, shown next to a recognized address in the settings page.
	Name string `json:"name"`
	SMTP Server `json:"smtp"`
	IMAP Server `json:"imap"`
}

// preset builds the entry of a provider whose servers follow the usual pattern.
func preset(name, smtpHost string, smtpPort int, imapHost string, imapPort int) Preset {
	return Preset{
		Name: name,
		SMTP: Server{Host: smtpHost, Port: smtpPort},
		IMAP: Server{Host: imapHost, Port: imapPort},
	}
}

// presets maps the domain of a mailbox address to its provider. Only the exact
// domain matches: mailboxes on a custom domain of an enterprise provider are not
// recognized and their servers are entered by hand. Microsoft accounts are left
// out on purpose: they no longer accept password login on SMTP or IMAP, which
// the service relies on.
var presets = map[string]Preset{
	"qq.com":          preset("QQ 邮箱", "smtp.qq.com", 465, "imap.qq.com", 993),
	"foxmail.com":     preset("QQ 邮箱", "smtp.qq.com", 465, "imap.qq.com", 993),
	"vip.qq.com":      preset("QQ 邮箱", "smtp.qq.com", 465, "imap.qq.com", 993),
	"163.com":         preset("网易 163 邮箱", "smtp.163.com", 465, "imap.163.com", 993),
	"126.com":         preset("网易 126 邮箱", "smtp.126.com", 465, "imap.126.com", 993),
	"yeah.net":        preset("网易 yeah.net 邮箱", "smtp.yeah.net", 465, "imap.yeah.net", 993),
	"188.com":         preset("网易 188 邮箱", "smtp.188.com", 465, "imap.188.com", 993),
	"exmail.qq.com":   preset("腾讯企业邮箱", "smtp.exmail.qq.com", 465, "imap.exmail.qq.com", 993),
	"aliyun.com":      preset("阿里云邮箱", "smtp.aliyun.com", 465, "imap.aliyun.com", 993),
	"qiye.aliyun.com": preset("阿里企业邮箱", "smtp.qiye.aliyun.com", 465, "imap.qiye.aliyun.com", 993),
	"139.com":         preset("中国移动 139 邮箱", "smtp.139.com", 465, "imap.139.com", 993),
	"189.cn":          preset("中国电信 189 邮箱", "smtp.189.cn", 465, "imap.189.cn", 993),
	"sina.com":        preset("新浪邮箱", "smtp.sina.com", 465, "imap.sina.com", 993),
	"sina.cn":         preset("新浪邮箱", "smtp.sina.cn", 465, "imap.sina.cn", 993),
	"gmail.com":       preset("Gmail", "smtp.gmail.com", 465, "imap.gmail.com", 993),
	"googlemail.com":  preset("Gmail", "smtp.gmail.com", 465, "imap.gmail.com", 993),
	"icloud.com":      preset("iCloud 邮箱", "smtp.mail.me.com", 587, "imap.mail.me.com", 993),
	"me.com":          preset("iCloud 邮箱", "smtp.mail.me.com", 587, "imap.mail.me.com", 993),
	"mac.com":         preset("iCloud 邮箱", "smtp.mail.me.com", 587, "imap.mail.me.com", 993),
}

// PresetFor returns the servers of the provider the address belongs to. The
// match is on the exact domain of the address, case-insensitive; an address
// without an @, or one on an unknown domain, has no preset.
func PresetFor(address string) (Preset, bool) {
	at := strings.LastIndex(address, "@")
	if at < 0 {
		return Preset{}, false
	}
	p, ok := presets[strings.ToLower(address[at+1:])]
	return p, ok
}

// Presets returns the whole table keyed by domain, for the settings page to
// prefill the servers of an address as it is typed. Callers must not modify it.
func Presets() map[string]Preset {
	return presets
}
