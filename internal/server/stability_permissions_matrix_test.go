package server

import (
	"strings"
	"testing"
)

// This inventory fails when a new management write route is registered without
// an explicit authority policy. Read/validation and configuration/file writes
// retain request authentication snapshots. Credential writes recheck in the
// mutation transaction; external work has a short, separately committed admission
// point and may finish after a subsequent revocation. This is not cancellation.
func TestStabilityPermissionsManagementRouteInventory(t *testing.T) {
	a, _, _ := asyncScanFixture(t)
	policies := map[string]string{
		"POST /api/admin/security/ip-blocklist":    "admission",
		"DELETE /api/admin/security/ip-blocklist":  "admission",
		"POST /api/admin/security/unlock":          "reauth-admission",
		"POST /api/admin/libraries":                "request-snapshot",
		"PUT /api/admin/libraries/:id":             "request-snapshot",
		"PUT /api/admin/libraries/:id/auto-scrape": "configuration-snapshot",
		"PUT /api/admin/libraries/:id/sprites":     "admission",
		"DELETE /api/admin/libraries/:id":          "request-snapshot",
		"POST /api/admin/libraries/:id/move":       "request-snapshot",
		"POST /api/admin/libraries/:id/cover":      "request-snapshot",
		"DELETE /api/admin/libraries/:id/cover":    "request-snapshot",
		"POST /api/admin/scan":                     "admission",
		"POST /api/admin/tasks/scan":               "admission",
		"POST /api/admin/probe/media":              "admission",
		"POST /api/admin/probe/media/cancel":       "admission",
		"POST /api/admin/reindex":                  "admission",
		"DELETE /api/admin/items/:id":              "request-snapshot",
		"POST /api/admin/users":                    "transaction",
		"PUT /api/admin/users/:id":                 "transaction",
		"DELETE /api/admin/users/:id":              "transaction",
		"PUT /api/admin/users/:id/libraries":       "transaction",
		"POST /api/admin/apikeys":                  "transaction",
		"POST /api/admin/apikeys/:key/rotate":      "reauth-transaction",
		"DELETE /api/admin/apikeys/:key":           "transaction",
		"DELETE /api/admin/access-tokens":          "transaction",
		"PUT /api/admin/logs/settings":             "configuration-snapshot",
		"PUT /api/admin/image-cache/settings":      "configuration-snapshot",
		"POST /api/admin/image-cache/trim":         "request-snapshot",
		"PUT /api/admin/webhook/settings":          "configuration-snapshot",
		"PUT /api/admin/webhook/targets":           "configuration-snapshot",
		// 投递历史是只读审计面；清空只删除本地历史行，不触碰配置或远端。
		"DELETE /api/admin/webhook/deliveries": "request-snapshot",
		// Explicit one-shot draft validation uses request-time admin authority,
		// like scrape/test; it never persists configuration or admits a job.
		"POST /api/admin/webhook/test":     "request-snapshot",
		"PUT /api/admin/scrape/settings":   "configuration-snapshot",
		"POST /api/admin/scrape/test":      "request-snapshot",
		"POST /api/admin/scrape/run":       "admission",
		"POST /api/admin/scrape/avatars":   "admission",
		"POST /api/admin/scrape/cancel":    "admission",
		"POST /api/admin/translate/run":    "admission",
		"POST /api/admin/translate/cancel": "admission",
		"POST /api/admin/sprites/run":      "admission",
		"POST /api/admin/sprites/cancel":   "admission",
		"POST /api/admin/artwork/run":      "admission",
		"POST /api/admin/artwork/cancel":   "admission",
		// 合集封面 run 登记后台批量生成/发布任务；cancel 只停后续；
		// revert 只删本地生效记录，不触碰源海报或远端。
		"POST /api/admin/collection-cover/run":    "admission",
		"POST /api/admin/collection-cover/cancel": "admission",
		"POST /api/admin/collection-cover/revert": "request-snapshot",
		// 媒体库封面与合集封面同一套语义：run 起后台任务，revert 只删生效记录。
		"POST /api/admin/library-cover/run":    "admission",
		"POST /api/admin/library-cover/cancel": "admission",
		"POST /api/admin/library-cover/revert": "request-snapshot",
		// 自动触发开关只改本地 DB 设置项，与其它设置保存同属配置快照。
		"PUT /api/admin/collection-cover/settings":         "configuration-snapshot",
		"PUT /api/admin/library-cover/settings":            "configuration-snapshot",
		"POST /api/admin/scheduled":                        "configuration-snapshot",
		"POST /api/admin/scheduled/validate":               "request-snapshot",
		"PUT /api/admin/scheduled/:id":                     "configuration-snapshot",
		"PATCH /api/admin/scheduled/:id":                   "configuration-snapshot",
		"DELETE /api/admin/scheduled/:id":                  "configuration-snapshot",
		"POST /api/admin/scheduled/:id/toggle":             "configuration-snapshot",
		"POST /api/admin/scheduled/:id/run":                "admission",
		"PUT /api/admin/items/:id":                         "request-snapshot",
		"PATCH /api/admin/items/:id":                       "request-snapshot",
		"POST /api/admin/items/:id/recover-edit":           "request-snapshot",
		"POST /api/admin/items/:id/reread":                 "request-snapshot",
		"POST /api/admin/items/:id/probe":                  "admission",
		"POST /api/admin/items/:id/subtitle-marks/preview": "request-snapshot",
		"POST /api/admin/items/:id/subtitle-marks":         "admission",
		"POST /api/admin/items/:id/scrape/inspect":         "request-snapshot",
		"POST /api/admin/items/:id/scrape":                 "admission",
		"POST /api/admin/items/:id/images/:kind":           "request-snapshot",
		// 升级检查是只读远端查询（POST 仅为强制刷新缓存）；apply 登记后台
		// 下载/替换任务，与其它 admission 路由同属一次管理员准入。
		"POST /api/admin/update/check": "request-snapshot",
		"POST /api/admin/update/apply": "admission",
	}
	seen := map[string]bool{}
	for _, route := range a.router.Routes() {
		if !strings.HasPrefix(route.Path, "/api/admin/") || route.Method == "GET" || route.Method == "HEAD" || route.Method == "OPTIONS" {
			continue
		}
		key := route.Method + " " + route.Path
		if policies[key] == "" {
			t.Errorf("unclassified management write: %s", key)
		}
		seen[key] = true
	}
	for key, policy := range policies {
		if !seen[key] {
			t.Errorf("policy %s has no route: %s", policy, key)
		}
	}
	t.Logf("classified %d management write/validation routes", len(seen))
}
