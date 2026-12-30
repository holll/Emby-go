package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"emby-go/internal/cache"
	"emby-go/internal/config"
)

func TestWebhookSettingsStartupAuthority(t *testing.T) {
	for _, tc := range []struct {
		name, raw      string
		present, valid bool
		validFallback  bool
	}{
		{name: "absent invalid fallback"},
		{name: "absent uses enabled YAML", validFallback: true, valid: true},
		{name: "disabled override wins", raw: `{"version":1,"config":{"Enabled":false,"URL":"","Events":["item.rate"],"Format":"json","TimeoutSeconds":1}}`, present: true, valid: true},
		{name: "empty override", present: true},
		{name: "empty override must not revive enabled fallback", present: true, validFallback: true},
		{name: "corrupt override", raw: "private-corruption-canary", present: true},
		{name: "unknown version", raw: `{"version":9,"config":{"Enabled":false}}`, present: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _, path := authorityApp(t)
			if tc.present {
				if err := a.db.SetSetting(settingWebhookV1, tc.raw); err != nil {
					t.Fatal(err)
				}
			}
			a.Close()
			file := filepath.Join(t.TempDir(), "config.yaml")
			// Semantically invalid YAML fallback is irrelevant if DB has a valid override;
			// structural/type-invalid YAML remains an ordinary configuration parse error.
			yaml := "webhook: {enabled: true, url: 'file:///private-yaml-canary'}\n"
			if tc.validFallback {
				// Exercise both missing and explicitly empty DB rows without sending a request.
				yaml = "webhook: {enabled: true, url: 'https://receiver.example/private-yaml-canary'}\n"
			}
			if err := os.WriteFile(file, []byte(yaml), 0600); err != nil {
				t.Fatal(err)
			}
			cfg, err := config.Load(file)
			if err != nil {
				t.Fatal("fallback validated before override lookup", err)
			}
			cfg.DBPath = path
			app, err := newApp(cfg, cache.NewMemory(16))
			if tc.valid {
				if err != nil {
					t.Fatal(err)
				}
				defer app.Close()
				app.startupWG.Wait()
				if len(app.webhookTargets) != 1 || app.webhookMulti {
					t.Fatal("expected one adapted legacy target")
				}
				spec := app.webhookTargets[0]
				if !tc.present {
					if !app.webhookSender().Subscribed("item.deleted") || len(spec.Events) != 1 || spec.Format != "json" || spec.TimeoutSeconds != 5 {
						t.Fatal("YAML defaults must remain deletion-only, JSON, 5 seconds")
					}
				} else if spec.Enabled || spec.URL != "" || app.webhookSender().Subscribed("item.deleted") {
					t.Fatal("override did not remain disabled")
				}
			} else {
				if err == nil {
					app.Close()
					t.Fatal("invalid settings accepted")
				}
				if strings.Contains(err.Error(), "canary") {
					t.Fatal(err)
				}
			}
		})
	}
}
