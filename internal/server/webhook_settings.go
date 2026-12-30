package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"

	"emby-go/internal/config"
	"emby-go/internal/store"
	"emby-go/internal/webhook"
)

// R3：多目标 Webhook 的 v2 配置。settings 表仍是唯一持久层；v2 一旦存在就
// 完全权威（包括 targets:[]），损坏时关闭投递而不是回落旧地址。
const (
	settingWebhookV1      = "webhook.config.v1"
	settingWebhookV2      = "webhook.config.v2"
	legacyWebhookTargetID = "wh_legacy"
)

type webhookTargetsConfig struct {
	Version int              `json:"version"`
	Targets []webhook.Target `json:"targets"`
}

func legacyWebhookTargetSpec(cfg config.WebhookConfig) webhook.Target {
	// 旧空事件仍只代表删除事件，不能迁移成全事件。
	if len(cfg.Events) == 0 {
		cfg.Events = []string{webhook.ItemDeleted}
	}
	return webhook.Target{
		ID:             legacyWebhookTargetID,
		Name:           "默认目标",
		Enabled:        cfg.Enabled,
		URL:            cfg.URL,
		Events:         cfg.Events,
		Format:         cfg.Format,
		TimeoutSeconds: cfg.TimeoutSeconds,
		AllowPrivate:   cfg.AllowPrivate,
	}
}

// loadWebhookTargets 读取运行配置：v2 权威；否则把 v1/YAML 封装为唯一
// legacy 目标（仅内存适配，首次成功保存才写 v2）。
func loadWebhookTargets(db *store.Store, fallback config.WebhookConfig) ([]webhook.Target, bool, error) {
	values, err := db.Settings()
	if err != nil {
		return nil, false, errors.New("webhook settings unavailable")
	}
	if raw, ok := values[settingWebhookV2]; ok {
		var stored webhookTargetsConfig
		dec := json.NewDecoder(bytes.NewReader([]byte(raw)))
		dec.DisallowUnknownFields()
		if dec.Decode(&stored) != nil || !errors.Is(dec.Decode(new(any)), io.EOF) || stored.Version != 2 ||
			len(stored.Targets) > webhook.MaxTargets {
			return nil, true, errors.New("webhook multi-target settings invalid")
		}
		seen := make(map[string]bool, len(stored.Targets))
		for i := range stored.Targets {
			spec, err := webhook.NormalizeTarget(stored.Targets[i])
			if err != nil || seen[spec.ID] {
				return nil, true, errors.New("webhook multi-target settings invalid")
			}
			seen[spec.ID] = true
			stored.Targets[i] = spec
		}
		return stored.Targets, true, nil
	}
	// v1 已存在时即使显式关闭或清空地址也不读 YAML；坏行不能复活备用地址。
	if raw, ok := values[settingWebhookV1]; ok {
		var stored struct {
			Version int                  `json:"version"`
			Config  config.WebhookConfig `json:"config"`
		}
		if json.Unmarshal([]byte(raw), &stored) != nil || stored.Version != 1 || stored.Config.Validate() != nil {
			return nil, false, errors.New("webhook settings invalid")
		}
		fallback = stored.Config
	}
	spec, err := webhook.NormalizeTarget(legacyWebhookTargetSpec(fallback))
	if err != nil {
		return nil, false, errors.New("webhook settings invalid")
	}
	return []webhook.Target{spec}, false, nil
}

func (a *App) webhookSender() *webhook.Dispatcher {
	a.webhookMu.RLock()
	defer a.webhookMu.RUnlock()
	return a.webhook
}

func (a *App) closeWebhook() {
	a.webhookUpdateMu.Lock()
	defer a.webhookUpdateMu.Unlock()
	a.webhookClosed = true
	a.webhookMu.Lock()
	old := a.webhook
	a.webhook = nil
	a.webhookMu.Unlock()
	old.Close()
}
