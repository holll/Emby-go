package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"emby-go/internal/logging"
	"emby-go/internal/nfo"
	"emby-go/internal/probe"
	"emby-go/internal/scanner"
	"emby-go/internal/store"
)

// 媒体信息探测：调用系统 ffprobe 读取影片真实技术参数并写回 NFO。
//
// 与扫库（scanner）职责分离——扫库只负责按磁盘现状入库，探测只负责获取媒体信息，
// 两者互不调用。探测不写索引库：NFO 是元数据真源，落盘后由下一次扫库带回库中。
//
// 探测是全库全量行为：默认只处理「NFO 里标记的探测版本低于 probeVersion」的条目，
// 已经探测过的一律跳过（只读一遍 NFO，不发 ffprobe 请求），因此反复触发全库探测是廉价的。
const maxProbeFailures = 20

// probeVersion 探测逻辑的版本号，写入 NFO 的 <fileinfo><probeversion>。
//
// 它解决「怎么算已探测」这个判定问题——不能用「有无 <streamdetails>」：
// 刮削器同样会写 streamdetails（且常不完整，缺位深/色彩特性/体积），
// 按有无判定会把这些条目永久跳过、拿不到补齐。
//
// 提升此版本的时机：探测新增了会改变 NFO 内容的字段时——
// 旧条目会在下一次全库探测中自动被重探，无需手工清理。
const probeVersion = 1

const (
	// maxProbeFailureLogs 完整打印失败详情的条数上限——失败可能多达数千条，
	// 逐条打全量日志会刷爆日志文件；之后改为按数量级汇总输出。
	maxProbeFailureLogs = 20
	// maxProbeConsecutiveFailures 连续失败达到该数量即判定为环境性故障并中止任务。
	// 库里零散的失效链接不会连续出现这么多，故正常情况下不会误触发；
	// 而 ffprobe 不可用、媒体库挂载异常这类问题会在几十毫秒内连续失败数千次，
	// 必须尽早中止，否则白跑一轮全量扫描。
	maxProbeConsecutiveFailures = 20
)

// probeStatus 探测任务的进度快照，供管理端轮询。
type probeStatus struct {
	Running       bool     `json:"running"`
	Total         int      `json:"total"`
	Done          int      `json:"done"`
	Success       int      `json:"success"`
	Skipped       int      `json:"skipped"`
	Failed        int      `json:"failed"`
	Current       string   `json:"current"`
	StartedAt     string   `json:"started_at,omitempty"`
	FinishedAt    string   `json:"finished_at,omitempty"`
	Error         string   `json:"error,omitempty"`
	Cancelled     bool     `json:"cancelled"`
	Aborted       bool     `json:"aborted,omitempty"` // 因连续失败被主动中止（区别于人工取消）
	Failures      []string `json:"failures,omitempty"`
	RefreshFailed int      `json:"refresh_failed,omitempty"` // 保存后未确认版本刷新的媒体库数，不计入逐文件失败。

	// 以下为内部状态，不对外输出。
	taskID              int64
	consecutiveFailures int `json:"-"` // 连续失败计数，成功即归零
	failureLogged       int `json:"-"` // 已完整输出日志的失败条数（限流用）
}

// probeRequest 探测任务入参；零值即「全部媒体库、仅待探测项、不强制覆盖」。
type probeRequest struct {
	LibraryID   int64  `json:"library_id"`
	Status      string `json:"status"`
	OnlyMissing *bool  `json:"only_missing"`
	Limit       int    `json:"limit"`
}

// probeTarget 一个待探测的媒体文件（一个 .strm）。
//
// 探测单位是文件：CD 分段和备用版本都要保存各自的 mediainfo.json。
type probeTarget struct {
	Movie       store.Movie
	Path        string // .strm 路径
	Primary     bool   // 主文件：探测结果同时写入影片 NFO
	Index       int    // 文件序号：主文件、分段、备用版本
	VersionName string // 非空表示备用版本，而非 CD 分段
}

// label 返回用于进度与失败信息展示的名称。
func (t probeTarget) label() string {
	if t.Primary {
		return t.Movie.DisplayTitle()
	}
	if t.VersionName != "" {
		return t.Movie.DisplayTitle() + " - " + t.VersionName
	}
	return t.Movie.DisplayTitle() + " - 第 " + strconv.Itoa(t.Index) + " 段"
}

// probeTargets 把影片列表展开成待探测文件列表：主文件、分段、备用版本。
func probeTargets(movies []store.Movie) []probeTarget {
	out := make([]probeTarget, 0, len(movies))
	for _, movie := range movies {
		out = append(out, probeTarget{Movie: movie, Path: movie.SourcePath, Primary: true, Index: 1})
		for i, part := range movie.AdditionalParts {
			out = append(out, probeTarget{Movie: movie, Path: part, Index: i + 2})
		}
		for i, version := range movie.AlternateVersions {
			name := version.Name
			if name == "" {
				name = "无后缀版本" // 后加入的无标锚点也可能是备用版本。
			}
			out = append(out, probeTarget{Movie: movie, Path: version.Path, Index: len(movie.AdditionalParts) + i + 2, VersionName: name})
		}
	}
	return out
}

// probeOutcome 是单个文件的完成事件：状态只允许 success/skipped/failed/cancelled，
// SafeErrorCode 是可安全落盘的稳定分类，不含路径、URL、ffprobe stderr。
type probeOutcome struct {
	Status        string
	SafeErrorCode string
	Detail        string // 仅回给管理端/失败样例，写日志前统一脱敏
}

// probePlan 探测任务的准备结果：已自检的 ffprobe 与展开后的文件级目标。
type probePlan struct {
	ffprobe     string
	targets     []probeTarget
	movies      int
	onlyMissing bool
}

// prepareProbe 做探测前的全部校验与目标展开，不改变任何运行状态。
// 校验（ffprobe 存在且可执行、并发占用）都在这里完成，保证真正开始跑时不会中途才发现环境不可用。
func (a *App) prepareProbe(req probeRequest) (probePlan, error) {
	onlyMissing := true
	if req.OnlyMissing != nil {
		onlyMissing = *req.OnlyMissing
	}
	if req.Status == "" {
		req.Status = "success"
	}
	if a.probing() {
		return probePlan{}, errProbeBusy
	}
	// Empty remains legacy success; only an explicit all removes the status filter.
	statusFilter := req.Status
	if statusFilter == "all" {
		statusFilter = ""
	}
	movies, err := a.db.MoviesForProbe(req.LibraryID, statusFilter, req.Limit)
	if err != nil {
		return probePlan{}, err
	}
	// 展开成文件级任务：分段和备用版本都各自探测。
	targets := probeTargets(movies)
	// 先判断这一趟有没有活，再自检 ffprobe。空库/空筛选配上一台没装 ffmpeg 的
	// 机器时，把「环境缺失」报成任务失败没有信息量：真正该走的是「没有可探测的
	// 影片」跳过分支（计划任务每天报一次与范围无关的错，只会把人骗去查错方向）。
	if len(targets) == 0 {
		return probePlan{movies: len(movies), onlyMissing: onlyMissing}, nil
	}
	// ffprobe 在任务启动前就解析并自检：缺 ffprobe 或它无法执行时直接给明确错误，
	// 而不是让成千上万条目逐个失败一遍（那既浪费时间又难归因）。
	ffprobe, err := probe.LookPath(a.cfg.FFProbePath)
	if err != nil {
		return probePlan{}, err
	}
	if err := probe.Verify(a.rootCtx, ffprobe); err != nil {
		slog.Error("探测任务未启动：ffprobe 自检失败", "ffprobe", ffprobe, "error", err)
		return probePlan{}, err
	}
	return probePlan{ffprobe: ffprobe, targets: targets, movies: len(movies), onlyMissing: onlyMissing}, nil
}

// adminProbeMedia 启动媒体信息探测任务（异步执行，进度走 /probe/media/progress）。
// selfCheckFFProbe 启动时解析并验证 ffprobe，结果供设置页展示。
// 不阻断启动：探测是显式任务，缺 ffprobe 时其他功能仍可用。
func (a *App) selfCheckFFProbe() {
	path, err := probe.LookPath(a.cfg.FFProbePath)
	if err != nil {
		a.ffprobeError = err.Error()
		slog.Warn("ffprobe 不可用：媒体信息探测将失败", "error", err)
		return
	}
	ctx, cancel := context.WithTimeout(a.rootCtx, 5*time.Second)
	defer cancel()
	if err := probe.Verify(ctx, path); err != nil {
		a.ffprobeError = err.Error()
		slog.Warn("ffprobe 自检失败：媒体信息探测将失败", "ffprobe", path, "error", err)
		return
	}
	a.ffprobePath = path
	slog.Info("ffprobe 就绪", "ffprobe", path)
}

func (a *App) adminProbeMedia(c *gin.Context) {
	var req probeRequest
	if c.Request.ContentLength > 0 {
		if err := c.ShouldBindJSON(&req); err != nil {
			apiError(c, http.StatusBadRequest, "invalid json")
			return
		}
	}
	// 查询参数作为便捷入口（便于 curl 直接触发）。
	if value := c.Query("library_id"); value != "" && req.LibraryID == 0 {
		req.LibraryID, _ = strconv.ParseInt(value, 10, 64)
	}
	if value := c.Query("limit"); value != "" && req.Limit == 0 {
		req.Limit, _ = strconv.Atoi(value)
	}
	if req.Status == "" {
		req.Status = c.DefaultQuery("status", "success")
	}
	if req.OnlyMissing == nil {
		if value := c.Query("only_missing"); value != "" {
			onlyMissing := value != "false" && value != "0"
			req.OnlyMissing = &onlyMissing
		}
	}

	if !a.admitAdminOperation(c) {
		return
	}
	// 关停门：登记门已关闭（收到退出信号）就直接 503，不再进入 prepareProbe——
	// 它要读库、自检 ffprobe 并占用 NFO 通道，drain 期间做这些只会白费并拖慢退出。
	release, ok := a.beginWorkerHTTP(c)
	if !ok {
		return
	}
	plan, err := a.prepareProbe(req)
	if err != nil {
		release()
		status := http.StatusInternalServerError
		if errors.Is(err, errProbeBusy) {
			status = http.StatusConflict
		}
		apiError(c, status, err.Error())
		return
	}
	if len(plan.targets) == 0 {
		release()
		c.JSON(http.StatusOK, gin.H{"total": 0, "movies": 0, "message": "没有可探测的影片（探测需要影片已有 NFO）"})
		return
	}
	if err := a.beginProbe(len(plan.targets)); err != nil {
		release()
		workerGateAPIError(c, err, http.StatusConflict)
		return
	}
	taskID := a.startTask("probe")
	go func() {
		defer release()
		_ = a.runProbe(taskID, plan.ffprobe, plan.targets, plan.onlyMissing)
	}()
	slog.Info("媒体信息探测已启动", "task_id", taskID, "movies", plan.movies, "files", len(plan.targets), "only_missing", plan.onlyMissing)
	c.JSON(http.StatusAccepted, gin.H{"task_id": taskID, "total": len(plan.targets), "movies": plan.movies})
}

func (a *App) adminProbeMediaProgress(c *gin.Context) {
	a.probeTaskMu.RLock()
	status := a.probeStatus
	// Failures 必须深拷贝：浅拷贝只复制 slice header，worker 继续 append 时会写到
	// 同一底层数组，与这里的 JSON 编码并发即数据竞争。
	status.Failures = append([]string(nil), status.Failures...)
	a.probeTaskMu.RUnlock()
	c.JSON(http.StatusOK, status)
}

// adminProbeMediaCancel 请求中止探测：已发出的 ffprobe 会被杀掉，未处理项直接结束。
func (a *App) adminProbeMediaCancel(c *gin.Context) {
	if !a.admitAdminOperation(c) {
		return
	}

	a.probeTaskMu.Lock()
	cancel := a.probeCancel
	running := a.probeStatus.Running
	a.probeTaskMu.Unlock()
	if !running || cancel == nil {
		apiError(c, http.StatusConflict, "当前没有探测任务")
		return
	}
	cancel()
	c.JSON(http.StatusOK, gin.H{"status": "cancelling"})
}

// adminProbeMediaItem 单条同步探测（管理端「探测」按钮）：立即返回探测到的参数。
func (a *App) adminProbeMediaItem(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		apiError(c, http.StatusNotFound, "not found")
		return
	}
	movie, err := a.db.Movie(id)
	if err != nil {
		apiError(c, http.StatusNotFound, "not found")
		return
	}
	if strings.TrimSpace(movie.NFOPath) == "" {
		apiError(c, http.StatusConflict, "该影片没有 NFO，探测结果无处写入；请先完成元数据刮削")
		return
	}
	// 本端点同样会「读全文 → 改局部 → 原子写」该片的 NFO，必须走与批量探测
	// 同一道 nfoGate：否则与刮削/扫库/批量探测并行时会互相覆盖。
	// 用 "probe" 身份（与批量探测同名，靠 nfoRefs 计数保证释放正确）。
	if !a.admitAdminOperation(c) {
		return
	}
	if !a.claimNFO("probe") {
		apiError(c, http.StatusConflict, a.nfoBusyOwner()+"正在进行中，请稍后再试")
		return
	}
	defer a.releaseNFO("probe")
	ffprobe, err := probe.LookPath(a.cfg.FFProbePath)
	if err != nil {
		apiError(c, http.StatusInternalServerError, err.Error())
		return
	}
	ctx, cancel := a.requestContext(c)
	defer cancel()

	// 单条探测是管理端对某一片的显式动作，语义就是「现在重新探测」，
	// 因此不看缓存、直接联网；分段和备用版本一并刷新。
	targets := probeTargets([]store.Movie{movie})
	files := make([]gin.H, 0, len(targets))
	var firstInfo probe.Info
	var failures []string
	done := 0
	for _, item := range targets {
		done++
		// 单条同步探测：复用同一个格式化函数输出 1..N，但不改写批量运行状态。
		finish := func(status, code string) {
			a.emitProbeProgress(0, item, status, code, done, len(targets))
		}
		url, hash, readErr := scanner.ReadSourceWithHash(item.Path)
		if readErr != nil {
			failures = append(failures, item.label()+"：无法读取 .strm ("+readErr.Error()+")")
			finish("failed", "READ_SOURCE_FAILED")
			continue
		}
		if !scanner.ValidHTTP(url) {
			failures = append(failures, item.label()+"：源不是 http(s) 地址")
			finish("failed", "NON_HTTP_SOURCE")
			continue
		}
		result, runErr := probe.Run(ctx, ffprobe, url, a.cfg.ProbeTimeout())
		if runErr != nil {
			failures = append(failures, item.label()+"："+logging.SanitizeText(runErr.Error()))
			finish("failed", "FFPROBE_FAILED")
			continue
		}
		if item.Primary {
			if err = a.writeProbeNFO(movie, url, hash, result.Info); err != nil {
				failures = append(failures, item.label()+"：写入 NFO 失败 ("+err.Error()+")")
				finish("failed", "NFO_WRITE_FAILED")
				continue
			}
			firstInfo = result.Info
		}
		kind := "part"
		if item.Primary {
			kind = "primary"
		} else if item.VersionName != "" {
			kind = "version"
		}
		if err = saveMediaInfo(item.Path, url, hash, result.Raw); err != nil {
			if !item.Primary {
				failures = append(failures, item.label()+"：写入媒体信息旁文件失败")
				finish("failed", "MEDIAINFO_WRITE_FAILED")
				continue
			}
			// 主文件的 NFO 已保存，旁文件写入失败不撤销结果。
			slog.Warn("写入 mediainfo.json 失败", "path", item.Path, "error", err)
		}
		finish("success", "PROBED")
		files = append(files, gin.H{
			"kind":           kind,
			"index":          item.Index,
			"path":           item.Path,
			"mediainfo_path": mediaInfoPath(item.Path),
			"info":           probeInfoJSON(result.Info),
		})
	}
	a.cache.Clear()
	if len(files) == 0 {
		apiError(c, http.StatusBadGateway, "全部文件探测失败: "+strings.Join(failures, "；"))
		return
	}
	response := gin.H{
		"id":       movie.ID,
		"nfo_path": movie.NFOPath,
		"files":    files,
		"info":     probeInfoJSON(firstInfo), // 主文件信息，供前端摘要展示
	}
	if len(failures) > 0 {
		response["failures"] = failures
	}
	c.JSON(http.StatusOK, response)
}

// requestContext 让单条探测随客户端断开而取消，同时仍受本服务关闭信号约束。
func (a *App) requestContext(c *gin.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(a.rootCtx)
	stop := context.AfterFunc(c.Request.Context(), cancel)
	return ctx, func() { stop(); cancel() }
}

// errProbeBusy 同一时刻只允许一个探测任务：并发探测会同时改写同一批 NFO 与进度。
var errProbeBusy = errors.New("媒体信息探测正在进行中")

// beginProbe 创建本轮任务的可取消 context（挂在常驻 rootCtx 之下）并置运行态。
// 探测会写与刮削/扫库相同的 NFO，故一并占用 NFO 写入通道。
// 关停窗口内返回 errServerShuttingDown：rootCtx 门在已持有的 probeTaskMu 内判断，
// 所以「不会被 workerWG.Wait 覆盖的登记」一定发生在 Wait 之前。
func (a *App) beginProbe(total int) error {
	return a.beginProbeFor(total, 0)
}

func (a *App) beginProbeFor(total int, scheduledID int64) error {
	a.probeTaskMu.Lock()
	defer a.probeTaskMu.Unlock()
	if a.rootCtx.Err() != nil {
		return errServerShuttingDown
	}
	if a.probeStatus.Running {
		return errProbeBusy
	}
	if !a.claimNFOFor("probe", scheduledID) {
		return errProbeBusy
	}
	ctx, cancel := context.WithCancel(a.rootCtx)
	a.probeCtx, a.probeCancel = ctx, cancel
	a.probeStatus = probeStatus{Running: true, Total: total, StartedAt: time.Now().UTC().Format(time.RFC3339)}
	return nil
}

// probing 仅用于提前拒绝，真正的互斥由 beginProbe 保证。
func (a *App) probing() bool {
	a.probeTaskMu.RLock()
	defer a.probeTaskMu.RUnlock()
	return a.probeStatus.Running
}

// runProbe 起固定数量的 worker 并行探测。ctx 取自 beginProbe 创建的常驻 context——
// 不能用发起请求的 context，否则 handler 一返回任务就被取消。
// 返回非 nil 表示因连续失败过多主动中止（人工取消不算错误）。
func (a *App) runProbe(taskID int64, ffprobe string, targets []probeTarget, onlyMissing bool) error {
	// 汇总日志要带耗时：只报「结束」而不报跑了多久，无法判断是秒级空转还是真的在探测。
	started := time.Now()
	// 与本任务 claim 配对，且必须用 defer：这条 goroutine 没有 recover，
	// 中途 panic 或将来新增的提前 return 都会让 nfoOwner 永久停在 "probe"，
	// 此后扫库/刮削/探测全部被拒，只能重启进程。
	// 位置在 probeTaskMu 之外，锁顺序仍是「任务锁 → nfoGate」。
	defer a.releaseNFO("probe")
	a.probeTaskMu.Lock()
	a.probeStatus.taskID = taskID
	ctx := a.probeCtx
	a.probeTaskMu.Unlock()
	if ctx == nil {
		ctx = a.rootCtx
	}

	// R6：启动日志固定 0/N；总数是文件级 len(targets)，不是影片数。
	slog.Info(fmt.Sprintf("媒体信息探测[0/%d]，任务开始", len(targets)),
		"task_id", taskID, "total", len(targets), "state", "started", "only_missing", onlyMissing)

	jobs := make(chan probeTarget)
	touched := make(chan int64, len(targets))
	var wg sync.WaitGroup
	for i := 0; i < a.cfg.ProbeWorkers(); i++ {
		wg.Go(func() {
			// 熔断/取消后不直接 return，而是继续排空 channel：
			// worker 一旦退出，还在阻塞投递的派发循环将永远等不到接收者而死锁。
			for target := range jobs {
				if ctx.Err() != nil || a.probeAborted() {
					continue
				}
				a.probeOne(ctx, taskID, ffprobe, target, onlyMissing, touched)
			}
		})
	}
	// 派发时也提前检查，减少熔断后仍需排空的条目数。
	for _, target := range targets {
		if ctx.Err() != nil || a.probeAborted() {
			break
		}
		jobs <- target
	}
	close(jobs)
	wg.Wait()
	close(touched)

	// 探测只改 NFO，索引库字段（片长等）要等下一次扫库才更新；这里只清缓存，
	// 让已写入的流信息立刻对 API 生效。
	refreshFailed := 0
	cleared := make(map[int64]struct{})
	for libraryID := range touched {
		if _, done := cleared[libraryID]; done {
			continue
		}
		cleared[libraryID] = struct{}{}
		if err := a.db.BumpVersion(libraryID); err != nil {
			refreshFailed++
		}
	}
	a.cache.Clear()
	a.evictNFOStreams()

	a.probeTaskMu.Lock()
	status := &a.probeStatus
	aborted := status.consecutiveFailures >= maxProbeConsecutiveFailures
	// 熔断本身也会取消 context，这里要把它与「人工取消」区分开，否则会被误报为 cancelled。
	cancelled := ctx.Err() != nil && !aborted
	status.Running = false
	status.Cancelled = cancelled
	status.Aborted = aborted
	status.Current = ""
	status.FinishedAt = time.Now().UTC().Format(time.RFC3339)
	if aborted {
		// 把「为什么中止」写进任务状态：管理端能直接看到，不必翻日志。
		status.Error = fmt.Sprintf("连续 %d 条探测失败，疑似探测环境异常（如 ffprobe 不可用或媒体库不可读），任务已提前中止；已处理 %d/%d，失败样例见 failures",
			status.consecutiveFailures, status.Done, status.Total)
	}
	status.RefreshFailed = refreshFailed
	var refreshErr error
	if refreshFailed > 0 {
		refreshErr = errors.New("探测文件已保存，但缓存版本刷新未确认；请检查存储后重新扫库")
		if status.Error != "" {
			status.Error += "；" + refreshErr.Error()
		} else {
			status.Error = refreshErr.Error()
		}
	}
	success, skipped, failed, done := status.Success, status.Skipped, status.Failed, status.Done
	a.probeCancel = nil
	a.probeTaskMu.Unlock()
	// NFO 通道由函数开头的 defer 释放（锁顺序统一为任务锁 → nfoGate）。

	var result error
	if aborted {
		result = errors.New("连续失败过多已中止")
	}
	result = errors.Join(result, refreshErr)
	// Persist counters only; failure samples stay on the live probe endpoint.
	summary, _ := json.Marshal(gin.H{
		"done": done, "total": len(targets), "success": success, "skipped": skipped, "failed": failed,
		"cancelled": cancelled, "aborted": aborted,
	})
	a.finishTaskWithResult(taskID, result, string(summary))
	// 失败首因与耗时进同一条汇总日志：用户反馈「只有已开始/已结束」，
	// 而原因原本散在另一条 warn 里，日志只看结束行时完全不知道失败长什么样。
	samples := a.probeFailureSamples()
	fields := []any{"task_id", taskID, "success", success, "skipped", skipped,
		"failed", failed, "handled", done, "total", len(targets),
		"aborted", aborted, "cancelled", cancelled,
		"elapsed", time.Since(started).Round(time.Millisecond).String()}
	if first := scheduledFirstSample(samples); first != "" {
		fields = append(fields, "first_failure", first)
	}
	if result != nil {
		fields = append(fields, "error", result)
	}
	slog.Info("媒体信息探测结束", fields...)
	if failed > 0 {
		// 汇总可能的原因分布，便于一眼定位是环境问题还是个别失效源。
		slog.Warn("媒体信息探测失败汇总", "failed", failed, "total", len(targets),
			"samples", samples)
	}
	return result
}

// probeAborted 报告是否已触发熔断（连续失败过多）。
func (a *App) probeAborted() bool {
	a.probeTaskMu.RLock()
	defer a.probeTaskMu.RUnlock()
	return a.probeStatus.consecutiveFailures >= maxProbeConsecutiveFailures
}

// probeFailureSamples 返回已留存的失败样例（供日志汇总）。
func (a *App) probeFailureSamples() []string {
	a.probeTaskMu.RLock()
	defer a.probeTaskMu.RUnlock()
	return append([]string(nil), a.probeStatus.Failures...)
}

// probeOne 处理单个媒体文件。判定顺序刻意从「最省」到「最贵」：
//  1. mediainfo.json（或主文件的 NFO 标记）显示已探测且直链未变 → 跳过，不发任何探测
//  2. 本地留有原始输出 → 重新映射回填，不联网
//  3. 其余 → 联网 ffprobe，写 mediainfo.json（主文件另写 NFO）
func (a *App) probeOne(ctx context.Context, taskID int64, ffprobe string, target probeTarget, onlyMissing bool, touched chan<- int64) {
	movie := target.Movie
	a.setProbeCurrent(target.label())
	// 默认按「意外退出」记账：任何没有显式设置 outcome 的返回（含 panic 前的 defer）
	// 都不算成功，也不会把失败吞掉。取消后仍未处理的目标不计完成。
	outcome := probeOutcome{Status: "failed", SafeErrorCode: "UNEXPECTED_EXIT"}
	defer func() {
		if ctx.Err() != nil && outcome.Status == "failed" {
			outcome.Status = "cancelled"
		}
		a.completeProbe(taskID, target, outcome)
	}()

	url, hash, err := scanner.ReadSourceWithHash(target.Path)
	if err != nil {
		outcome = probeOutcome{Status: "failed", SafeErrorCode: "READ_SOURCE_FAILED", Detail: "读取 .strm 失败: " + err.Error()}
		return
	}
	if !scanner.ValidHTTP(url) {
		outcome = probeOutcome{Status: "failed", SafeErrorCode: "NON_HTTP_SOURCE", Detail: "源不是 http(s) 地址"}
		return
	}
	if onlyMissing {
		file, hasCache := loadMediaInfo(target.Path, url, hash)
		cacheCurrent := hasCache && file.ProbeVersion >= probeVersion
		// 主文件额外认 NFO 标记：兼容本次改动前就已探测、尚无 mediainfo.json 的条目，
		// 避免升级后触发一次全库重探。
		nfoCurrent := target.Primary && nfoProbeState(movie.NFOPath).isCurrent(url, hash)
		switch {
		case cacheCurrent || nfoCurrent:
			// 数据已就绪。但主文件的 NFO 可能落后（外部改动/丢失），有本地原始数据就顺手回填，不联网。
			if target.Primary && !nfoCurrent && hasCache && a.backfillFromMediaInfo(target, file, url, hash) {
				touched <- movie.LibraryID
				outcome = probeOutcome{Status: "success", SafeErrorCode: "BACKFILLED_LOCAL"}
				return
			}
			code := "CACHE_CURRENT"
			if nfoCurrent && !cacheCurrent {
				code = "NFO_CURRENT"
			}
			outcome = probeOutcome{Status: "skipped", SafeErrorCode: code}
			return
		case hasCache:
			// 缓存版本偏低（探测逻辑升级）：本地重新映射即可。
			if a.backfillFromMediaInfo(target, file, url, hash) {
				touched <- movie.LibraryID
				outcome = probeOutcome{Status: "success", SafeErrorCode: "BACKFILLED_LOCAL"}
				return
			}
			// 回填失败（缓存原始数据已不可解析）→ 落到下面的真实探测
		}
	}

	result, err := probe.Run(ctx, ffprobe, url, a.cfg.ProbeTimeout())
	if err != nil {
		outcome = probeOutcome{Status: "failed", SafeErrorCode: "FFPROBE_FAILED", Detail: err.Error()}
		return
	}
	// 主文件的 NFO 是权威产物，写入失败即整体失败。
	if target.Primary {
		if err := a.writeProbeNFO(movie, url, hash, result.Info); err != nil {
			outcome = probeOutcome{Status: "failed", SafeErrorCode: "NFO_WRITE_FAILED", Detail: "写入 NFO 失败: " + err.Error()}
			return
		}
	}
	if err := saveMediaInfo(target.Path, url, hash, result.Raw); err != nil {
		if !target.Primary {
			// 旁文件是分段和备用版本唯一的探测产物。
			outcome = probeOutcome{Status: "failed", SafeErrorCode: "MEDIAINFO_WRITE_FAILED", Detail: "写入媒体信息旁文件失败"}
			return
		}
		slog.Warn("写入 mediainfo.json 失败（主文件 NFO 已保存）", "path", target.Path, "error", err)
	}
	touched <- movie.LibraryID
	outcome = probeOutcome{Status: "success", SafeErrorCode: "PROBED"}
}

// completeProbe 是批量探测唯一的完成入口：一次调用只加一次计数、只写一条进度日志。
// 锁顺序固定为 progressEmitMu → probeTaskMu；状态锁内不写日志、不等待 emit。
func (a *App) completeProbe(taskID int64, target probeTarget, outcome probeOutcome) {
	if outcome.Status == "cancelled" {
		return
	}
	if outcome.Status != "success" && outcome.Status != "skipped" {
		outcome.Status = "failed"
	}
	if outcome.Status == "failed" && outcome.SafeErrorCode == "" {
		outcome.SafeErrorCode = "UNEXPECTED_EXIT"
	}
	a.probeProgressEmit.Lock()
	defer a.probeProgressEmit.Unlock()

	var done, total, failed, consecutive int
	var shouldLog, tripped bool
	var cancel context.CancelFunc
	a.probeTaskMu.Lock()
	status := &a.probeStatus
	status.Done++
	done, total = status.Done, status.Total
	switch outcome.Status {
	case "success":
		status.Success++
		status.consecutiveFailures = 0
	case "skipped":
		status.Skipped++
		status.consecutiveFailures = 0
	default:
		status.Failed++
		status.consecutiveFailures++
		if len(status.Failures) < maxProbeFailures {
			// 失败样例给管理端看，保留原因但先做统一脱敏，避免 URL 凭据落库/落盘。
			status.Failures = append(status.Failures, target.label()+"："+logging.SanitizeText(outcome.Detail))
		}
		shouldLog = status.failureLogged < maxProbeFailureLogs
		if shouldLog {
			status.failureLogged++
		}
		failed, consecutive = status.Failed, status.consecutiveFailures
		tripped = consecutive == maxProbeConsecutiveFailures && a.probeCancel != nil
		cancel = a.probeCancel
	}
	a.probeTaskMu.Unlock()

	if tripped {
		slog.Warn("媒体信息探测触发熔断：连续失败过多，中止任务", "consecutive", consecutive, "failed", failed)
		cancel()
	}
	a.emitProbeProgress(taskID, target, outcome.Status, outcome.SafeErrorCode, done, total)
	if outcome.Status != "failed" {
		return
	}
	number, _ := probeLogIdentity(target)
	switch {
	case shouldLog:
		slog.Warn("媒体信息探测失败", "task_id", taskID, "item_id", target.Movie.ID, "number", number,
			"total", total, "safe_error", outcome.SafeErrorCode, "failed", failed,
			"reason", logging.SanitizeText(outcome.Detail))
	case failed%500 == 0:
		// 长时间持续失败时给出进度级提示，避免日志完全静默。
		slog.Warn("媒体信息探测持续失败", "task_id", taskID, "failed", failed,
			"consecutive", consecutive, "safe_error", outcome.SafeErrorCode,
			"last_reason", logging.SanitizeText(outcome.Detail))
	}
}

// emitProbeProgress 输出一条「媒体信息探测[done/total]，当前编号 标题」进度行。
// 单条同步探测也复用它（done/total 由调用方给 1/1），不触碰批量运行状态。
func (a *App) emitProbeProgress(taskID int64, target probeTarget, status, safeCode string, done, total int) {
	if done < 0 || total < 0 {
		return
	}
	number, title := probeLogIdentity(target)
	display := title
	if number != "" && !strings.HasPrefix(title, number) {
		if display != "" {
			display = number + " " + display
		} else {
			display = number
		}
	}
	position := slog.Int("part", target.Index)
	if target.VersionName != "" {
		name := cleanProbeLabel(target.VersionName, 48)
		display += "（" + name + "）"
		position = slog.String("version", name)
	} else if !target.Primary {
		display += "（CD" + strconv.Itoa(target.Index) + "）"
	}
	slog.Info(fmt.Sprintf("媒体信息探测[%d/%d]，当前%s", done, total, display),
		"task_id", taskID, "item_id", target.Movie.ID, "number", number,
		position, "status", status, "done", done, "total", total)
	if status == "failed" && safeCode != "" {
		slog.Info("媒体信息探测失败分类", "task_id", taskID, "item_id", target.Movie.ID, "safe_error", safeCode)
	}
}

// probeLogIdentity 返回可安全落盘的编号与标题：去掉 CR/LF/控制字符，
// 折叠空白并按 rune 截断；编号为空时绝不拿数据库 ID 冒充番号。
func probeLogIdentity(target probeTarget) (string, string) {
	number := cleanProbeLabel(target.Movie.Number, 48)
	title := cleanProbeLabel(target.Movie.Title, 96)
	if number == "" && title == "" {
		title = "未命名影片"
	}
	return number, title
}

func cleanProbeLabel(value string, limit int) string {
	cleaned := strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' || r == '\t' || r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, value)
	cleaned = strings.Join(strings.Fields(cleaned), " ")
	runes := []rune(cleaned)
	if len(runes) > limit {
		cleaned = string(runes[:limit]) + "…"
	}
	return cleaned
}

// writeProbeNFO 把探测结果写入 NFO，并记录版本与直链（后者用于识别换源）。
func (a *App) writeProbeNFO(movie store.Movie, url, hash string, info probe.Info) error {
	meta := nfo.FileInfoMeta{Size: info.SizeBytes, ProbeVersion: probeVersion, ProbeURL: url, ProbeHash: hash}
	if err := nfo.SaveFileInfo(movie.NFOPath, meta, streamDetailsFromProbe(info)); err != nil {
		return err
	}
	a.evictNFOStream(movie.NFOPath)
	return nil
}

// backfillFromMediaInfo 用 mediainfo.json 里的原始输出重写产物（不联网）。
// 返回是否成功；失败时调用方会回退到真实探测，因此缓存损坏不影响最终结果。
func (a *App) backfillFromMediaInfo(target probeTarget, file mediaInfoFile, url, hash string) bool {
	info, err := infoFromMediaInfo(file)
	if err != nil {
		// 缓存的原始数据已不可解析：删掉它，让下次走真实探测。
		removeMediaInfo(target.Path)
		return false
	}
	if target.Primary {
		if err := a.writeProbeNFO(target.Movie, url, hash, info); err != nil {
			return false
		}
	}
	// 缓存版本偏低时同步提升，避免每次都走这条回填路径；已是最新则不动它，
	// 免得平白刷新 probed_at 造成文件 churn。
	if file.ProbeVersion < probeVersion || file.SourceHash == "" {
		_ = saveMediaInfo(target.Path, url, hash, file.FFProbe)
	}
	return true
}

func (a *App) setProbeCurrent(title string) {
	a.probeTaskMu.Lock()
	a.probeStatus.Current = title
	a.probeTaskMu.Unlock()
}

// evictNFOStream 让单条影片的流信息缓存立即失效（下次请求重新解析刚写入的 NFO）。
func (a *App) evictNFOStream(path string) {
	a.invalidateNFOStreams(path)
}

func (a *App) evictNFOStreams() {
	a.nfoMu.Lock()
	a.nfos = make(map[string]nfoCacheEntry)
	a.nfoMu.Unlock()
}

// probeState NFO 里记录的探测状态。
type probeState struct {
	Version int
	URL     string
	Hash    string
}

// nfoProbeState 读出 NFO 记录的探测版本与探测时的直链；读不到时返回零值。
//
// 判定刻意只看我们自己的标记，不看 <streamdetails> 是否存在：
// 后者会把刮削器写入的不完整流信息误判为「已探测」，导致该补齐的条目被跳过。
// 探测失败时不写标记，因此失败条目会在下次全库探测中自动重试。
func nfoProbeState(path string) probeState {
	if strings.TrimSpace(path) == "" {
		return probeState{}
	}
	meta, err := nfo.Read(path)
	if err != nil || meta.FileInfo == nil {
		return probeState{}
	}
	return probeState{Version: meta.FileInfo.ProbeVersion, URL: strings.TrimSpace(meta.FileInfo.ProbeURL), Hash: meta.FileInfo.ProbeHash}
}

// isCurrent requires both a current probe version and a verifiable source.
func (s probeState) isCurrent(url, hash string) bool {
	return s.Version >= probeVersion && (nfo.FileInfo{ProbeVersion: s.Version, ProbeURL: s.URL, ProbeHash: s.Hash}).MatchesSource(url, hash)
}

// streamDetailsFromProbe 把探测结果映射为 NFO 的 streamdetails 结构。
func streamDetailsFromProbe(info probe.Info) *nfo.StreamDetails {
	details := &nfo.StreamDetails{}
	if video := info.Video; video != nil {
		minutes := 0
		if info.DurationSeconds > 0 {
			minutes = int((info.DurationSeconds + 30) / 60) // 四舍五入到分钟
		}
		details.Video = &nfo.VideoStream{
			Codec: video.Codec, CodecTag: video.CodecTag,
			Profile: video.Profile, Level: video.Level,
			PixelFormat: video.PixelFormat, BitDepth: video.BitDepth, RefFrames: video.RefFrames,
			ColorTransfer: video.ColorTransfer, ColorPrimaries: video.ColorPrimaries,
			ColorSpace: video.ColorSpace, ColorRange: video.ColorRange,
			Bitrate: video.Bitrate, Width: video.Width, Height: video.Height,
			AspectRatio: video.AspectRatio, Framerate: video.Framerate,
			Language: video.Language, ScanType: video.ScanType,
			DurationMinutes: minutes, DurationSeconds: info.DurationSeconds,
			Default: boolText(video.Default), Forced: boolText(video.Forced),
		}
	}
	if audio := info.Audio; audio != nil {
		details.Audio = &nfo.AudioStream{
			Codec: audio.Codec, CodecTag: audio.CodecTag, Profile: audio.Profile,
			ChannelLayout: audio.ChannelLayout, Bitrate: audio.Bitrate,
			Language: audio.Language, Channels: audio.Channels, SamplingRate: audio.SamplingRate,
			Default: boolText(audio.Default), Forced: boolText(audio.Forced),
		}
	}
	for _, subtitle := range info.Subtitles {
		details.Subtitles = append(details.Subtitles, nfo.SubtitleStream{
			Codec: subtitle.Codec, CodecTag: subtitle.CodecTag,
			Language: subtitle.Language, Title: subtitle.Title,
			Default: boolText(subtitle.Default), Forced: boolText(subtitle.Forced),
			HearingImpaired: boolText(subtitle.HearingImpaired),
			External:        boolText(!subtitle.Embedded),
		})
	}
	return details
}

// boolText 输出 Metatube 风格的 True/False（大小写与刮削器一致，便于人工比对）。
func boolText(value bool) string {
	if value {
		return "True"
	}
	return "False"
}

// probeInfoJSON 供管理端单条探测回显。
func probeInfoJSON(info probe.Info) gin.H {
	out := gin.H{
		"duration_seconds": info.DurationSeconds,
		"size_bytes":       info.SizeBytes,
		"bitrate":          info.Bitrate,
		"format":           info.FormatName,
	}
	if video := info.Video; video != nil {
		out["video"] = gin.H{
			"codec": video.Codec, "codec_tag": video.CodecTag,
			"profile": video.Profile, "level": video.Level,
			"pixel_format": video.PixelFormat, "bit_depth": video.BitDepth, "ref_frames": video.RefFrames,
			"width": video.Width, "height": video.Height, "bitrate": video.Bitrate,
			"framerate": video.Framerate, "aspect_ratio": video.AspectRatio,
			"language": video.Language, "scan_type": video.ScanType,
			"default": video.Default, "forced": video.Forced,
		}
	}
	if audio := info.Audio; audio != nil {
		out["audio"] = gin.H{
			"codec": audio.Codec, "codec_tag": audio.CodecTag, "profile": audio.Profile,
			"channel_layout": audio.ChannelLayout, "bitrate": audio.Bitrate,
			"language": audio.Language, "channels": audio.Channels, "sampling_rate": audio.SamplingRate,
			"default": audio.Default, "forced": audio.Forced,
		}
	}
	return out
}
