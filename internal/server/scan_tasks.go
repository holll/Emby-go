package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"emby-go/internal/scanner"
	"emby-go/internal/store"
)

// D10（已批）：长扫描改为进程内任务表 + 202/task_id + 1 小时幂等键。
// N-02：摘要同步落库（202 前确认写入），重启后状态标为 interrupted；执行器
// 状态仍在内存，重启不恢复、不补跑；旧同步 POST /api/admin/scan 保留到验收
// 集通过；任务表容量 200，满时只淘汰已完成任务，全在跑则拒绝。
const (
	scanTaskCapacity  = 200
	scanIdemTTL       = time.Hour
	maxIdempotencyKey = 128
)

var (
	errScanTaskCapacity = errors.New("任务表已满：没有可淘汰的已完成任务")
	errScanTaskNotFound = errors.New("task not found")
	errScanIdemConflict = errors.New("Idempotency-Key 已用于不同参数的请求")
)

type asyncScanTask struct {
	ID               int64           `json:"task_id"`
	Type             string          `json:"type"`
	Status           string          `json:"status"` // queued/running/succeeded/failed/skipped
	LibraryID        int64           `json:"library_id"`
	Mode             string          `json:"mode,omitempty"`
	AllowEmpty       bool            `json:"allow_empty_removal,omitempty"`
	CreatedAt        string          `json:"created_at"`
	StartedAt        string          `json:"started_at,omitempty"`
	FinishedAt       string          `json:"finished_at,omitempty"`
	Result           *scanner.Result `json:"result,omitempty"`
	Error            string          `json:"error,omitempty"`
	IdemKey          string          `json:"-"`
	IdemDigest       string          `json:"-"`
	RootMarkerPath   string          `json:"root_marker_path,omitempty"`
	RootMarkerSHA256 string          `json:"root_marker_sha256,omitempty"`
}

type scanIdemEntry struct {
	taskID int64
	at     time.Time
}

func (t asyncScanTask) finished() bool {
	switch t.Status {
	case "succeeded", "failed", "skipped":
		return true
	}
	return false
}

// registerScanTask 登记一个已由 startTask 分配 ID 的任务。幂等键命中时直接
// 返回已有任务（created=false）。容量裁剪与幂等过期在同一把锁内完成。
func (a *App) registerScanTask(id int64, kind string, libraryID int64, mode scanner.ScanMode, allowEmpty bool, digest, idemKey string, now time.Time, markers ...scanRootMarker) (asyncScanTask, bool, error) {
	a.scanTaskMu.Lock()
	defer a.scanTaskMu.Unlock()
	// 关停门：rootCtx 门在已持有的 scanTaskMu 内判断（与 artwork.go 同一写法），
	// 保证「不会被 workerWG.Wait 覆盖的登记」一定发生在 Wait 之前：关停后
	// 不再登记任务、不再占容量，也不再回放幂等结果（那些任务不会再被执行）。
	if a.rootCtx.Err() != nil {
		return asyncScanTask{}, false, errServerShuttingDown
	}
	a.pruneScanIdemLocked(now)
	if idemKey != "" {
		if entry, ok := a.scanTaskIdem[idemKey]; ok {
			if task, ok := a.scanTasks[entry.taskID]; ok {
				if task.IdemDigest != digest {
					return asyncScanTask{}, false, errScanIdemConflict
				}
				return *task, false, nil
			}
			delete(a.scanTaskIdem, idemKey)
		}
	}
	// Check busy only after the locked replay check so concurrent identical
	// submissions still replay even if the first worker has already started.
	if a.scanning() {
		return asyncScanTask{}, false, errScanBusy
	}
	for len(a.scanTaskOrder) >= scanTaskCapacity {
		evicted := false
		for i, candidate := range a.scanTaskOrder {
			task, ok := a.scanTasks[candidate]
			if !ok || !task.finished() {
				continue
			}
			delete(a.scanTasks, candidate)
			a.scanTaskOrder = append(a.scanTaskOrder[:i], a.scanTaskOrder[i+1:]...)
			for key, entry := range a.scanTaskIdem {
				if entry.taskID == candidate {
					delete(a.scanTaskIdem, key)
				}
			}
			evicted = true
			break
		}
		if !evicted {
			return asyncScanTask{}, false, errScanTaskCapacity
		}
	}
	createdAt := now.UTC().Format(time.RFC3339)
	// 202 前的可靠登记：写库失败即拒绝受理，避免「页面显示已提交、重启后查不到」。
	if err := a.db.UpsertTaskRecord(store.TaskRecord{
		ID: id, Type: kind, Status: "queued", LibraryID: libraryID, Mode: string(mode),
		AllowEmpty: allowEmpty, CreatedAt: createdAt,
	}); err != nil {
		return asyncScanTask{}, false, err
	}
	task := &asyncScanTask{
		ID:         id,
		Type:       kind,
		Status:     "queued",
		LibraryID:  libraryID,
		Mode:       string(mode),
		AllowEmpty: allowEmpty,
		CreatedAt:  createdAt,
		IdemKey:    idemKey,
		IdemDigest: digest,
	}
	if len(markers) > 0 {
		task.RootMarkerPath = markers[0].Path
		task.RootMarkerSHA256 = markers[0].SHA256
	}
	a.scanTasks[id] = task
	a.scanTaskOrder = append(a.scanTaskOrder, id)
	if idemKey != "" {
		a.scanTaskIdem[idemKey] = scanIdemEntry{taskID: id, at: now}
	}
	return *task, true, nil
}

func (a *App) pruneScanIdemLocked(now time.Time) {
	for key, entry := range a.scanTaskIdem {
		if now.Sub(entry.at) > scanIdemTTL {
			delete(a.scanTaskIdem, key)
		}
	}
}

// replayScanTask 返回 1 小时内同幂等键对应的任务。
func (a *App) replayScanTask(key string, now time.Time) (asyncScanTask, bool) {
	if key == "" {
		return asyncScanTask{}, false
	}
	a.scanTaskMu.Lock()
	defer a.scanTaskMu.Unlock()
	a.pruneScanIdemLocked(now)
	entry, ok := a.scanTaskIdem[key]
	if !ok {
		return asyncScanTask{}, false
	}
	task, ok := a.scanTasks[entry.taskID]
	if !ok {
		delete(a.scanTaskIdem, key)
		return asyncScanTask{}, false
	}
	return *task, true
}

func (a *App) scanTaskByID(id int64) (asyncScanTask, error) {
	a.scanTaskMu.Lock()
	defer a.scanTaskMu.Unlock()
	task, ok := a.scanTasks[id]
	if !ok {
		return asyncScanTask{}, errScanTaskNotFound
	}
	return *task, nil
}

func (a *App) setScanTaskRunning(id int64) {
	now := time.Now().UTC().Format(time.RFC3339)
	a.scanTaskMu.Lock()
	defer a.scanTaskMu.Unlock()
	if task, ok := a.scanTasks[id]; ok {
		task.Status = "running"
		task.StartedAt = now
	}
	if err := a.db.SetTaskRecordStarted(id, now); err != nil {
		slog.Warn("任务摘要开始时间更新失败", "task_id", id, "error", err)
	}
}

func (a *App) finishScanTask(id int64, status string, result *scanner.Result, err error) {
	now := time.Now().UTC().Format(time.RFC3339)
	raw := ""
	if result != nil {
		if b, marshalErr := json.Marshal(result); marshalErr == nil {
			raw = string(b)
		} else {
			slog.Warn("任务摘要结果序列化失败", "task_id", id, "error", marshalErr)
		}
	}
	errMsg := ""
	a.scanTaskMu.Lock()
	defer a.scanTaskMu.Unlock()
	if task, ok := a.scanTasks[id]; ok {
		task.Status = status
		task.FinishedAt = now
		task.Result = result
		if err != nil {
			task.Error = err.Error()
		}
		errMsg = task.Error
	}
	if e := a.db.FinishTaskRecord(id, status, now, errMsg, raw); e != nil {
		slog.Warn("任务摘要终态更新失败", "task_id", id, "error", e)
	}
}

// adminSubmitScan 是异步扫描入口（新路径 /api/admin/tasks/scan）。
// 成功 202 + task_id；扫描已在进行中 409；任务表满 429；幂等键 1 小时内重放。
func (a *App) adminSubmitScan(c *gin.Context) {
	now := time.Now()
	libraryID, mode, allowEmpty, ok := parseScanQuery(c)
	if !ok {
		return
	}
	marker, ok := scanMarkerQuery(c)
	if !ok {
		return
	}
	digest := fmt.Sprintf("v3|scan|library=%d|mode=%s|empty=%t|marker=%q|sha256=%s", libraryID, mode, allowEmpty, marker.Path, marker.SHA256)
	key := strings.TrimSpace(c.GetHeader("Idempotency-Key"))
	if key != "" {
		if len(key) > maxIdempotencyKey {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Idempotency-Key 过长", "code": "IDEMPOTENCY_KEY_TOO_LONG"})
			return
		}
		if task, ok := a.replayScanTask(key, now); ok {
			// Same key + different normalized request is a conflict, not a replay.
			if task.IdemDigest != digest {
				c.JSON(http.StatusConflict, gin.H{"error": "Idempotency-Key 已用于不同参数的请求", "code": "IDEMPOTENCY_CONFLICT"})
				return
			}
			c.JSON(http.StatusAccepted, gin.H{
				"task_id": task.ID, "status": task.Status, "library_id": task.LibraryID,
				"mode": task.Mode, "created_at": task.CreatedAt, "replayed": true,
			})
			return
		}
	}
	if !a.admitAdminOperation(c) {
		return
	}
	// 关停门：登记门关闭（收到退出信号）时直接 503，不再分配 task_id、
	// 不再写任务表——这些任务在 drain 期间不会再被执行。
	release, ok := a.beginWorkerHTTP(c)
	if !ok {
		return
	}
	started := false
	defer func() {
		if !started {
			release()
		}
	}()
	taskID := a.startTask("scan")
	task, created, err := a.registerScanTask(taskID, "scan", libraryID, mode, allowEmpty, digest, key, now, marker)
	if err != nil {
		a.finishTaskBusy(taskID, err.Error())
		switch {
		case errors.Is(err, errServerShuttingDown):
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": err.Error(), "code": "SERVER_SHUTTING_DOWN"})
		case errors.Is(err, errScanIdemConflict):
			c.JSON(http.StatusConflict, gin.H{"error": err.Error(), "code": "IDEMPOTENCY_CONFLICT"})
		case errors.Is(err, errScanBusy):
			c.JSON(http.StatusConflict, gin.H{"error": err.Error(), "code": "SCAN_BUSY"})
		default:
			c.JSON(http.StatusTooManyRequests, gin.H{"error": err.Error(), "code": "TASK_CAPACITY"})
		}
		return
	}
	if !created {
		a.finishTaskBusy(taskID, "幂等重放")
		c.JSON(http.StatusAccepted, gin.H{"task_id": task.ID, "status": task.Status, "library_id": task.LibraryID, "mode": task.Mode, "replayed": true})
		return
	}
	started = true
	go func() {
		defer release()
		a.runAsyncScan(task.ID, task.LibraryID, mode, allowEmpty, marker)
	}()
	c.JSON(http.StatusAccepted, gin.H{"task_id": task.ID, "status": task.Status, "library_id": task.LibraryID, "mode": task.Mode})
}

func (a *App) runAsyncScan(id, libraryID int64, mode scanner.ScanMode, allowEmpty bool, markers ...scanRootMarker) {
	a.setScanTaskRunning(id)
	result, err := a.scanLibrariesWithDiscovery(libraryID, id, mode, allowEmpty, true, 0, markers...)
	switch {
	case err == nil:
		a.finishTask(id, nil)
		a.finishScanTask(id, "succeeded", &result, nil)
	case errors.Is(err, errScanBusy):
		a.finishTaskBusy(id, err.Error())
		a.finishScanTask(id, "skipped", nil, err)
	default:
		a.finishTask(id, err)
		// Partial results from committed groups must survive a failure.
		a.finishScanTask(id, "failed", &result, err)
	}
}

// adminScanTaskStatus 返回异步任务状态；未知/被淘汰的 task_id 一律 404。
func (a *App) adminScanTaskStatus(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		apiError(c, http.StatusNotFound, errScanTaskNotFound.Error())
		return
	}
	task, err := a.scanTaskByID(id)
	if err != nil {
		// 进程重启后内存任务已丢，回落到摘要；只提供摘要里有的字段。
		rec, ok, recErr := a.db.TaskRecordByID(id)
		if recErr != nil {
			apiError(c, http.StatusInternalServerError, recErr.Error())
			return
		}
		if ok {
			task = asyncScanTask{
				ID: rec.ID, Type: rec.Type, Status: rec.Status,
				LibraryID: rec.LibraryID, Mode: rec.Mode, AllowEmpty: rec.AllowEmpty,
				CreatedAt: rec.CreatedAt, StartedAt: rec.StartedAt, FinishedAt: rec.FinishedAt,
				Error: rec.Error,
			}
			if rec.Type == "probe" && json.Valid([]byte(rec.ResultJSON)) {
				c.JSON(http.StatusOK, struct {
					asyncScanTask
					Result json.RawMessage `json:"result"`
				}{task, json.RawMessage(rec.ResultJSON)})
				return
			}
			if rec.ResultJSON != "" {
				var result scanner.Result
				if json.Unmarshal([]byte(rec.ResultJSON), &result) == nil {
					task.Result = &result
				}
			}
			c.JSON(http.StatusOK, task)
			return
		}
		c.JSON(http.StatusNotFound, gin.H{"error": err.Error(), "code": "TASK_NOT_FOUND"})
		return
	}
	c.JSON(http.StatusOK, task)
}
