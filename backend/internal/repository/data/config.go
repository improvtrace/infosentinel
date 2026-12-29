package data

import (
	"context"
	"errors"
	"fmt"

	"github.com/tomasgdl/infosentinel/backend/internal/repository"
)

// 设置段 key 常量。
const (
	settingLLM     = "llm"
	settingServer  = "server"
	settingStorage = "storage"
	settingSearch  = "search"
	settingRuntime = "runtime"
	// The delivery channels. legacyMailerKey is the row as stored before delivery
	// was split into channels.
	settingInbox    = "inbox"
	settingEmail    = "email"
	legacyMailerKey = "mailer"
)

// legacyMailer is the "mailer" settings row as stored before delivery was split
// into channels: one global delivery type plus the SMTP account.
type legacyMailer struct {
	Type string `json:"type"`
	Smtp struct {
		Host     string `json:"host"`
		Port     int    `json:"port"`
		Username string `json:"username"`
		From     string `json:"from"`
		SSL      *bool  `json:"ssl"`
	} `json:"smtp"`
}

// mapLegacyMailer maps the old mailer row onto the delivery channels: an SMTP
// account with type smtp becomes the email channel, turned on. Both old delivery
// types wrote an in-app copy to the artifact space, so the inbox channel is on
// either way.
func mapLegacyMailer(cfg *repository.Config, lm legacyMailer) {
	cfg.Email = repository.EmailConfig{
		Enabled: lm.Type == "smtp",
		Address: lm.Smtp.From,
		Smtp: repository.SmtpConfig{
			Host:     lm.Smtp.Host,
			Port:     lm.Smtp.Port,
			Username: lm.Smtp.Username,
			SSL:      lm.Smtp.SSL,
		},
	}
	cfg.Inbox.Enabled = true
}

// LoadConfig 实现 repository.ConfigRepository:从各表组装完整配置并校验。
func (d *Data) LoadConfig(ctx context.Context) (*repository.Config, error) {
	cfg := &repository.Config{}

	// 全局设置段(缺省时保持空值,由 Finalize 填默认)
	for key, dst := range map[string]any{
		settingLLM:     &cfg.LLM,
		settingServer:  &cfg.Server,
		settingStorage: &cfg.Storage,
		settingSearch:  &cfg.Search,
		settingRuntime: &cfg.Runtime,
	} {
		err := d.GetSetting(ctx, key, dst)
		if err != nil && err != repository.ErrNotFound {
			return nil, err
		}
	}

	// The email channel. A database from before the channels were split has no
	// "email" row but a "mailer" row: the old row is mapped onto the channels
	// until the new section is saved.
	err := d.GetSetting(ctx, settingEmail, &cfg.Email)
	switch {
	case err == nil:
	case errors.Is(err, repository.ErrNotFound):
		var legacy legacyMailer
		if err := d.GetSetting(ctx, legacyMailerKey, &legacy); err == nil {
			mapLegacyMailer(cfg, legacy)
		} else if !errors.Is(err, repository.ErrNotFound) {
			return nil, err
		}
	default:
		return nil, err
	}

	// The inbox channel is on unless it was saved as off: every database from
	// before the split delivered reports to the artifact space.
	if err := d.GetSetting(ctx, settingInbox, &cfg.Inbox); err != nil {
		if !errors.Is(err, repository.ErrNotFound) {
			return nil, err
		}
		cfg.Inbox.Enabled = true
	}

	if cfg.Topics, err = d.ListTopics(ctx); err != nil {
		return nil, err
	}
	if cfg.Targets, err = d.ListTargets(ctx); err != nil {
		return nil, err
	}
	if cfg.Subscriptions, err = d.ListSubscriptions(ctx); err != nil {
		return nil, err
	}

	if err := cfg.Finalize(); err != nil {
		return nil, fmt.Errorf("数据库配置不合法: %w", err)
	}
	return cfg, nil
}

var _ repository.ConfigRepository = (*Data)(nil)
