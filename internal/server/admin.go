package server

import (
	"database/sql"
	"emby-go/internal/imageutil"
	"emby-go/internal/nfo"
	"emby-go/internal/scanner"
	"emby-go/internal/store"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

type task struct {
	ID        int64           `json:"id"`
	Type      string          `json:"type"`
	Status    string          `json:"status"`
	StartedAt string          `json:"started_at"`
	EndedAt   string          `json:"ended_at,omitempty"`
	Error     string          `json:"error,omitempty"`
	Result    json.RawMessage `json:"result,omitempty"`
	Progress  *taskProgress   `json:"progress,omitempty"`
}

func (a *App) adminLibraries(c *gin.Context) {
	v, e := a.db.Libraries()
	if e != nil {
		apiError(c, 500, e.Error())
		return
	}
	counts, e := a.db.LibraryCounts()
	if e != nil {
		apiError(c, 500, e.Error())
		return
	}
	intervals, e := a.db.LibrarySpriteIntervals(c.Request.Context())
	if e != nil {
		apiError(c, 500, "library preview settings unavailable")
		return
	}
	settings, e := a.db.Settings()
	if e != nil {
		apiError(c, 500, "library settings unavailable")
		return
	}
	// 保留 Library 原本的 Id/Name/Path 键名并额外带 count，
	// 前端既有代码（lib.Id / lib.Name）不受影响。
	items := make([]gin.H, 0, len(v))
	for _, lib := range v {
		// 封面 URL 由后端拼好：库封面的图片端点按「外部库 id」取图，让前端自己拼
		// 容易踩内/外部 id 的差别。空串表示该库当前没有可用封面。
		cover, coverTag := "", ""
		if path := a.libraryCoverPath(lib); path != "" {
			cover = "/Items/" + externalLibraryID(lib.ID) + "/Images/Primary"
			coverTag = a.posterTag(path)
		}
		items = append(items, gin.H{
			"Id":                      lib.ID,
			"Name":                    lib.Name,
			"Path":                    lib.Path,
			"Paths":                   lib.Roots(),
			"count":                   counts[lib.ID],
			"cover":                   cover,
			"cover_tag":               coverTag,
			"sprite_interval_seconds": intervals[lib.ID],
			"auto_scrape_new":         settingBool(settings, libraryAutoScrapeSettingKey(lib.ID), false),
		})
	}
	c.JSON(200, gin.H{"items": items, "total": len(items)})
}

// adminDeleteLibrary 删除媒体库及其影片索引（不删磁盘文件），随后清缓存。
func (a *App) adminDeleteLibrary(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		apiError(c, 404, "not found")
		return
	}
	if err = a.db.DeleteIndexedLibrary(id); err != nil {
		if store.NotFound(err) {
			apiError(c, 404, "library not found")
			return
		}
		apiError(c, 500, err.Error())
		return
	}
	a.cache.Clear()
	slog.Info("删除媒体库", "library_id", id)
	c.Status(http.StatusNoContent)
}

// adminMoveLibrary 调整媒体库显示顺序。这个顺序同时决定管理端列表与
// Emby 客户端 /Users/{id}/Views 的库顺序，客户端下次刷新即可见。
func (a *App) adminMoveLibrary(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		apiError(c, 404, "not found")
		return
	}
	var req struct {
		Direction string `json:"direction"`
	}
	if c.ShouldBindJSON(&req) != nil || (req.Direction != "up" && req.Direction != "down") {
		apiError(c, 400, "direction must be up or down")
		return
	}
	if err = a.db.MoveLibrary(id, req.Direction == "up"); err != nil {
		if store.NotFound(err) {
			apiError(c, 404, "library not found")
			return
		}
		apiError(c, 500, err.Error())
		return
	}
	// 顺序变了，库列表与 Views 的缓存都要失效。
	a.cache.Clear()
	c.JSON(200, gin.H{"status": "success"})
}

// adminCoverLibrary resolves the library for the two cover mutation endpoints.
// All lookup errors retain their historical 404 response, not just missing rows.
func (a *App) adminCoverLibrary(c *gin.Context) (store.Library, bool) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		apiError(c, 404, "not found")
		return store.Library{}, false
	}
	lib, err := a.db.Library(id)
	if err != nil {
		apiError(c, 404, "library not found")
		return store.Library{}, false
	}
	return lib, true
}

// adminLibraryCover 上传媒体库封面：统一转 webp 落到库根目录的固定文件名，
// 优先级高于目录里自带的 poster/cover，也高于借用影片代表图。
func (a *App) adminLibraryCover(c *gin.Context) {
	lib, ok := a.adminCoverLibrary(c)
	if !ok {
		return
	}
	f, err := c.FormFile("file")
	if err != nil {
		apiError(c, 400, "file required")
		return
	}
	dest := filepath.Join(lib.Path, libraryCoverFileName)
	if err = saveUploadedWebP(f, dest); err != nil {
		apiError(c, 500, err.Error())
		return
	}
	a.invalidateImageTag(dest) // 同名文件被覆盖，立刻失效它的 tag 缓存
	a.cache.Clear()            // libraryCoverPath 的结果按 g:version 缓存，必须清
	slog.Info("上传媒体库封面", "library_id", lib.ID, "path", dest)
	c.JSON(200, gin.H{"status": "success", "path": dest})
}

// adminLibraryCoverDelete 移除上传的封面，回退到目录自带图或影片代表图。
func (a *App) adminLibraryCoverDelete(c *gin.Context) {
	lib, ok := a.adminCoverLibrary(c)
	if !ok {
		return
	}
	dest := filepath.Join(lib.Path, libraryCoverFileName)
	if err := os.Remove(dest); err != nil && !os.IsNotExist(err) {
		apiError(c, 500, err.Error())
		return
	}
	a.invalidateImageTag(dest)
	a.cache.Clear()
	slog.Info("移除媒体库封面", "library_id", lib.ID)
	c.Status(http.StatusNoContent)
}

func (a *App) adminAddLibrary(c *gin.Context) {
	var req struct {
		Name  string
		Path  string
		Paths []string
	}
	if c.ShouldBindJSON(&req) != nil {
		apiError(c, 400, "name and path required")
		return
	}
	paths := req.Paths
	if len(paths) == 0 && req.Path != "" {
		paths = []string{req.Path}
	}
	v, e := a.db.AddLibraryWithPaths(req.Name, paths)
	if e != nil {
		status := 400
		if errors.Is(e, store.ErrLibraryRootConflict) {
			status = 409
		}
		apiError(c, status, e.Error())
		return
	}
	a.cache.Clear()
	c.JSON(200, v)
}

func (a *App) adminUpdateLibrary(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		apiError(c, 404, "not found")
		return
	}
	var req struct {
		Name  string
		Path  string
		Paths []string
	}
	if c.ShouldBindJSON(&req) != nil {
		apiError(c, 400, "invalid library update")
		return
	}
	paths := req.Paths
	if len(paths) == 0 && req.Path != "" {
		paths = []string{req.Path}
	}
	v, e := a.db.UpdateLibrary(id, req.Name, paths)
	if e != nil {
		status := 400
		switch {
		case errors.Is(e, sql.ErrNoRows):
			status = 404
		case errors.Is(e, store.ErrLibraryRootConflict):
			status = 409
		}
		apiError(c, status, e.Error())
		return
	}
	a.cache.Clear()
	c.JSON(200, v)
}

func (a *App) startTask(kind string) int64 {
	a.taskMu.Lock()
	defer a.taskMu.Unlock()
	a.nextTaskID++
	id := a.nextTaskID
	now := time.Now().UTC().Format(time.RFC3339)
	a.tasks = append([]task{{ID: id, Type: kind, Status: "running", StartedAt: now}}, a.tasks...)
	if len(a.tasks) > 100 {
		a.tasks = a.tasks[:100]
	}
	slog.Info("任务开始", "task_id", id, "type", kind)
	// N-02：摘要落库是尽力而为；扫描入口会在 202 前单独确认写入。
	if err := a.db.UpsertTaskRecord(store.TaskRecord{ID: id, Type: kind, Status: "running", CreatedAt: now, StartedAt: now}); err != nil {
		slog.Warn("任务摘要写入失败", "task_id", id, "error", err)
	}
	return id
}

func (a *App) finishTask(id int64, err error) {
	a.finishTaskWithResult(id, err, "")
}

func (a *App) finishTaskWithResult(id int64, err error, result string) {
	a.taskMu.Lock()
	defer a.taskMu.Unlock()
	for i := range a.tasks {
		if a.tasks[i].ID != id {
			continue
		}
		now := time.Now().UTC().Format(time.RFC3339)
		a.tasks[i].EndedAt = now
		if err != nil {
			a.tasks[i].Status, a.tasks[i].Error = "failed", err.Error()
			slog.Error("任务失败", "task_id", id, "type", a.tasks[i].Type, "error", err)
			if e := a.db.FinishTaskRecord(id, "failed", now, err.Error(), result); e != nil {
				slog.Warn("任务摘要素更新失败", "task_id", id, "error", e)
			}
			return
		}
		a.tasks[i].Status = "success"
		slog.Info("任务成功", "task_id", id, "type", a.tasks[i].Type)
		if e := a.db.FinishTaskRecord(id, "success", now, "", result); e != nil {
			slog.Warn("任务摘要素更新失败", "task_id", id, "error", e)
		}
		return
	}
}

// finishTaskBusy 把任务记为「跳过」：上一轮尚未结束，本次不执行也不算失败。
func (a *App) finishTaskBusy(id int64, reason string) {
	a.taskMu.Lock()
	defer a.taskMu.Unlock()
	for i := range a.tasks {
		if a.tasks[i].ID != id {
			continue
		}
		now := time.Now().UTC().Format(time.RFC3339)
		a.tasks[i].EndedAt = now
		a.tasks[i].Status, a.tasks[i].Error = "skipped", reason
		slog.Info("任务跳过", "task_id", id, "type", a.tasks[i].Type, "reason", reason)
		if e := a.db.FinishTaskRecord(id, "skipped", now, reason, ""); e != nil {
			slog.Warn("任务摘要素更新失败", "task_id", id, "error", e)
		}
		return
	}
}

// errScanBusy 同一时刻只允许一个扫描任务，避免并发写库与进度互相覆盖。
var errScanBusy = errors.New("扫描正在进行中")

// beginScan / updateScanProgress / endScan 维护管理端可轮询的扫描进度。
// beginScan 返回 false 表示已有扫描在跑，或有探测/刮削占用着同一批 NFO。
func (a *App) beginScan(libraries int, taskID int64, mode scanner.ScanMode) bool {
	return a.beginScanFor(libraries, taskID, mode, 0)
}

func (a *App) beginScanFor(libraries int, taskID int64, mode scanner.ScanMode, scheduledID int64) bool {
	a.scanMu.Lock()
	defer a.scanMu.Unlock()
	if a.scanStatus.Running {
		return false
	}
	// 探测/刮削也在写同一批 NFO，且整库扫描的 DeleteMissingSources 需要独占遍历。
	if !a.claimNFOFor("scan", scheduledID) {
		return false
	}
	a.scanRunSeq++
	a.scanStatus = scanStatus{
		InstanceID: a.instanceID,
		RunID:      strconv.FormatUint(a.scanRunSeq, 10),
		TaskID:     taskID,
		Mode:       string(mode),
		Running:    true, Libraries: libraries, StartedAt: time.Now().UTC().Format(time.RFC3339),
	}
	return true
}

func (a *App) setScanLibrary(index int, library store.Library) {
	a.scanMu.Lock()
	defer a.scanMu.Unlock()
	a.scanStatus.LibraryIndex = index
	a.scanStatus.LibraryName = library.Name
	a.scanStatus.Total, a.scanStatus.Done, a.scanStatus.Current = 0, 0, ""
}

func (a *App) updateScanProgress(p scanner.Progress) {
	a.scanMu.Lock()
	defer a.scanMu.Unlock()
	a.scanStatus.LibraryName = p.LibraryName
	a.scanStatus.Total, a.scanStatus.Done, a.scanStatus.Current = p.Total, p.Done, p.Current
	a.scanStatus.Success, a.scanStatus.Pending = p.Result.Success, p.Result.Pending
	a.scanStatus.Skipped, a.scanStatus.Failed = p.Result.Skipped, p.Result.Failed
	a.scanStatus.UnreadableNFO = p.Result.UnreadableNFO
	a.scanStatus.GroupsTotal, a.scanStatus.GroupsDone = p.Result.GroupsTotal, p.Result.GroupsDone
	a.scanStatus.Unchanged, a.scanStatus.Added, a.scanStatus.Updated = p.Result.UnchangedGroups, p.Result.Added, p.Result.Updated
	a.scanStatus.Deleted = p.Result.Deleted
	a.scanStatus.IndexChanged = p.Result.IndexChanged
	a.scanStatus.CleanupDone = p.Result.CleanupPerformed
	a.scanStatus.Incomplete = p.Result.Incomplete
}

func (a *App) endScan(err error) {
	a.scanMu.Lock()
	a.scanStatus.Running = false
	a.scanStatus.FinishedAt = time.Now().UTC().Format(time.RFC3339)
	if err != nil {
		a.scanStatus.Error = err.Error()
		a.scanStatus.Incomplete = true
	} else {
		a.scanStatus.Done = a.scanStatus.Total
	}
	a.scanMu.Unlock()
	// 释放 NFO 通道放在 scanMu 之外：两把锁的获取顺序统一为
	// {scanMu|probeTaskMu|scrapeTaskMu} → nfoGate，混进同一临界区会形成反向依赖。
	a.releaseNFO("scan")
}

func (a *App) adminScanProgress(c *gin.Context) {
	a.scanMu.RLock()
	status := a.scanStatus
	a.scanMu.RUnlock()
	c.JSON(200, status)
}

// parseScanMode normalizes the public mode query/parameter. Missing defaults to
// incremental for 10k+ libraries: fingerprint-skipped groups avoid the full
// rewrite of movie_features/FTS. Explicit "full" remains available.
func parseScanMode(raw string) (scanner.ScanMode, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		return scanner.ScanModeIncremental, true
	case "full":
		return scanner.ScanModeFull, true
	case "incremental":
		return scanner.ScanModeIncremental, true
	default:
		return "", false
	}
}

func parseAllowEmptyRemoval(raw string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true":
		return true, true
	case "", "0", "false":
		return false, true
	default:
		return false, false
	}
}

// Parse before idempotent replay: malformed scope must never widen to all libraries.
func parseScanQuery(c *gin.Context) (int64, scanner.ScanMode, bool, bool) {
	values := c.Request.URL.Query()
	for _, key := range []string{"library_id", "mode", "allow_empty_removal", "root_marker_path", "root_marker_sha256"} {
		if value, present := values[key]; present && len(value) != 1 {
			apiError(c, http.StatusBadRequest, "duplicate scan parameter: "+key)
			return 0, "", false, false
		}
	}
	libraryID := int64(0)
	if _, present := values["library_id"]; present {
		raw := c.Query("library_id")
		var err error
		libraryID, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || libraryID < 0 {
			apiError(c, http.StatusBadRequest, "library_id must be nonnegative")
			return 0, "", false, false
		}
	}
	mode, ok := parseScanMode(c.Query("mode"))
	if !ok {
		apiError(c, http.StatusBadRequest, "mode must be full or incremental")
		return 0, "", false, false
	}
	if _, present := values["allow_empty_removal"]; present && strings.TrimSpace(c.Query("allow_empty_removal")) == "" {
		apiError(c, http.StatusBadRequest, "allow_empty_removal must not be empty")
		return 0, "", false, false
	}
	allowEmpty, ok := parseAllowEmptyRemoval(c.Query("allow_empty_removal"))
	if !ok {
		apiError(c, http.StatusBadRequest, "allow_empty_removal must be true or false")
		return 0, "", false, false
	}
	return libraryID, mode, allowEmpty, true
}

type scanRootMarker struct {
	Path   string
	SHA256 string
}

func normalizeScanMarker(path, digest string, pathPresent, digestPresent bool) (scanRootMarker, error) {
	if pathPresent != digestPresent {
		return scanRootMarker{}, fmt.Errorf("root_marker_path and root_marker_sha256 must be paired")
	}
	if !pathPresent {
		return scanRootMarker{}, nil
	}
	path = strings.TrimSpace(path)
	digest = strings.ToLower(strings.TrimSpace(digest))
	if path == "" || digest == "" {
		return scanRootMarker{}, fmt.Errorf("root marker pair must not be empty")
	}
	if err := scanner.ValidateRootMarkerOptions(scanner.ScanOptions{RootMarkerPath: path, RootMarkerSHA256: digest}); err != nil {
		return scanRootMarker{}, err
	}
	return scanRootMarker{Path: filepath.Clean(path), SHA256: digest}, nil
}

func scanMarkerQuery(c *gin.Context) (scanRootMarker, bool) {
	values := c.Request.URL.Query()
	for _, key := range []string{"root_marker_path", "root_marker_sha256"} {
		if value, present := values[key]; present && len(value) != 1 {
			apiError(c, http.StatusBadRequest, "duplicate scan parameter: "+key)
			return scanRootMarker{}, false
		}
	}
	_, pathPresent := values["root_marker_path"]
	_, digestPresent := values["root_marker_sha256"]
	marker, err := normalizeScanMarker(c.Query("root_marker_path"), c.Query("root_marker_sha256"), pathPresent, digestPresent)
	if err != nil {
		apiError(c, http.StatusBadRequest, err.Error())
		return scanRootMarker{}, false
	}
	return marker, true
}

// scanLibraries 扫描指定媒体库（libraryID=0 表示全部）。扫描即重建：
// 逐文件 upsert，收尾按磁盘现状删除失效索引行，再清缓存。
func (a *App) scanLibraries(libraryID, taskID int64, mode scanner.ScanMode, allowEmptyRemoval bool, markers ...scanRootMarker) (scanner.Result, error) {
	return a.scanLibrariesWithDiscovery(libraryID, taskID, mode, allowEmptyRemoval, false, 0, markers...)
}

func (a *App) scanLibrariesWithDiscovery(libraryID, taskID int64, mode scanner.ScanMode, allowEmptyRemoval, discovery bool, scheduledID int64, markers ...scanRootMarker) (scanner.Result, error) {
	marker := scanRootMarker{}
	if len(markers) > 0 {
		marker = markers[0]
	}
	libraries, err := a.db.Libraries()
	if err != nil {
		return scanner.Result{}, err
	}
	selected := make([]store.Library, 0, len(libraries))
	for _, library := range libraries {
		if libraryID != 0 && library.ID != libraryID {
			continue
		}
		selected = append(selected, library)
	}
	if len(selected) == 0 {
		return scanner.Result{}, sql.ErrNoRows
	}
	if !a.beginScanFor(len(selected), taskID, mode, scheduledID) {
		return scanner.Result{}, errScanBusy
	}
	// 用 defer 释放扫描状态与 NFO 写入通道：中途 panic 时若走不到 endScan，
	// nfoOwner 会永久停留在 "scan"，此后探测/刮削全部被拒（需要重启才能恢复）。
	result := scanner.Result{Mode: string(mode)}
	var scanErr error
	scanEnded := false
	defer func() {
		if !scanEnded {
			a.scanMu.Lock()
			a.scanStatus.LibraryResults = result.LibraryResults
			a.scanMu.Unlock()
			a.endScan(scanErr)
		}
	}()
	result.LibraryResults = make([]scanner.LibraryResult, len(selected))
	for index, library := range selected {
		result.LibraryResults[index] = scanner.LibraryResult{LibraryID: library.ID, LibraryItemID: externalLibraryID(library.ID), Name: library.Name, CleanupReason: "not_attempted"}
	}
	newMovies := make(map[int64][]int64)
	for index, library := range selected {
		a.setScanLibrary(index+1, library)
		slog.Info("正在扫描媒体库", "library_id", library.ID, "name", library.Name, "path", library.Path)
		current, err := scanner.ScanWithOptions(a.rootCtx, a.db, library,
			scanner.ScanOptions{Mode: mode, AllowEmptyRemoval: allowEmptyRemoval, RootMarkerPath: marker.Path, RootMarkerSHA256: marker.SHA256}, a.updateScanProgress)
		// Merge first: a failed library may still have committed earlier groups,
		// and those counts must survive into the partial result.
		result.Merge(current)
		if len(current.RefreshTags) > 0 {
			a.invalidateImageTag(current.RefreshTags...)
		}
		entry := &result.LibraryResults[index]
		entry.Added, entry.AddedPending = current.Added, current.AddedPending
		entry.Updated, entry.Deleted = current.Updated, current.Deleted
		entry.UpdateReasons = current.UpdateReasons
		if discovery && len(current.AddedMissingNFOIDs) != 0 {
			newMovies[library.ID] = current.AddedMissingNFOIDs
		}
		entry.CleanupPerformed = current.CleanupPerformed
		switch {
		case current.CleanupPerformed:
			entry.CleanupReason = ""
		case errors.Is(err, scanner.ErrReconcileBlocked):
			entry.CleanupReason = "empty_inventory"
		case err != nil:
			entry.CleanupReason = "scan_error"
		default:
			entry.CleanupReason = "incomplete_inventory"
		}
		if err != nil {
			slog.Error("媒体库扫描失败", "library", library.Name, "error", err,
				"added", current.Added, "updated", current.Updated, "deleted", current.Deleted)
			scanErr = err
			break
		}
		slog.Info("媒体库扫描完成", "library", library.Name, "mode", current.Mode,
			"groups", current.GroupsTotal, "unchanged", current.UnchangedGroups,
			"added", current.Added, "updated", current.Updated, "deleted", current.Deleted,
			"success", current.Success, "pending", current.Pending,
			"skipped", current.Skipped, "failed", current.Failed)
	}
	// endScan 由上面的 defer 负责调用（panic 时也必须释放）。缓存只在业务
	// 索引确有提交时失效：unchanged 扫描不推进版本，也不该清空热缓存。
	if result.IndexChanged {
		a.cache.Clear()
	}
	var runDiscovery func()
	if len(newMovies) > 0 {
		result.AutoScrape, runDiscovery = a.prepareScanDiscovery(taskID, newMovies, scanErr == nil && result.IndexChanged)
	}
	a.scanMu.Lock()
	a.scanStatus.LibraryResults = result.LibraryResults
	a.scanMu.Unlock()
	a.endScan(scanErr)
	scanEnded = true
	if runDiscovery != nil {
		runDiscovery()
	} else if scanErr == nil && result.IndexChanged {
		a.maybeAutoCovers()
	}
	return result, scanErr
}

// scanning 返回当前是否已有扫描在跑（仅用于提前拒绝，真正的互斥由 beginScan 保证）。
func (a *App) scanning() bool {
	a.scanMu.RLock()
	defer a.scanMu.RUnlock()
	return a.scanStatus.Running
}

func (a *App) adminScan(c *gin.Context) {
	// v2 弃用登记：同步扫描由 /api/admin/tasks/scan 替代，旧入口保留到 Sunset。
	markDeprecated(c, legacySyncScan)
	libraryID, mode, allowEmpty, ok := parseScanQuery(c)
	if !ok {
		return
	}
	marker, ok := scanMarkerQuery(c)
	if !ok {
		return
	}
	if a.scanning() {
		apiError(c, http.StatusConflict, errScanBusy.Error())
		return
	}
	if !a.admitAdminOperation(c) {
		return
	}
	taskID := a.startTask("scan")
	result, err := a.scanLibrariesWithDiscovery(libraryID, taskID, mode, allowEmpty, true, 0, marker)
	a.finishTask(taskID, err)
	if err != nil {
		if errors.Is(err, errScanBusy) {
			apiError(c, http.StatusConflict, err.Error())
			return
		}
		if store.NotFound(err) {
			apiError(c, 404, "library not found")
			return
		}
		apiError(c, 500, err.Error())
		return
	}
	c.JSON(200, result)
}

// adminReindex 全库重建索引（与扫描同一路径，仅范围是全部媒体库）。
func (a *App) adminReindex(c *gin.Context) {
	marker, ok := scanMarkerQuery(c)
	if !ok {
		return
	}
	if a.scanning() {
		apiError(c, http.StatusConflict, errScanBusy.Error())
		return
	}
	if !a.admitAdminOperation(c) {
		return
	}
	slog.Info("开始重建索引")
	taskID := a.startTask("reindex")
	result, err := a.scanLibraries(0, taskID, scanner.ScanModeFull, false, marker)
	a.finishTask(taskID, err)
	if err != nil {
		if errors.Is(err, errScanBusy) {
			apiError(c, http.StatusConflict, err.Error())
			return
		}
		if store.NotFound(err) {
			c.JSON(200, result)
			return
		}
		apiError(c, 500, err.Error())
		return
	}
	slog.Info("重建索引完成", "success", result.Success, "pending", result.Pending,
		"skipped", result.Skipped, "failed", result.Failed)
	c.JSON(200, result)
}

func (a *App) adminItems(c *gin.Context) {
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "100"))
	if limit < 1 || limit > 1000 {
		limit = 100
	}
	offset, _ := strconv.Atoi(c.DefaultQuery("offset", "0"))
	if offset < 0 {
		offset = 0
	}
	// library_id 为 0/缺省表示「全部媒体库」——媒体墙的库筛选 Tab 走这里。
	libraryID, _ := strconv.ParseInt(c.Query("library_id"), 10, 64)
	libraryID, _ = parseLibraryExternal(libraryID)
	// 状态筛选直接透传：status=needs_attention 由 store 翻译成「pending 且刮削出错」，
	// 与 scrape=failed 时代不同，这里不再需要先把 status 提升为「不限状态」。
	// genre/tag/studio/person/collection 来自详情抽屉的实体跳转（点演员/类型/厂商/合集）。
	ms, total, err := a.db.SearchAdmin(store.AdminQuery{
		LibraryID:  libraryID,
		Term:       c.Query("search"),
		Status:     c.Query("status"),
		Protocol:   strings.ToLower(c.Query("source_protocol")),
		Genre:      c.Query("genre"),
		Tag:        c.Query("tag"),
		Studio:     c.Query("studio"),
		Person:     c.Query("person"),
		Collection: c.Query("collection"),
		SortBy:     c.DefaultQuery("sort", "title"),
		Desc:       strings.EqualFold(c.Query("order"), "desc"),
		Limit:      limit,
		Offset:     offset,
	})
	if err != nil {
		apiError(c, 500, err.Error())
		return
	}
	// 媒体墙需要观看状态（已看/收藏/进度）做角标与进度条。
	ids := make([]int64, 0, len(ms))
	for _, movie := range ms {
		ids = append(ids, movie.ID)
	}
	dataMap, ok := a.itemDataFor(c, ids)
	if !ok {
		return
	}
	userData := make(map[string]gin.H, len(dataMap))
	for id, data := range dataMap {
		userData[strconv.FormatInt(id, 10)] = gin.H{
			"played": data.Played, "favorite": data.IsFavorite,
			"position_ticks": data.PositionTicks, "play_count": data.PlayCount,
		}
	}
	c.JSON(200, gin.H{"items": ms, "total": total, "limit": limit, "offset": offset, "userdata": userData})
}

func (a *App) adminDelete(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		apiError(c, 404, "not found")
		return
	}
	movie, err := a.db.DeleteIndexedMovieSnapshot(id)
	if err != nil {
		if store.NotFound(err) {
			apiError(c, 404, "not found")
			return
		}
		apiError(c, 500, err.Error())
		return
	}
	a.cache.Clear()
	a.notifyMovieDeleted(c, movie)
	c.Status(http.StatusNoContent)
}

// editRequest 元数据编辑请求体。指针字段为空表示「本次不修改该字段」。
//
// 只保留可编辑的元数据项：源地址（.strm 路径与媒体直链）不在这里——
// 换源继续走「重读源」链路，避免两条改源路径互相打架。
type editRequest struct {
	Title         *string   `json:"title"`
	Number        *string   `json:"number"`
	OriginalTitle *string   `json:"original_title"`
	Plot          *string   `json:"plot"`
	Year          *int      `json:"year"`
	Genres        *[]string `json:"genres"`
	Tags          *[]string `json:"tags"`
	Studios       *[]string `json:"studios"`
	Maker         *string   `json:"maker"`
	Label         *string   `json:"label"`
	LockedFields  *[]string `json:"locked_fields"`
	LockData      *bool     `json:"lock_data"`
}

// adminEdit 编辑影片元数据。
//
// 只写 NFO，不写 movies 表：元数据真源是 NFO，索引由 `RescanOne` 重建——
// 直接 UpsertMovie 会把状态写回 success，人工录入的分类就留不住了
// （重扫时 scanner 会按库里已有的 manual 集合保留它）。
func (a *App) adminEdit(c *gin.Context) { a.adminEditMode(c, false) }

func (a *App) adminPatch(c *gin.Context) { a.adminEditMode(c, true) }

func (a *App) adminEditMode(c *gin.Context, strict bool) {
	id, e := strconv.ParseInt(c.Param("id"), 10, 64)
	if e != nil {
		apiError(c, 404, "not found")
		return
	}
	var req editRequest
	if strict {
		req, e = decodeEditPatch(c.Request.Body)
	} else {
		e = c.ShouldBindJSON(&req)
	}
	if e != nil {
		message := "invalid json"
		if strict {
			message = "invalid metadata fields"
		}
		apiError(c, 400, message)
		return
	}
	if req.LockedFields != nil {
		for _, field := range *req.LockedFields {
			if strings.ContainsAny(field, "|\r\n") {
				apiError(c, 400, "字段锁名称不能包含分隔符或换行")
				return
			}
		}
	}
	// 覆盖 NFO、manual 标记和索引刷新必须处于同一通道内，阻止旧扫描结果回写。
	if !a.claimNFO("edit") {
		apiError(c, http.StatusConflict, a.nfoBusyOwner()+"正在进行中，请稍后再试")
		return
	}
	defer a.releaseNFO("edit")
	m, e := a.db.Movie(id)
	if e != nil {
		apiError(c, 404, "not found")
		return
	}
	nfoPath := editNFOPath(m)
	if _, e = nfo.Read(nfoPath); e != nil && !errors.Is(e, os.ErrNotExist) {
		apiError(c, 400, "nfo 不可读: "+e.Error())
		return
	}
	// 走标签级更新而不是「读成结构体 → 整体重写」：NFO 里可能有外部工具写的
	// 扩展标签，整体重写会静默丢掉它们（见 internal/nfo/update.go 的说明）。
	// Overwrite=true：人工显式覆盖。旧PUT空值不修改；新PATCH独立传清空标签。
	fields := nfo.ScrapeFields{Overwrite: true, ManualEdit: true, LockedFields: req.LockedFields, LockData: req.LockData}
	if req.Title != nil {
		fields.Title = strings.TrimSpace(*req.Title)
	}
	if req.Number != nil {
		fields.Number = strings.TrimSpace(*req.Number)
	}
	if req.OriginalTitle != nil {
		fields.OriginalTitle = strings.TrimSpace(*req.OriginalTitle)
	}
	if req.Plot != nil {
		fields.Plot = strings.TrimSpace(*req.Plot)
	}
	if req.Year != nil {
		fields.Year = *req.Year
	}
	if req.Genres != nil {
		fields.Genres = trimList(*req.Genres)
	}
	if req.Tags != nil {
		fields.Tags = trimList(*req.Tags)
	}
	if req.Studios != nil {
		fields.Studios = trimList(*req.Studios)
	}
	if req.Maker != nil {
		fields.Maker = strings.TrimSpace(*req.Maker)
	}
	if req.Label != nil {
		fields.Label = strings.TrimSpace(*req.Label)
	}
	if strict {
		fields.ClearFields = req.clearTags()
	}
	if e = nfo.UpdateScraped(nfoPath, fields); e != nil {
		apiError(c, 500, e.Error())
		return
	}
	// 文件已经落盘；后续任何失败必须表达为部分成功，不能伪报保存失败或全成功。
	a.finishEditedNFO(c, m, nfoPath, "")
}

// trimList 去掉列表项首尾空白并丢弃空项；返回非 nil 空切片表示「清空该列表」。
func trimList(values []string) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			out = append(out, value)
		}
	}
	return out
}

func (a *App) adminReread(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		apiError(c, 404, "not found")
		return
	}
	if !a.claimNFO("edit") {
		apiError(c, http.StatusConflict, a.nfoBusyOwner()+"正在进行中，请稍后再试")
		return
	}
	defer a.releaseNFO("edit")
	movie, err := a.db.Movie(id)
	if err != nil {
		apiError(c, 404, "not found")
		return
	}
	libraries, err := a.db.Libraries()
	if err != nil {
		apiError(c, 500, err.Error())
		return
	}
	var library store.Library
	for _, candidate := range libraries {
		if candidate.ID == movie.LibraryID {
			library = candidate
			break
		}
	}
	if library.ID == 0 {
		apiError(c, 404, "library not found")
		return
	}
	// 单文件重扫：整库重扫在「点一条重读源」这种场景下代价过高，
	// 且会顺带触发 DeleteMissingSources，风险与收益不成比例。
	result, err := scanner.RescanOne(a.db, library, movie.SourcePath)
	if err != nil {
		apiError(c, 500, err.Error())
		return
	}
	movie, err = a.db.Movie(id)
	if err != nil {
		apiError(c, 404, "source no longer indexed")
		return
	}
	a.cache.Clear()
	response := gin.H{"status": movie.Status, "protocol": movie.SourceProtocol}
	if result.UnreadableNFO > 0 {
		// NFO 在但读不出来：元数据被有意保留，操作者必须知道这次没读到文件。
		response["nfo_unreadable"] = true
		response["warning"] = "NFO 存在但无法解析，已保留原元数据"
	}
	c.JSON(200, response)
}

// atomicWriteStep 在临时文件写完、改名之前调用；测试用它卡住「写了一半」的窗口。
type atomicWriteStep func(tmpPath, destination string)

// writeFileAtomic 把 write 写到 destination 的同目录唯一临时名，再 rename 原子替换。
//
// 为什么要唯一临时名：改造前固定用 destination+".tmp"，两个写入者（两次上传、
// 或上传与刮削器同时写同一张海报）会共用同一个临时文件——后到者 truncate/覆盖
// 前一个还在写的内容，rename 后目标文件就可能是半截的。唯一临时名让每个写入者
// 各写各的，读者在 rename 之前只会看到旧文件，rename 之后看到完整的新文件。
// 失败时清理临时文件，不留垃圾。
func writeFileAtomic(destination string, write func(tmpPath string) error, beforeRename atomicWriteStep) (err error) {
	dir, base := filepath.Split(destination)
	if dir == "" {
		dir = "."
	}
	file, err := os.CreateTemp(dir, base+".*.tmp")
	if err != nil {
		return err
	}
	tmp := file.Name()
	if closeErr := file.Close(); closeErr != nil {
		_ = os.Remove(tmp)
		return closeErr
	}
	defer func() {
		if err != nil {
			_ = os.Remove(tmp)
		}
	}()
	if err = write(tmp); err != nil {
		return err
	}
	// os.CreateTemp 建的是 0600，沿用改造前「os.Create 后 rename」的 0644，
	// 免得改名后封面/缓存的权限被悄悄收紧。
	if err = os.Chmod(tmp, 0o644); err != nil {
		return err
	}
	if beforeRename != nil {
		beforeRename(tmp, destination)
	}
	return os.Rename(tmp, destination)
}

func saveUploadedWebP(header *multipart.FileHeader, destination string) error {
	file, err := header.Open()
	if err != nil {
		return err
	}
	defer file.Close()
	return writeFileAtomic(destination, func(tmpPath string) error {
		return imageutil.EncodeWebP(file, tmpPath)
	}, nil)
}

func (a *App) adminImage(c *gin.Context) {
	id, _ := strconv.ParseInt(c.Param("id"), 10, 64)
	m, e := a.db.Movie(id)
	if e != nil {
		c.Status(404)
		return
	}
	f, e := c.FormFile("file")
	if e != nil {
		apiError(c, 400, "file required")
		return
	}
	kind := strings.ToLower(c.Param("kind"))
	names := map[string]string{"poster": "poster.webp", "primary": "poster.webp", "backdrop": "fanart.webp", "fanart": "fanart.webp", "landscape": "landscape.webp"}
	name, ok := names[kind]
	if !ok {
		apiError(c, 400, "unsupported image kind")
		return
	}
	dest := filepath.Join(m.OutputDir, name)
	if e = saveUploadedWebP(f, dest); e != nil {
		apiError(c, 500, e.Error())
		return
	}
	// 同名图片被覆盖，立即失效它的 tag 缓存，否则客户端几分钟内仍拿旧图。
	a.invalidateImageTag(dest)
	// Do not write the pre-upload Movie snapshot back over concurrent edits.
	// This transaction covers the indexed path and versions, not the saved file.
	e = a.db.SetIndexedImage(id, kind, dest)
	a.cache.Clear()
	if e != nil {
		c.JSON(500, gin.H{"error": "image saved but index update failed", "code": "IMAGE_INDEX_FAILED", "saved": true, "indexed": false})
		return
	}
	a.notifyIndexedUpdate(c, id)
	c.JSON(200, gin.H{"status": "success", "path": dest})
}

func (a *App) adminSettings(c *gin.Context) {
	c.JSON(200, gin.H{
		"listen":       a.cfg.Addr(),
		"db_path":      a.cfg.DBPath,
		"debug":        a.cfg.Debug,
		"cache":        a.cacheBackend,
		"redis_addr":   a.cfg.RedisAddr,
		"redis_db":     a.cfg.RedisDB,
		"redis_online": a.cacheOnline,
		// D01：0 表示登录会话永不过期。
		"session_ttl_days": a.cfg.SessionTTLDays,
		"ffprobe_path":     a.ffprobePath,
		"ffprobe_error":    a.ffprobeError,
		// DB-10：启动回填进度，大库预热期间给运维一个可见口径。
		"features_backfill": a.db.FeatureBackfillStatus(),
	})
}

// adminTasks 返回进程内实时任务与持久摘要的并集：同一 id 以内存状态为准，
// 重启前未完成的行由启动标记为 interrupted，重启后仍可查询。
func (a *App) adminTasks(c *gin.Context) {
	a.taskMu.Lock()
	items := append([]task(nil), a.tasks...)
	a.taskMu.Unlock()
	records, err := a.db.ListTaskRecords(100)
	if err != nil {
		// 摘要不可读时仍返回实时列表，并明确标出历史缺失。
		records = nil
		slog.Warn("任务摘要读取失败", "error", err)
	}
	seen := make(map[int64]bool, len(items))
	for _, item := range items {
		seen[item.ID] = true
	}
	results := make(map[int64]json.RawMessage, len(records))
	for _, rec := range records {
		if strings.TrimSpace(rec.ResultJSON) != "" {
			results[rec.ID] = json.RawMessage(rec.ResultJSON)
		}
	}
	merged := make([]task, 0, len(items)+len(records))
	merged = append(merged, items...)
	// 实时任务以内存状态为准，但完成结果只写在持久摘要里，按 id 回填。
	for i := range merged {
		if result, ok := results[merged[i].ID]; ok {
			merged[i].Result = result
		}
	}
	for _, rec := range records {
		if seen[rec.ID] {
			continue
		}
		merged = append(merged, task{ID: rec.ID, Type: rec.Type, Status: rec.Status, StartedAt: rec.StartedAt, EndedAt: rec.FinishedAt, Error: rec.Error, Result: results[rec.ID]})
	}
	// 内存与摘要各自按 id 降序；合并后按 id 降序截断。
	for i := 1; i < len(merged); i++ {
		for j := i; j > 0 && merged[j].ID > merged[j-1].ID; j-- {
			merged[j], merged[j-1] = merged[j-1], merged[j]
		}
	}
	if len(merged) > 100 {
		merged = merged[:100]
	}
	active := a.activeTaskProgress()
	running := false
	for i := range merged {
		item := &merged[i]
		if item.Status == "running" {
			item.Progress = active[item.ID]
		}
		running = running || item.Status == "running" || item.Status == "queued"
	}
	c.JSON(200, gin.H{"items": merged, "running": running, "history_error": err != nil})
}

func (a *App) adminStatus(c *gin.Context) {
	result := gin.H{}
	for _, status := range []string{"success", "manual", "pending"} {
		count, err := a.db.CountByStatus(status)
		if err != nil {
			apiError(c, 500, err.Error())
			return
		}
		result[status] = count
	}
	c.JSON(200, result)
}

// —— API 密钥管理：密钥可作 X-Emby-Token / api_key 直接调用 Emby 接口 ——

// API 密钥是管理员凭据（D02，2026-10-17 已确认）：当前单用户版本中
// 任何密钥都可调用全部管理与 Emby 接口；未来引入多用户后，非管理员用户
// 不得创建或管理 API 密钥。列表当前仍返回密钥原文，属 BE-03/D03 的
// 摘要与 key_id 迁移边界，迁移前不要据此宣称「列表最小披露」。
func (a *App) adminAPIKeys(c *gin.Context) {
	keys, err := a.db.APIKeys()
	if err != nil {
		apiError(c, 500, err.Error())
		return
	}
	c.JSON(200, gin.H{"items": keys, "total": len(keys)})
}

func (a *App) adminCreateAPIKey(c *gin.Context) {
	var req struct {
		Name string `json:"name"`
	}
	if c.ShouldBindJSON(&req) != nil || strings.TrimSpace(req.Name) == "" {
		apiError(c, 400, "name required")
		return
	}
	actor, _ := currentUser(c)
	key, err := a.db.AdminCreateAPIKey(actor, req.Name)
	if a.adminPermissionError(c, err) {
		return
	}
	if err != nil {
		apiError(c, 500, err.Error())
		return
	}
	slog.Info("创建 API 密钥")
	c.JSON(200, key)
}

func (a *App) adminDeleteAPIKey(c *gin.Context) {
	key := c.Param("key")
	var expectedVersion int64
	if match := strings.TrimSpace(c.GetHeader("If-Match")); match != "" {
		_, version, err := parseAPIKeyIfMatch(match)
		if err != nil {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{
				"error": "If-Match 格式不合法", "code": "API_KEY_PRECONDITION_INVALID",
			})
			return
		}
		expectedVersion = version
	}
	actor, _ := currentUser(c)
	if err := a.db.AdminDeleteAPIKey(actor, key, expectedVersion); err != nil {
		if a.adminPermissionError(c, err) {
			return
		}
		switch {
		case errors.Is(err, store.ErrAPIKeyNotFound):
			apiError(c, 404, "key not found")
		case errors.Is(err, store.ErrAPIKeyVersionStale):
			c.AbortWithStatusJSON(http.StatusPreconditionFailed, gin.H{
				"error": "密钥版本已变化，请刷新后重试", "code": "API_KEY_VERSION_STALE",
			})
		default:
			apiError(c, 500, err.Error())
		}
		return
	}
	a.cache.Delete("apikey:" + key)
	// Even a prefix is credential material; names may also contain pasted secrets.
	slog.Info("删除 API 密钥")
	c.Status(http.StatusNoContent)
}
