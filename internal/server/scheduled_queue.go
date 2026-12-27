package server

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"slices"

	"github.com/gin-gonic/gin"

	"emby-go/internal/scheduler"
)

// 调度器已保证每个计划 ID 只有一次在途执行。直接在该次回调里等，
// 不另起 worker；手动维护接口仍然只尝试一次，不进队。
type nfoWaiter struct {
	id    int64
	kind  string
	ready chan struct{}
}

// 持有 nfoGate 时调用。先预留再唤醒，避免准备探测目标时被别的写入插队。
func (a *App) grantNextNFOLocked() {
	if a.nfoOwner != "" || a.nfoTurn != nil || len(a.nfoQueue) == 0 {
		return
	}
	a.nfoTurn = a.nfoQueue[0]
	a.nfoQueue = slices.Delete(a.nfoQueue, 0, 1)
	close(a.nfoTurn.ready)
}

func (a *App) waitScheduledNFO(ctx context.Context, task scheduler.Task) (*nfoWaiter, error) {
	w := &nfoWaiter{id: task.ID, kind: task.Type, ready: make(chan struct{})}
	a.nfoGate.Lock()
	a.nfoQueue = append(a.nfoQueue, w)
	a.grantNextNFOLocked()
	waiting := a.nfoTurn != w
	owner := a.nfoOwnerLabelLocked()
	position := len(a.nfoQueue)
	a.nfoGate.Unlock()
	if waiting {
		slog.Info("计划任务等待执行", "task_id", task.ID, "name", task.Name, "owner", owner, "position", position)
	}
	select {
	case <-w.ready:
	case <-ctx.Done():
	case <-a.rootCtx.Done():
	}
	if ctx.Err() != nil || a.rootCtx.Err() != nil {
		a.leaveScheduledNFO(w)
		return nil, scheduledBusy("调度已取消，未开始执行")
	}
	if waiting {
		a.sched.MarkStarted(task.ID)
		slog.Info("计划任务结束等待", "task_id", task.ID, "name", task.Name)
	}
	return w, nil
}

// 成功启动时预留已由 claimNFOFor 转成交给领域任务释放的真实占用。
// 准备失败、没有目标或等待取消时由原回调归还，不触碰实际占用者。
func (a *App) leaveScheduledNFO(w *nfoWaiter) {
	a.nfoGate.Lock()
	defer a.nfoGate.Unlock()
	if a.nfoTurn == w {
		a.nfoTurn = nil
		a.grantNextNFOLocked()
	} else if i := slices.Index(a.nfoQueue, w); i >= 0 {
		a.nfoQueue = slices.Delete(a.nfoQueue, i, i+1)
	}
}

func (a *App) scheduledQueueSnapshot() (map[int64]int, string) {
	a.nfoGate.Lock()
	positions := make(map[int64]int, len(a.nfoQueue))
	for i, w := range a.nfoQueue {
		positions[w.id] = i + 1
	}
	kind, owner := a.nfoOwner, a.nfoOwnerLabelLocked()
	a.nfoGate.Unlock()
	// 各领域的启动顺序是状态锁 → nfoGate；读进度前必须放开 nfoGate。
	if len(positions) != 0 {
		var done, total int
		switch kind {
		case "scan":
			a.scanMu.RLock()
			done, total = a.scanStatus.Done, a.scanStatus.Total
			a.scanMu.RUnlock()
		case "probe":
			a.probeTaskMu.RLock()
			if a.probeStatus.Running {
				done, total = a.probeStatus.Done, a.probeStatus.Total
			}
			a.probeTaskMu.RUnlock()
		case "scrape", "scrape_avatars":
			a.scrapeTaskMu.RLock()
			if a.scrapeStatus.Running {
				done, total = a.scrapeStatus.Done, a.scrapeStatus.Total
			}
			a.scrapeTaskMu.RUnlock()
		case "translate":
			a.translation.mu.RLock()
			done, total = a.translation.status.Done, a.translation.status.Total
			a.translation.mu.RUnlock()
		case "sprites":
			a.sprites.mu.RLock()
			done, total = a.sprites.status.Done, a.sprites.status.Total
			a.sprites.mu.RUnlock()
		case "artwork":
			a.artwork.mu.RLock()
			done, total = a.artwork.status.Done, a.artwork.status.Total
			a.artwork.mu.RUnlock()
		}
		if total > 0 {
			owner = fmt.Sprintf("%s（%d / %d）", owner, done, total)
		}
	}
	return positions, owner
}

func (a *App) rejectQueuedChange(c *gin.Context, id int64) bool {
	a.nfoGate.Lock()
	queued := slices.ContainsFunc(a.nfoQueue, func(w *nfoWaiter) bool { return w.id == id })
	a.nfoGate.Unlock()
	if queued {
		apiError(c, http.StatusConflict, "该计划正在等待执行，请在本次执行结束后操作")
	}
	return queued
}
