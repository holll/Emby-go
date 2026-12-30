package server

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"io/fs"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

// 只嵌入下列白名单；公开脚本和样式的路由、ETag 均从这里派生。
//
//go:embed web/login.html web/index.html web/favicon.ico
//go:embed web/login.js web/app.js web/emby.js web/player.js
//go:embed web/navigation.js web/webhook-settings.js web/log-settings.js web/log-stream.js
//go:embed web/image-cache-settings.js web/collection-cover-settings.js web/dashboard.js web/dashboard.css
//go:embed web/artwork.js web/artwork.css web/sprites.js web/sprites.css
//go:embed web/security.js web/style.css web/task-runner.js web/vendor/artplayer.min.js
var webFiles embed.FS

// assetETags 嵌入静态资源的内容 ETag。文件在构建期固化，启动算一次即可。
// 前端文件名不带 hash/版本号，所以不能上 immutable 长缓存（升级后浏览器
// 连校验都不发，页面永远停在旧版）；改用 ETag + no-cache：每次都校验，
// 命中即 304，代价接近零。
var assetETags = buildAssetETags()

func buildAssetETags() map[string]string {
	tags := make(map[string]string)
	fs.WalkDir(webFiles, "web", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !(strings.HasSuffix(name, ".js") || strings.HasSuffix(name, ".css") || name == "web/favicon.ico") {
			return nil
		}
		data, err := webFiles.ReadFile(name)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		tags[name] = hex.EncodeToString(sum[:16])
		return nil
	})
	return tags
}

// etagHit 写入 ETag 与缓存策略，返回 true 表示命中 If-None-Match（调用方应答 304）。
func etagHit(c *gin.Context, name, cacheControl string) bool {
	tag, ok := assetETags[name]
	if !ok {
		return false
	}
	c.Header("ETag", `"`+tag+`"`)
	c.Header("Cache-Control", cacheControl)
	return ifNoneMatchHit(c.GetHeader("If-None-Match"), tag)
}

// favicon 返回站点图标（与真机同款），浏览器请求 /favicon.ico 时命中。
// 图标极少变动，给一天缓存 + ETag，过期后由 304 续。
func (a *App) favicon(c *gin.Context) {
	data, err := webFiles.ReadFile("web/favicon.ico")
	if err != nil {
		c.Status(http.StatusNotFound)
		return
	}
	if etagHit(c, "web/favicon.ico", "public, max-age=86400,must-revalidate") {
		c.Status(http.StatusNotModified)
		return
	}
	c.Data(http.StatusOK, "image/x-icon", data)
}

// dashboard 输出登录页/管理页外壳 HTML。外壳内嵌脚本地址，改版后必须立即生效，
// 故禁止缓存。
func (a *App) dashboard(c *gin.Context) {
	name := "web/login.html"
	if c.Request.URL.Path == "/admin" {
		name = "web/index.html"
	}
	data, err := webFiles.ReadFile(name)
	if err != nil {
		c.String(http.StatusInternalServerError, "web unavailable")
		return
	}
	// 管理页把运行期版本号与仓库地址渲染进外壳（左下角页脚）。
	if name == "web/index.html" {
		data = bytes.ReplaceAll(data, []byte("{{VERSION}}"), []byte(BuildVersion))
		data = bytes.ReplaceAll(data, []byte("{{REPO_URL}}"), []byte(repoURL))
	}
	c.Header("Cache-Control", "no-store")
	c.Data(http.StatusOK, "text/html; charset=utf-8", data)
}

func (a *App) webAsset(c *gin.Context) {
	name := strings.TrimPrefix(c.FullPath(), "/")
	// no-cache 不是「不缓存」，而是「每次都要校验」：命中 ETag 直接 304，
	// 既保证升级即时生效，又不重复传输正文。
	if etagHit(c, name, "no-cache") {
		c.Status(http.StatusNotModified)
		return
	}
	data, err := webFiles.ReadFile(name)
	if err != nil {
		c.Status(http.StatusNotFound)
		return
	}
	contentType := "application/javascript; charset=utf-8"
	if strings.HasSuffix(name, ".css") {
		contentType = "text/css; charset=utf-8"
	}
	c.Data(http.StatusOK, contentType, data)
}
