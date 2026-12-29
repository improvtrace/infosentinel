package mailbox

import "testing"

func TestPresetFor(t *testing.T) {
	cases := []struct {
		name    string
		address string
		want    string // the provider name; empty means no preset
		smtp    Server
		imap    Server
	}{
		{"qq", "bot@qq.com", "QQ 邮箱", Server{"smtp.qq.com", 465}, Server{"imap.qq.com", 993}},
		{"domain case is ignored", "Bot@QQ.com", "QQ 邮箱", Server{"smtp.qq.com", 465}, Server{"imap.qq.com", 993}},
		{"163", "a@163.com", "网易 163 邮箱", Server{"smtp.163.com", 465}, Server{"imap.163.com", 993}},
		{"tencent enterprise", "a@exmail.qq.com", "腾讯企业邮箱", Server{"smtp.exmail.qq.com", 465}, Server{"imap.exmail.qq.com", 993}},
		{"aliyun enterprise", "a@qiye.aliyun.com", "阿里企业邮箱", Server{"smtp.qiye.aliyun.com", 465}, Server{"imap.qiye.aliyun.com", 993}},
		{"gmail", "a@gmail.com", "Gmail", Server{"smtp.gmail.com", 465}, Server{"imap.gmail.com", 993}},
		{"icloud uses STARTTLS on SMTP", "a@icloud.com", "iCloud 邮箱", Server{"smtp.mail.me.com", 587}, Server{"imap.mail.me.com", 993}},
		{"a subdomain is not matched", "a@mail.qq.com", "", Server{}, Server{}},
		{"a custom domain is not matched", "a@example.com", "", Server{}, Server{}},
		{"no at sign", "bot", "", Server{}, Server{}},
		{"microsoft accounts are not preset", "a@outlook.com", "", Server{}, Server{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, ok := PresetFor(tc.address)
			if tc.want == "" {
				if ok {
					t.Fatalf("PresetFor(%q) = %+v, want no preset", tc.address, p)
				}
				return
			}
			if !ok {
				t.Fatalf("PresetFor(%q) has no preset, want %q", tc.address, tc.want)
			}
			if p.Name != tc.want || p.SMTP != tc.smtp || p.IMAP != tc.imap {
				t.Errorf("PresetFor(%q) = %+v, want %q %v %v", tc.address, p, tc.want, tc.smtp, tc.imap)
			}
		})
	}
}

func TestPresetsAreWellFormed(t *testing.T) {
	// Every entry must resolve to itself and name the ports of its TLS mode.
	for domain, p := range Presets() {
		got, ok := PresetFor("x@" + domain)
		if !ok || got != p {
			t.Errorf("domain %q does not resolve to its own preset: %+v, %v", domain, got, ok)
		}
		if p.Name == "" || p.SMTP.Host == "" || p.IMAP.Host == "" {
			t.Errorf("domain %q has an incomplete preset: %+v", domain, p)
		}
		if p.SMTP.Port != 465 && p.SMTP.Port != 587 {
			t.Errorf("domain %q: SMTP port %d is neither 465 nor 587", domain, p.SMTP.Port)
		}
		if p.IMAP.Port != 993 {
			t.Errorf("domain %q: IMAP port %d is not 993", domain, p.IMAP.Port)
		}
	}
}
