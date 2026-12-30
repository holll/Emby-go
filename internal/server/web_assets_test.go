package server

import (
	"net/http"
	"regexp"
	"strings"
	"testing"
)

// webShellAssetRef 匹配页面外壳里引用的本地静态资源地址。
var webShellAssetRef = regexp.MustCompile(`/web/[A-Za-z0-9._/-]+`)

// TestWebShellAssetsAreServed 校验外壳引用的每个静态资源都真的能被服务端返回。
//
// 用真实 HTTP 校验嵌入白名单，避免磁盘上的资源存在、发布包却缺失。
func TestWebShellAssetsAreServed(t *testing.T) {
	_, ts, _ := contractEnv(t)
	for _, path := range []string{"/web/index.html", "/web/login.html", "/web/favicon.ico", "/web/unknown.js"} {
		if resp, _ := embyRaw(t, ts, http.MethodGet, path, "", ""); resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", path, resp.StatusCode)
		}
	}
	for _, page := range []string{"/", "/admin"} {
		resp, body := embyRaw(t, ts, http.MethodGet, page, "", "")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s = %d", page, resp.StatusCode)
		}
		refs := webShellAssetRef.FindAllString(string(body), -1)
		if len(refs) == 0 {
			t.Fatalf("GET %s 没有引用任何 /web 资源", page)
		}
		for _, ref := range refs {
			asset, assetBody := embyRaw(t, ts, http.MethodGet, ref, "", "")
			if asset.StatusCode != http.StatusOK {
				t.Errorf("GET %s = %d（外壳 %s 引用但服务端没有这个资源）", ref, asset.StatusCode, page)
				continue
			}
			if len(assetBody) == 0 {
				t.Errorf("GET %s 返回空正文", ref)
			}
			if asset.Header.Get("ETag") == "" || asset.Header.Get("Cache-Control") != "no-cache" {
				t.Errorf("GET %s 缺少资源版本校验：ETag=%q Cache-Control=%q", ref, asset.Header.Get("ETag"), asset.Header.Get("Cache-Control"))
			}
			contentType := asset.Header.Get("Content-Type")
			switch {
			case strings.HasSuffix(ref, ".js"):
				if !strings.Contains(contentType, "javascript") {
					t.Errorf("GET %s Content-Type = %q，期望 javascript", ref, contentType)
				}
			case strings.HasSuffix(ref, ".css"):
				if !strings.Contains(contentType, "text/css") {
					t.Errorf("GET %s Content-Type = %q，期望 text/css", ref, contentType)
				}
			}
		}
	}
}
