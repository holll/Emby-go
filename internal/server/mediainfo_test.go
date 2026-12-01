package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"emby-go/internal/cache"
	"emby-go/internal/config"
	"emby-go/internal/probe"
	"emby-go/internal/store"
)

// countingMedia 包装文件服务并统计请求数。
// 探测必然要访问媒体源，因此请求数就是「是否真的发起了 ffprobe」的直接证据。
func countingMedia(t *testing.T) (*httptest.Server, *int64) {
	t.Helper()
	var hits int64
	files := http.FileServer(http.Dir("testdata"))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(&hits, 1)
		files.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	return server, &hits
}

// newProbeTestApp 建一个已登录、已建库、已扫描的测试实例。
func newProbeTestApp(t *testing.T, root string) (*App, *httptest.Server, string) {
	t.Helper()
	app, err := newApp(config.Config{DBPath: filepath.Join(root, "t.db")}, cache.NewMemory(256))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Close)
	ts := httptest.NewServer(app.Handler())
	t.Cleanup(ts.Close)

	post := func(path, body, token string) (*http.Response, []byte) {
		req, _ := http.NewRequest("POST", ts.URL+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("X-Emby-Token", token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp, raw
	}
	if resp, _ := post("/api/auth/initialize", `{"Username":"admin","Pw":"password-1234"}`, ""); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("initialize: %d", resp.StatusCode)
	}
	loginResp, _ := http.Post(ts.URL+"/Users/AuthenticateByName", "application/json",
		strings.NewReader(`{"Username":"admin","Pw":"password-1234"}`))
	var login map[string]any
	json.NewDecoder(loginResp.Body).Decode(&login)
	loginResp.Body.Close()
	token, _ := login["AccessToken"].(string)
	if token == "" {
		t.Fatal("未取得令牌")
	}
	libBody := `{"Name":"L","Path":"` + strings.ReplaceAll(root, `\`, `\\`) + `"}`
	if resp, body := post("/api/admin/libraries", libBody, token); resp.StatusCode != http.StatusOK {
		t.Fatalf("建库: %d %s", resp.StatusCode, body)
	}
	if resp, body := post("/api/admin/scan", "", token); resp.StatusCode != http.StatusOK {
		t.Fatalf("扫描: %d %s", resp.StatusCode, body)
	}
	return app, ts, token
}

func TestMediaInfoInvalidatesOnSTRMChange(t *testing.T) {
	root := t.TempDir()
	main := filepath.Join(root, "Film CD1.strm")
	part := filepath.Join(root, "Film CD2.strm")
	meta := filepath.Join(root, "Film CD1.nfo")
	const mainURL = "https://fixture.invalid/a.mp4"
	const partURL = "https://fixture.invalid/b.mp4"
	writeFile(t, main, mainURL+"\n")
	writeFile(t, part, partURL+"\n")
	writeFile(t, meta, "<movie><title>Film</title></movie>")
	app, ts, token := newProbeTestApp(t, root)
	id, err := app.db.MovieIDByPath(main)
	if err != nil {
		t.Fatal(err)
	}
	m, err := app.db.Movie(id)
	if err != nil || len(m.AdditionalParts) != 1 {
		t.Fatalf("expected a two-part movie: %+v, %v", m, err)
	}
	digest := func(content string) string {
		sum := sha256.Sum256([]byte(content))
		return hex.EncodeToString(sum[:])
	}
	if err := app.writeProbeNFO(m, mainURL, digest(mainURL+"\n"), probe.Info{SizeBytes: 123456, DurationSeconds: 60, Video: &probe.VideoInfo{Codec: "h264", Width: 1280}}); err != nil {
		t.Fatal(err)
	}
	if err := saveMediaInfo(part, partURL, digest(partURL+"\n"), []byte(`{"streams":[{"codec_type":"video","codec_name":"hevc","width":1920}],"format":{"size":"654321"}}`)); err != nil {
		t.Fatal(err)
	}
	mainID := strconv.FormatInt(id, 10)
	check := func(path, codec string) {
		t.Helper()
		status, raw := doJSON(t, ts, http.MethodGet, path, token, "")
		if status != 200 || (codec != "" && !strings.Contains(string(raw), codec)) || (codec == "" && (strings.Contains(string(raw), `"Codec":`) || strings.Contains(string(raw), `"Size":`))) {
			t.Fatalf("GET %s expected codec %q (empty means unprobed): %d %s", path, codec, status, raw)
		}
	}
	detail := "/emby/Users/1/Items/" + mainID
	list := "/emby/Users/1/Items?Ids=" + mainID + "&Fields=MediaSources,MediaStreams,Size"
	mainPlayback := "/emby/Items/" + mainID + "/PlaybackInfo"
	partPlayback := "/emby/Items/" + virtualPartID(id, 2) + "/PlaybackInfo"
	for _, path := range []string{detail, list, mainPlayback} {
		check(path, `"Codec":"h264"`)
	}
	check(partPlayback, `"Codec":"hevc"`)

	// Same URL, same byte count and same mtime: only the content digest detects the edit.
	before, err := os.Stat(part)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, part, partURL+" ")
	if err := os.Chtimes(part, before.ModTime(), before.ModTime()); err != nil {
		t.Fatal(err)
	}
	check(partPlayback, "") // must not borrow the main file's h264 metadata
	check(detail, `"Codec":"h264"`)
	status, raw := doJSON(t, ts, http.MethodGet, "/api/admin/items/"+mainID+"/detail", token, "")
	var admin struct {
		Files []detailFile `json:"files"`
	}
	if err := json.Unmarshal(raw, &admin); err != nil || status != 200 || len(admin.Files) != 2 || admin.Files[0].SourceChanged || !admin.Files[1].SourceChanged || admin.Files[1].Probed {
		t.Fatalf("detail must mark only the changed part: %d %s (%v)", status, raw, err)
	}

	writeFile(t, main, "https://fixture.invalid/c.mp4\n")
	for _, path := range []string{detail, list, mainPlayback, partPlayback} {
		check(path, "") // even with warmed DTO/NFO caches and no scan
	}
	for _, path := range []string{meta, mediaInfoPath(part)} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("read-side invalidation must not delete %s: %v", path, err)
		}
	}
}

// TestMediaInfoReuse 用「媒体源实际收到的请求数」证明复用生效：
// 重复的全库探测必须是零请求，缺 NFO 时用本地原始数据回填也必须零请求。
func TestMediaInfoReuse(t *testing.T) {
	if _, err := probe.LookPath(""); err != nil {
		t.Skipf("环境无 ffprobe: %v", err)
	}
	media, hits := countingMedia(t)
	root := t.TempDir()
	strm := filepath.Join(root, "film.strm")
	nfoPath := filepath.Join(root, "film.nfo")
	source := media.URL + "/probe-sample.mp4?token=query-secret/segment#fragment-secret"
	writeFile(t, strm, source+"\n")
	writeFile(t, nfoPath, "<movie>\n  <title>Film</title>\n</movie>")

	_, ts, token := newProbeTestApp(t, root)

	probeAll := func(onlyMissing bool) map[string]any {
		body := `{"only_missing":true}`
		if !onlyMissing {
			body = `{"only_missing":false}`
		}
		req, _ := http.NewRequest("POST", ts.URL+"/api/admin/probe/media", strings.NewReader(body))
		req.Header.Set("X-Emby-Token", token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusAccepted {
			t.Fatalf("启动探测: %d", resp.StatusCode)
		}
		return waitProbeDone(t, func(method, path, tok, body string) (*http.Response, map[string]any) {
			return embyCall(t, ts, method, path, tok, body)
		}, token)
	}

	// —— 首次全库探测：产生 1 次源请求，落盘 mediainfo.json ——
	p := probeAll(true)
	if p["success"].(float64) != 1 {
		t.Fatalf("首次探测 = %v, want 成功1", p)
	}
	afterFirst := atomic.LoadInt64(hits)
	if afterFirst == 0 {
		t.Fatal("首次探测未访问媒体源？")
	}

	sidecar := filepath.Join(root, "mediainfo.json")
	raw, err := os.ReadFile(sidecar)
	if err != nil {
		t.Fatalf("mediainfo.json 未生成: %v", err)
	}
	var file mediaInfoFile
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatalf("mediainfo.json 解析失败: %v", err)
	}
	if file.ProbeVersion != probeVersion {
		t.Errorf("probe_version = %d, want %d", file.ProbeVersion, probeVersion)
	}
	if sum := sha256.Sum256([]byte(source + "\n")); file.SourceHash != hex.EncodeToString(sum[:]) || nfoProbeState(nfoPath).Hash != file.SourceHash {
		t.Fatalf("sidecar/NFO digest mismatch: %q / %q", file.SourceHash, nfoProbeState(nfoPath).Hash)
	}
	for _, forbidden := range []string{`"source"`, `"filename"`, media.URL, "query-secret", "fragment-secret"} {
		if strings.Contains(string(raw), forbidden) {
			t.Errorf("hashed sidecar still contains %q", forbidden)
		}
	}
	if file.MediaFile != "probe-sample.mp4" {
		t.Errorf("media_file = %q", file.MediaFile)
	}
	// 除输入地址外，保留技术字段供将来免重探回填。
	if !strings.Contains(string(file.FFProbe), "\"codec_name\"") || !strings.Contains(string(file.FFProbe), "\"format\"") {
		t.Errorf("ffprobe 原始输出不完整: %s", file.FFProbe)
	}

	// —— 二次全库探测：必须零请求、全部跳过 ——
	p = probeAll(true)
	if p["success"].(float64) != 0 || p["skipped"].(float64) != 1 {
		t.Fatalf("二次探测 = %v, want 跳过1", p)
	}
	if got := atomic.LoadInt64(hits); got != afterFirst {
		t.Errorf("二次探测访问了媒体源 %d 次（应为 0，即零 ffprobe）", got-afterFirst)
	}

	// —— 三次：NFO 数据丢失（外部改动），有本地缓存 → 零请求回填 ——
	writeFile(t, nfoPath, "<movie>\n  <title>Film</title>\n  <customtag>keep</customtag>\n</movie>")
	p = probeAll(true)
	if p["success"].(float64) != 1 || p["failed"].(float64) != 0 {
		t.Fatalf("回填 = %v, want 成功1 失败0", p)
	}
	if got := atomic.LoadInt64(hits); got != afterFirst {
		t.Errorf("回填访问了媒体源 %d 次（应为 0：本地原始数据足够）", got-afterFirst)
	}
	if state := nfoProbeState(nfoPath); state.URL != source || state.Hash != file.SourceHash {
		t.Fatalf("backfilled NFO changed source markers: %+v", state)
	}
	backfilled, _ := os.ReadFile(nfoPath)
	for _, want := range []string{"<width>320</width>", "<size>9260</size>", "<probeversion>1</probeversion>", "<customtag>keep</customtag>"} {
		if !strings.Contains(string(backfilled), want) {
			t.Errorf("回填后的 NFO 缺少 %q:\n%s", want, backfilled)
		}
	}

	// —— 四次：缓存版本偏低（模拟探测逻辑升级）→ 仍零请求，本地重新映射 ——
	file.ProbeVersion = 0
	downgraded, _ := json.Marshal(file)
	if err := os.WriteFile(sidecar, downgraded, 0644); err != nil {
		t.Fatal(err)
	}
	writeFile(t, nfoPath, "<movie>\n  <title>Film</title>\n</movie>")
	p = probeAll(true)
	if p["success"].(float64) != 1 || p["failed"].(float64) != 0 {
		t.Fatalf("版本升级回填 = %v, want 成功1 失败0", p)
	}
	if got := atomic.LoadInt64(hits); got != afterFirst {
		t.Errorf("版本升级访问了媒体源 %d 次（应为 0：本地即可升级）", got-afterFirst)
	}
	var upgraded mediaInfoFile
	rawUpgraded, _ := os.ReadFile(sidecar)
	json.Unmarshal(rawUpgraded, &upgraded)
	if upgraded.ProbeVersion != probeVersion {
		t.Errorf("回填后缓存版本 = %d, want %d", upgraded.ProbeVersion, probeVersion)
	}
	if upgraded.Source != "" || upgraded.SourceHash != file.SourceHash || upgraded.MediaFile != file.MediaFile {
		t.Errorf("upgraded sidecar lost hash-only identity: source=%q hash=%q filename=%q", upgraded.Source, upgraded.SourceHash, upgraded.MediaFile)
	}

	// —— 强制探测：语义是「现在重新探」，必须真的访问源并刷新缓存 ——
	p = probeAll(false)
	if p["success"].(float64) != 1 {
		t.Fatalf("强制探测 = %v, want 成功1", p)
	}
	if got := atomic.LoadInt64(hits); got <= afterFirst {
		t.Error("强制探测应真实访问媒体源")
	}

	// —— 源更换（.strm 指向别的文件）→ 缓存失效，必须重探 ——
	before := atomic.LoadInt64(hits)
	writeFile(t, strm, media.URL+"/probe-sample.mp4?changed=1\n")
	p = probeAll(true)
	if p["success"].(float64) != 1 {
		t.Fatalf("源更换后 = %v, want 成功1（旧缓存必须失效）", p)
	}
	if got := atomic.LoadInt64(hits); got <= before {
		t.Error("源更换后应重新探测")
	}
}

// TestMediaInfoPathLayout 覆盖 mediainfo.json 的落位规则：
// 一片一目录用固定的 mediainfo.json；同目录多 .strm 时各自用 <basename>.mediainfo.json 避免互相覆盖。
func TestMediaInfoPathLayout(t *testing.T) {
	root := t.TempDir()
	single := filepath.Join(root, "one", "film.strm")
	os.MkdirAll(filepath.Dir(single), 0755)
	os.WriteFile(single, []byte("http://x/y.mp4\n"), 0644)
	if got := mediaInfoPath(single); filepath.Base(got) != "mediainfo.json" {
		t.Errorf("单片目录应使用 mediainfo.json，实际 %q", got)
	}

	multi := filepath.Join(root, "multi")
	os.MkdirAll(multi, 0755)
	cd1 := filepath.Join(multi, "film-CD1.strm")
	cd2 := filepath.Join(multi, "film-CD2.strm")
	os.WriteFile(cd1, []byte("http://x/1.mp4\n"), 0644)
	os.WriteFile(cd2, []byte("http://x/2.mp4\n"), 0644)
	p1, p2 := mediaInfoPath(cd1), mediaInfoPath(cd2)
	if p1 == p2 {
		t.Fatalf("同目录多 .strm 时缓存路径不得相同：%q", p1)
	}
	if filepath.Base(p1) != "film-CD1.mediainfo.json" || filepath.Base(p2) != "film-CD2.mediainfo.json" {
		t.Errorf("多片目录应各自命名，实际 %q / %q", p1, p2)
	}
}

// TestLoadMediaInfoValidation 覆盖缓存失效的几种情形，任一命中都应重探而非误用旧数据。
func TestLoadMediaInfoValidation(t *testing.T) {
	root := t.TempDir()
	strm := filepath.Join(root, "f.strm")
	writeFile(t, strm, "http://x/f.mp4\n")
	path := mediaInfoPath(strm)
	source := "http://x/f.mp4"

	// 不存在
	if _, ok := loadMediaInfo(strm, source, ""); ok {
		t.Error("缓存不存在时应返回 false")
	}
	// 损坏 JSON
	os.WriteFile(path, []byte("{not json"), 0644)
	if _, ok := loadMediaInfo(strm, source, ""); ok {
		t.Error("缓存损坏时应返回 false")
	}
	// ffprobe 段缺失
	os.WriteFile(path, []byte(`{"probe_version":1,"source":"http://x/f.mp4"}`), 0644)
	if _, ok := loadMediaInfo(strm, source, ""); ok {
		t.Error("ffprobe 段为空时应返回 false")
	}
	// 源不一致（.strm 已指向别的文件）→ 旧参数不适用
	valid, _ := json.Marshal(mediaInfoFile{ProbeVersion: 1, Source: "http://x/other.mp4", FFProbe: json.RawMessage(`{"streams":[1]}`)})
	os.WriteFile(path, valid, 0644)
	if _, ok := loadMediaInfo(strm, source, ""); ok {
		t.Error("源变化时应返回 false（必须重探）")
	}
	// 正常
	valid, _ = json.Marshal(mediaInfoFile{ProbeVersion: 1, Source: source, FFProbe: json.RawMessage(`{"streams":[1]}`)})
	os.WriteFile(path, valid, 0644)
	file, ok := loadMediaInfo(strm, source, "")
	if !ok || file.ProbeVersion != 1 {
		t.Errorf("有效缓存应读取成功: ok=%v file=%+v", ok, file)
	}
}

func TestLoadMediaInfoFileBoundary(t *testing.T) {
	const source = "https://example.invalid/movie.mp4"
	strm := filepath.Join(t.TempDir(), "movie.strm")
	writeFile(t, strm, source+"\n")
	sidecar := mediaInfoPath(strm)
	if err := os.Mkdir(sidecar, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, ok := loadMediaInfo(strm, source, ""); ok {
		t.Fatal("accepted a directory as a sidecar")
	}
	if err := os.Remove(sidecar); err != nil {
		t.Fatal(err)
	}

	const valid = `{"source":"` + source + `","ffprobe":{"streams":[1]}}`
	// JSON trailing whitespace is valid, so this distinguishes a byte cap from
	// accepting an oversized file after decoding only its valid prefix.
	writeFile(t, sidecar, valid+strings.Repeat(" ", maxMediaInfoSize-len(valid)))
	if _, ok := loadMediaInfo(strm, source, ""); !ok {
		t.Fatal("rejected a valid legacy file at the size limit")
	}
	writeFile(t, sidecar, valid+strings.Repeat(" ", maxMediaInfoSize-len(valid)+1))
	if _, ok := loadMediaInfo(strm, source, ""); ok {
		t.Fatal("accepted a file over the size limit")
	}
}

// TestSaveMediaInfoAtomic 验证写入的 JSON 结构完整且不留临时文件。
func TestSaveMediaInfoAtomic(t *testing.T) {
	root := t.TempDir()
	strm := filepath.Join(root, "f.strm")
	writeFile(t, strm, "http://x/f.mp4\n")
	raw := []byte(`{"streams":[{"index":0,"codec_type":"video","codec_name":"h264","width":1920,"height":1080}],"format":{"duration":"12.5","size":"12345"}}`)
	if err := saveMediaInfo(strm, "http://x/f.mp4", "", raw); err != nil {
		t.Fatalf("saveMediaInfo: %v", err)
	}
	path := mediaInfoPath(strm)
	if _, err := os.Stat(path + ".tmp"); err == nil {
		t.Error("不应残留 .tmp")
	}
	file, ok := loadMediaInfo(strm, "http://x/f.mp4", "")
	if !ok {
		t.Fatal("写入后应可读回")
	}
	info, err := infoFromMediaInfo(file)
	if err != nil {
		t.Fatalf("原始数据应可重新解析: %v", err)
	}
	if info.Video == nil || info.Video.Width != 1920 || info.DurationSeconds != 12 {
		t.Errorf("重新解析结果不符: %+v", info)
	}
	// 写入的应是紧凑单行 JSON（仅保留文件末尾换行）。
	content, _ := os.ReadFile(path)
	if len(content) < 2 || strings.Contains(string(content[:len(content)-1]), "\n") || strings.Contains(string(content), "  ") {
		t.Errorf("应输出紧凑 JSON:\n%s", content)
	}
}

// embyCall 供 waitProbeDone 复用的请求助手。
func embyCall(t *testing.T, ts *httptest.Server, method, path, token, body string) (*http.Response, map[string]any) {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req, _ := http.NewRequest(method, ts.URL+path, reader)
	if token != "" {
		req.Header.Set("X-Emby-Token", token)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var v map[string]any
	_ = json.Unmarshal(raw, &v)
	return resp, v
}

// TestMultiPartProbe 覆盖分集影片：CD1/CD2/CD3 各有自己的 .strm，
// 每个都必须被探测并各自留下 mediainfo.json（探测单位是文件，不是影片）。
func TestMultiPartProbe(t *testing.T) {
	if _, err := probe.LookPath(""); err != nil {
		t.Skipf("环境无 ffprobe: %v", err)
	}
	media, hits := countingMedia(t)
	root := t.TempDir()
	target := media.URL + "/probe-sample.mp4"
	// CD 分组：主文件 + 两个分段，同一目录（这是 scanner 的 stacking 布局）。
	writeFile(t, filepath.Join(root, "系列-CD1.strm"), target+"\n")
	writeFile(t, filepath.Join(root, "系列-CD2.strm"), target+"\n")
	writeFile(t, filepath.Join(root, "系列-CD3.strm"), target+"\n")
	// CD1 与基准名共享一个 NFO（scanner 的 fallbackNFO 语义）。
	writeFile(t, filepath.Join(root, "系列.nfo"), "<movie>\n  <title>系列</title>\n</movie>\n")

	_, ts, token := newProbeTestApp(t, root)

	_, items := embyCall(t, ts, "GET", "/api/admin/items?limit=100", token, "")
	list, _ := items["items"].([]any)
	if len(list) != 1 {
		t.Fatalf("应入库为 1 个逻辑影片（CD 分组），实际 %d", len(list))
	}
	first, _ := list[0].(map[string]any)
	if got := first["AdditionalParts"]; got == nil {
		t.Fatalf("未记录 AdditionalParts: %v", first)
	}
	parts, _ := first["AdditionalParts"].([]any)
	if len(parts) != 2 {
		t.Fatalf("分段数 = %d, want 2", len(parts))
	}

	resp, started := embyCall(t, ts, "POST", "/api/admin/probe/media", token, `{"only_missing":true}`)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("启动探测: %d", resp.StatusCode)
	}
	// 1 个影片 → 3 个文件
	if total := started["total"].(float64); total != 3 {
		t.Fatalf("待探测文件数 = %v, want 3（主文件 + 2 分段）", total)
	}
	progress := waitProbeDone(t, func(method, path, tok, body string) (*http.Response, map[string]any) {
		return embyCall(t, ts, method, path, tok, body)
	}, token)
	if progress["success"].(float64) != 3 || progress["failed"].(float64) != 0 {
		t.Fatalf("探测结果 = %v, want 成功3", progress)
	}
	if atomic.LoadInt64(hits) == 0 {
		t.Fatal("分集探测未访问媒体源")
	}

	// 每个 .strm 都必须有自己的 mediainfo.json，且文件名带 basename 区分
	for _, name := range []string{"系列-CD1", "系列-CD2", "系列-CD3"} {
		path := filepath.Join(root, name+".mediainfo.json")
		if _, err := os.Stat(path); err != nil {
			t.Errorf("%s 缺少 mediainfo.json: %v", name, err)
			continue
		}
		var file mediaInfoFile
		raw, _ := os.ReadFile(path)
		if err := json.Unmarshal(raw, &file); err != nil {
			t.Errorf("%s 的 mediainfo.json 解析失败: %v", name, err)
			continue
		}
		if file.ProbeVersion != probeVersion || len(file.FFProbe) == 0 {
			t.Errorf("%s 缓存不完整: version=%d rawLen=%d", name, file.ProbeVersion, len(file.FFProbe))
		}
	}
	// 不应出现单一 mediainfo.json（多 .strm 目录下会互相覆盖）
	if _, err := os.Stat(filepath.Join(root, "mediainfo.json")); err == nil {
		t.Error("多分段目录不应使用单一 mediainfo.json（会互相覆盖）")
	}

	// 二次全库探测：3 个文件都应跳过且零联网
	before := atomic.LoadInt64(hits)
	embyCall(t, ts, "POST", "/api/admin/probe/media", token, `{"only_missing":true}`)
	progress = waitProbeDone(t, func(method, path, tok, body string) (*http.Response, map[string]any) {
		return embyCall(t, ts, method, path, tok, body)
	}, token)
	if progress["skipped"].(float64) != 3 || progress["success"].(float64) != 0 {
		t.Fatalf("二次探测 = %v, want 跳过3", progress)
	}
	if got := atomic.LoadInt64(hits); got != before {
		t.Errorf("二次探测访问了媒体源 %d 次（应为 0）", got-before)
	}

	// 单条探测（卡片按钮）：应一并刷新全部分段
	resp, single := embyCall(t, ts, "POST", "/api/admin/items/"+strconv.FormatInt(int64(first["id"].(float64)), 10)+"/probe", token, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("单条探测: %d %v", resp.StatusCode, single)
	}
	files, _ := single["files"].([]any)
	if len(files) != 3 {
		t.Fatalf("单条探测应覆盖 3 个文件，实际 %d", len(files))
	}
	kinds := make([]string, 0, 3)
	for _, raw := range files {
		f, _ := raw.(map[string]any)
		kinds = append(kinds, f["kind"].(string))
		if f["mediainfo_path"] == nil || f["info"] == nil {
			t.Errorf("文件条目缺少 mediainfo_path/info: %v", f)
		}
	}
	if kinds[0] != "primary" || kinds[1] != "part" || kinds[2] != "part" {
		t.Errorf("文件类型顺序 = %v, want [primary part part]", kinds)
	}
}

// TestProbeTargets 覆盖影片到文件的展开（探测单位是文件）。
func TestProbeTargets(t *testing.T) {
	movies := []store.Movie{
		{ID: 1, Title: "单片", SourcePath: "/lib/single.strm"},
		{ID: 2, Title: "分集-CD1", SourcePath: "/lib/mp-CD1.strm", AdditionalParts: []string{"/lib/mp-CD2.strm", "/lib/mp-CD3.strm"}},
	}
	targets := probeTargets(movies)
	if len(targets) != 4 {
		t.Fatalf("展开文件数 = %d, want 4（1 + 3）", len(targets))
	}
	first := targets[0]
	if !first.Primary || first.Index != 1 || first.Path != "/lib/single.strm" {
		t.Errorf("首个目标 = %+v", first)
	}
	// 分集：主文件 + 两个分段，序号 1/2/3
	if !targets[1].Primary || targets[1].Index != 1 || targets[1].Path != "/lib/mp-CD1.strm" {
		t.Errorf("分集主文件 = %+v", targets[1])
	}
	if targets[2].Primary || targets[2].Index != 2 || targets[2].Path != "/lib/mp-CD2.strm" {
		t.Errorf("CD2 = %+v", targets[2])
	}
	if targets[3].Index != 3 || targets[3].Path != "/lib/mp-CD3.strm" {
		t.Errorf("CD3 = %+v", targets[3])
	}
	// label 用于进度与失败信息
	if got := targets[1].label(); got != "分集" {
		t.Errorf("主文件 label = %q", got)
	}
	if got := targets[2].label(); got != "分集 - 第 2 段" {
		t.Errorf("分段 label = %q", got)
	}
}

// TestMultiPartDistinctInfo 验证分段的媒体信息来自它自己的 mediainfo.json，
// 而不是沿用它读不到 NFO 时的主文件信息：
// CD1 指向 320x240、CD2 指向 640x360，探测后 CD2 的 PlaybackInfo 必须报 640x360。
func TestMultiPartDistinctInfo(t *testing.T) {
	if _, err := probe.LookPath(""); err != nil {
		t.Skipf("环境无 ffprobe: %v", err)
	}
	media, _ := countingMedia(t)
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "剧-CD1.strm"), media.URL+"/probe-sample.mp4\n")
	writeFile(t, filepath.Join(root, "剧-CD2.strm"), media.URL+"/probe-sample-hd.mp4\n")
	writeFile(t, filepath.Join(root, "剧.nfo"), "<movie>\n  <title>剧</title>\n</movie>\n")

	_, ts, token := newProbeTestApp(t, root)
	embyCall(t, ts, "POST", "/api/admin/probe/media", token, `{"only_missing":true}`)
	waitProbeDone(t, func(method, path, tok, body string) (*http.Response, map[string]any) {
		return embyCall(t, ts, method, path, tok, body)
	}, token)

	videoOf := func(id string) map[string]any {
		_, body := embyCall(t, ts, "GET", "/Items/"+id+"/PlaybackInfo", token, "")
		sources, _ := body["MediaSources"].([]any)
		if len(sources) == 0 {
			t.Fatalf("播放信息无媒体源: %v", body)
		}
		src, _ := sources[0].(map[string]any)
		streams, _ := src["MediaStreams"].([]any)
		for _, raw := range streams {
			s, _ := raw.(map[string]any)
			if s["Type"] == "Video" {
				return s
			}
		}
		t.Fatalf("媒体源无视频轨: %v", src)
		return nil
	}

	primary := videoOf("1")
	if primary["Width"].(float64) != 320 || primary["Height"].(float64) != 240 {
		t.Errorf("主文件分辨率 = %vx%v, want 320x240", primary["Width"], primary["Height"])
	}
	// AdditionalPart 的虚拟 id：part-<movieID>-<part>，CD2 → part-1-2
	part := videoOf("part-1-2")
	if part["Width"].(float64) != 640 || part["Height"].(float64) != 360 {
		t.Errorf("CD2 分辨率 = %vx%v, want 640x360（应来自它自己的 mediainfo.json，而非主文件 NFO）",
			part["Width"], part["Height"])
	}
	if part["BitDepth"].(float64) != 8 {
		t.Errorf("CD2 BitDepth = %v, want 8", part["BitDepth"])
	}
}

// TestProbeVerifyRejectsBrokenFFProbe 覆盖启动自检：
// ffprobe 路径指向一个不可执行的文件时，任务必须当场拒绝启动并给出明确原因，
// 而不是起一个任务、让每条都失败一次。
func TestProbeVerifyRejectsBrokenFFProbe(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "f.strm"), "http://x/f.mp4\n")
	writeFile(t, filepath.Join(root, "f.nfo"), "<movie><title>F</title></movie>\n")

	// 用一个存在的普通文件冒充 ffprobe：能通过 LookPath，但执行必然失败。
	fake := filepath.Join(t.TempDir(), "fake-ffprobe")
	writeFile(t, fake, "这不是可执行文件\n")

	app, err := newApp(config.Config{DBPath: filepath.Join(root, "t.db"), FFProbePath: fake}, cache.NewMemory(64))
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	ts := httptest.NewServer(app.Handler())
	defer ts.Close()
	_, _, token := newProbeTestApp(t, root) // 仅用于复用令牌/建库流程之外的最小初始化
	_ = token

	// 直接对 app 调用自检，确认会报错（错误里要带路径，便于定位）
	if err := probe.Verify(context.Background(), fake); err == nil {
		t.Fatal("不可执行的 ffprobe 应被自检拒绝")
	} else if !strings.Contains(err.Error(), fake) {
		t.Errorf("自检错误应包含 ffprobe 路径，实际: %v", err)
	}
	if _, err := probe.LookPath(""); err == nil {
		// 环境有 ffprobe 时，自检必须通过
		if err := probe.Verify(context.Background(), mustLookPath(t)); err != nil {
			t.Errorf("正常 ffprobe 自检不应失败: %v", err)
		}
	}
}

func mustLookPath(t *testing.T) string {
	t.Helper()
	path, err := probe.LookPath("")
	if err != nil {
		t.Skipf("环境无 ffprobe: %v", err)
	}
	return path
}

// TestProbeCircuitBreaker 覆盖熔断：连续失败达到阈值即中止，不再对剩余条目做无意义尝试。
// 场景取自生产事故：某环境 ffprobe/媒体源整体不可用，几千条全部失败却跑完整轮。
func TestProbeCircuitBreaker(t *testing.T) {
	if _, err := probe.LookPath(""); err != nil {
		t.Skipf("环境无 ffprobe: %v", err)
	}
	// 用本地 500 服务让每次探测都「立即失败」：既要快也要确定。
	// 直接用不可达端口在部分平台上会挂到系统超时（实测单次数十秒），测试会变得又慢又不稳。
	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer broken.Close()
	deadURL := broken.URL + "/nope.mp4"
	root := t.TempDir()
	const count = 60 // 远多于熔断阈值
	for i := range count {
		base := filepath.Join(root, "m"+strconv.Itoa(i))
		writeFile(t, base+".strm", deadURL+"\n")
		writeFile(t, base+".nfo", "<movie><title>M"+strconv.Itoa(i)+"</title></movie>\n")
	}

	_, ts, token := newProbeTestApp(t, root)
	resp, started := embyCall(t, ts, "POST", "/api/admin/probe/media", token, `{"only_missing":true,"status":"success"}`)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("启动探测: %d %v", resp.StatusCode, started)
	}
	if total := started["total"].(float64); total != count {
		t.Fatalf("待探测数 = %v, want %d", total, count)
	}

	progress := waitProbeDone(t, func(method, path, tok, body string) (*http.Response, map[string]any) {
		return embyCall(t, ts, method, path, tok, body)
	}, token)

	if aborted, _ := progress["aborted"].(bool); !aborted {
		t.Errorf("应标记 aborted=true，实际 %v", progress["aborted"])
	}
	handled := progress["done"].(float64)
	if handled >= count {
		t.Errorf("熔断后应停止处理剩余条目，实际处理了 %v/%d", handled, count)
	}
	if got := progress["failed"].(float64); got < float64(maxProbeConsecutiveFailures) {
		t.Errorf("失败数 = %v, 应至少达到阈值 %d", got, maxProbeConsecutiveFailures)
	}
	// 状态里要写清中止原因，便于管理端直接看到
	errText, _ := progress["error"].(string)
	if !strings.Contains(errText, "连续") || !strings.Contains(errText, "中止") {
		t.Errorf("error 应说明熔断原因，实际: %q", errText)
	}
	// 失败样例要留存（供定位根因）
	samples, _ := progress["failures"].([]any)
	if len(samples) == 0 {
		t.Error("应留存失败样例")
	} else if !strings.Contains(samples[0].(string), "refused") && !strings.Contains(samples[0].(string), "失败") {
		t.Logf("失败样例（确认含可读原因）: %v", samples[0])
	}

	// 熔断后仍可重新发起（不是永久锁死）
	resp2, _ := embyCall(t, ts, "POST", "/api/admin/probe/media", token, `{"only_missing":true,"status":"success"}`)
	if resp2.StatusCode != http.StatusAccepted {
		t.Errorf("熔断后应能再次发起探测，实际 %d", resp2.StatusCode)
	}
	waitProbeDone(t, func(method, path, tok, body string) (*http.Response, map[string]any) {
		return embyCall(t, ts, method, path, tok, body)
	}, token)
}

// TestProbeFailureLogged 确认失败会落日志：失败详情不能只回给 API，
// 否则生产上出现大批失败时运维在服务日志里什么也看不到。
// 通过注入自定义 slog handler 捕获日志行来验证。
func TestProbeFailureLogged(t *testing.T) {
	if _, err := probe.LookPath(""); err != nil {
		t.Skipf("环境无 ffprobe: %v", err)
	}
	var mu sync.Mutex
	var lines []string
	previous := slog.Default()
	slog.SetDefault(slog.New(&captureHandler{mu: &mu, lines: &lines}))
	defer slog.SetDefault(previous)

	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer broken.Close()
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "bad.strm"), broken.URL+"/nope.mp4\n")
	writeFile(t, filepath.Join(root, "bad.nfo"), "<movie><title>坏片</title></movie>\n")

	_, ts, token := newProbeTestApp(t, root)
	embyCall(t, ts, "POST", "/api/admin/probe/media", token, `{"only_missing":true}`)
	waitProbeDone(t, func(method, path, tok, body string) (*http.Response, map[string]any) {
		return embyCall(t, ts, method, path, tok, body)
	}, token)

	mu.Lock()
	joined := strings.Join(lines, "\n")
	mu.Unlock()
	if !strings.Contains(joined, "媒体信息探测失败") {
		t.Errorf("失败未落日志。捕获到的日志:\n%s", joined)
	}
	// 日志必须带可定位的信息：条目标题与原因
	for _, want := range []string{"坏片", "reason"} {
		if !strings.Contains(joined, want) {
			t.Errorf("失败日志缺少 %q:\n%s", want, joined)
		}
	}
}

// captureHandler 把 slog 输出收进内存，供断言检查。
type captureHandler struct {
	mu    *sync.Mutex
	lines *[]string
}

func (h *captureHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h *captureHandler) Handle(_ context.Context, record slog.Record) error {
	var sb strings.Builder
	sb.WriteString(record.Message)
	record.Attrs(func(attr slog.Attr) bool {
		sb.WriteString(" " + attr.Key + "=" + attr.Value.String())
		return true
	})
	h.mu.Lock()
	*h.lines = append(*h.lines, sb.String())
	h.mu.Unlock()
	return nil
}
func (h *captureHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *captureHandler) WithGroup(string) slog.Handler      { return h }
