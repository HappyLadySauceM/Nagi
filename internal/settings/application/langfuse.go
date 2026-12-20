package application

import (
	"errors"
	"strings"
	"unicode"

	settingsdomain "github.com/HappyLadySauceM/Nagi/internal/settings/domain"
)

// LangfuseCredentialEdit carries the write-only project secret separately from settings.
// LangfuseCredentialEdit 将只写的项目密钥与系统设置分开传递。
type LangfuseCredentialEdit struct {
	SecretKey *string
	Clear     bool
}

func (s *Service) replaceLangfuse(incoming *settingsdomain.Settings, current *settingsdomain.Langfuse, edit LangfuseCredentialEdit) error {
	key := ""
	if edit.SecretKey != nil {
		key = strings.TrimSpace(*edit.SecretKey)
	}
	if incoming.Langfuse == nil {
		incoming.Langfuse = current
	}
	if incoming.Langfuse == nil && key == "" && !edit.Clear {
		return nil
	}
	if incoming.Langfuse == nil {
		return invalidLangfuseSecret("请先配置追踪设置")
	}
	tracing := *incoming.Langfuse
	tracing.Secret = ""
	tracing.SecretKeyConfigured = false
	if edit.Clear && (key != "" || tracing.Enabled) {
		return invalidLangfuseSecret("请关闭追踪并留空项目密钥后再清除")
	}
	if strings.IndexFunc(key, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return invalidLangfuseSecret("请输入有效的项目密钥")
	}
	if key != "" {
		if s.cipher == nil {
			return errors.New("tracing credentials unavailable")
		}
		secret, err := s.cipher.Seal(key)
		if err != nil || secret == "" {
			return errors.New("unable to encrypt tracing credential")
		}
		tracing.Secret = secret
	} else if !edit.Clear && current != nil && current.Secret != "" {
		if tracing.Origin() != current.Origin() {
			return invalidLangfuseSecret("更换追踪服务来源时请重新输入或清除项目密钥")
		}
		tracing.Secret = current.Secret
	}
	incoming.Langfuse = &tracing
	return nil
}

func invalidLangfuseSecret(message string) error {
	return &settingsdomain.ValidationError{Fields: map[string]string{"LangfuseSecretKey": message}}
}

// LangfuseConfig returns nil when tracing is unconfigured. An enabled override requires its own decryptable key.
// LangfuseConfig 用 nil 表示尚未配置。已启用的系统设置必须有自己的可解密密钥。
func (s *Service) LangfuseConfig() (config *settingsdomain.Langfuse, secretKey string, err error) {
	stored := s.provider.Current().Settings.Langfuse
	if stored == nil {
		return nil, "", nil
	}
	tracing := *stored
	tracing.SecretKeyConfigured = stored.Secret != ""
	tracing.Secret = ""
	if !tracing.Enabled {
		return &tracing, "", nil
	}
	if s.cipher == nil || stored.Secret == "" {
		return &tracing, "", errors.New("tracing credential unavailable")
	}
	key, err := s.cipher.Open(stored.Secret)
	if err != nil || key == "" {
		return &tracing, "", errors.New("unable to decrypt tracing credential")
	}
	return &tracing, key, nil
}
