package server

import (
	"strings"

	"emby-go/internal/scanner"
	"emby-go/internal/scraper"
	"emby-go/internal/store"
)

func (a *App) prepareScanDiscovery(scanTaskID int64, added map[int64][]int64, coverAfter bool) (*scanner.AutoScrapeResult, func()) {
	settings, err := a.db.Settings()
	if err != nil {
		return &scanner.AutoScrapeResult{Status: "unavailable", Error: "自动刮削设置不可用"}, nil
	}
	enabled := false
	var ids []int64
	for libraryID, movieIDs := range added {
		if !settingBool(settings, libraryAutoScrapeSettingKey(libraryID), false) {
			continue
		}
		enabled = true
		movies, err := a.db.MoviesByIDs(movieIDs)
		if err != nil {
			return &scanner.AutoScrapeResult{Status: "unavailable", Error: "无法读取扫描新增影片"}, nil
		}
		for id, movie := range movies {
			if movie.LibraryID == libraryID && movie.Status == "pending" && movie.NFOPath == "" && !strings.HasPrefix(movie.LastScrapeError, store.ScanNFONotePrefix) {
				ids = append(ids, id)
			}
		}
	}
	if !enabled {
		return &scanner.AutoScrapeResult{Status: "disabled"}, nil
	}
	result := &scanner.AutoScrapeResult{Status: "no_candidates", CandidateCount: len(ids)}
	if len(ids) == 0 {
		return result, nil
	}
	cfg := a.scrapeConfig()
	if !cfg.Configured() {
		result.Status = "not_configured"
		result.Error = "未配置 MetaTube 地址或 token"
		return result, nil
	}
	workerDone, err := a.beginWorker()
	if err != nil {
		result.Status = "busy"
		result.Error = "服务关停中，未启动自动刮削"
		return result, nil
	}
	if err := a.beginScrapeForScan("scan_discovery", len(ids), scanTaskID); err != nil {
		workerDone()
		result.Status = "busy"
		result.Error = "刮削任务或服务关停中，未启动自动刮削"
		return result, nil
	}
	taskID := a.startTask("scan_discovery")
	result.Status = "running"
	result.TaskID = taskID
	return result, func() {
		go func() {
			defer workerDone()
			if coverAfter {
				defer a.maybeAutoCovers()
			}
			_ = a.executeScrapeTask(cfg, scraper.RunOptions{
				OnlyMissing: true,
				MovieIDs:    ids,
				Overwrite:   false,
			}, taskID, true)
		}()
	}
}
