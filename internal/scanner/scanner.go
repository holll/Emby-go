package scanner

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"emby-go/internal/nfo"
	"emby-go/internal/regularfile"
	"emby-go/internal/store"
)

// LibraryResult summarizes a requested library, including those not attempted
// after an earlier library stops the scan.
type LibraryResult struct {
	UpdateReasons

	LibraryID        int64  `json:"library_id"`
	LibraryItemID    string `json:"library_item_id"`
	Name             string `json:"name"`
	Added            int    `json:"added"`
	AddedPending     int    `json:"added_pending"`
	Updated          int    `json:"updated"`
	Deleted          int    `json:"deleted"`
	CleanupPerformed bool   `json:"cleanup_performed"`
	CleanupReason    string `json:"cleanup_reason,omitempty"`
}

// UpdateReasons partitions existing-record refreshes by the evidence available for the group.
type UpdateReasons struct {
	SourceUpdated    int `json:"source_updated,omitempty"`
	MaterialsUpdated int `json:"materials_updated,omitempty"`
	UnknownUpdated   int `json:"unknown_updated,omitempty"`
}

type AutoScrapeResult struct {
	Status         string `json:"status"`
	CandidateCount int    `json:"candidate_count"`
	TaskID         int64  `json:"task_id,omitempty"`
	Error          string `json:"error,omitempty"`
}

type Result struct {
	UpdateReasons
	AutoScrape *AutoScrapeResult `json:"auto_scrape,omitempty"`

	LibraryResults []LibraryResult `json:"library_results,omitempty"`
	AddedPending   int             `json:"added_pending,omitempty"`
	Success        int             `json:"success"`
	Pending        int             `json:"pending"`
	// 组级增量扫描统计。full 也会写入基线，因此这两组字段对两种模式都有效。
	Mode            string `json:"mode,omitempty"`
	GroupsTotal     int    `json:"groups_total,omitempty"`
	GroupsDone      int    `json:"groups_done,omitempty"`
	UnchangedGroups int    `json:"unchanged_groups,omitempty"`
	Added           int    `json:"added,omitempty"`
	Updated         int    `json:"updated,omitempty"`
	Deleted         int    `json:"deleted,omitempty"`
	// Conflicts reports protected old rows kept on group dependency paths.
	Conflicts        []store.ScanConflict `json:"conflicts,omitempty"`
	IndexChanged     bool                 `json:"index_changed,omitempty"`
	CleanupPerformed bool                 `json:"cleanup_performed"`
	Incomplete       bool                 `json:"incomplete,omitempty"`
	// Skipped counts non-HTTP sources and members of oversized/non-regular input groups.
	// Rejected inputs preserve their old index; Incomplete prevents cleanup.
	Skipped int `json:"skipped"`
	Failed  int `json:"failed"`
	// UnreadableNFO 表示侧车存在但解析失败的条目数。这类条目保留上一版元数据
	// 与可见状态，只跟随文件刷新派生列，原因写入影片的 last_scrape_error。
	UnreadableNFO int `json:"unreadable_nfo,omitempty"`
	// IndexedSources is populated only by RescanOne after metadata/actors commit.
	// It is internal evidence, not a new public scan-response field.
	IndexedSources []string `json:"-"`
	// RefreshTags are scan-committed NFO/image paths whose cached tags may be stale.
	RefreshTags []string `json:"-"`
	// AddedMissingNFOIDs are rows first created without an NFO by committed scan groups.
	AddedMissingNFOIDs []int64 `json:"-"`
}

type candidate struct {
	path        string
	info        os.FileInfo
	base        string
	part        int
	groupKey    string
	anchor      bool
	versionName string
	versionMark string
}

// scanOptions 一次扫描的上下文。
//
// manualPaths 是「该库中已标记为人工录入的 source_path」集合：扫库/重扫只负责按磁盘
// 现状重建索引，不该把人工录入降级成自动刮削结果，所以命中的条目保留 manual。
type scanOptions struct {
	manualPaths    map[string]bool
	nonDestructive bool
}

// Progress 单次媒体库扫描的进度快照，供管理端轮询展示。
type Progress struct {
	LibraryID   int64  `json:"library_id"`
	LibraryName string `json:"library_name"`
	Total       int    `json:"total"`
	Done        int    `json:"done"`
	Current     string `json:"current"`
	Result      Result `json:"result"`
}

var cdPartPattern = regexp.MustCompile(`(?i)^(.*?)[ ._-]+CD([1-9][0-9]*)$`)

// RescanOne 只重扫一个 .strm，用于单条刮削/编辑后立即刷新索引。
//
// 与 Scan 的两点关键差异：
//   - **不跑 DeleteMissingSources**：单文件重扫不该触发「按磁盘现状删索引」，
//     否则一次误传路径就能删掉整库索引；
//   - 只处理该文件所属的分组（CD1/CD2 同组一起重建 AdditionalParts），
//     批量刮削用独立的定向索引刷新，不调用此入口。
func RescanOne(s *store.Store, lib store.Library, strmPath string) (Result, error) {
	return rescanOne(s, lib, strmPath, false)
}

// ReindexOne rebuilds current metadata without deleting invalid source records,
// including other members of a CD group. Skipped targets remain incomplete.
func ReindexOne(s *store.Store, lib store.Library, strmPath string) (Result, error) {
	return rescanOne(s, lib, strmPath, true)
}

func rescanOne(s *store.Store, lib store.Library, strmPath string, nonDestructive bool) (Result, error) {
	var result Result
	info, err := os.Stat(strmPath)
	if err != nil {
		return result, err
	}
	if info.IsDir() || !strings.EqualFold(filepath.Ext(strmPath), ".strm") {
		return result, errors.New("不是 .strm 文件: " + strmPath)
	}
	// 与整库扫描同口径：重扫不覆盖已有的 manual（详情抽屉的「重读源」也走这里）。
	manualPaths, err := s.ManualSourcePaths(lib.ID)
	if err != nil {
		return result, err
	}
	item := scanCandidateForPath(strmPath)
	item.info = info
	group, err := collectGroup(item)
	if err != nil {
		return result, err
	}
	if len(group) == 0 {
		return result, fmt.Errorf("empty group %s", strmPath)
	}
	// Version groups and anchors that still carry stored versions go through
	// the same group commit as library scans. Everything else keeps the
	// original single-file entry: non-stacked CD members are independent rows,
	// so oversize/non-HTTP handling must stay per-member.
	versionGroup := strings.HasPrefix(group[0].groupKey, versionGroupKeyPrefix)
	if versionGroup {
		return scanSingleGroup(context.Background(), s, lib, group[0].groupKey, group, manualPaths, nonDestructive)
	}
	opts := scanOptions{manualPaths: manualPaths, nonDestructive: nonDestructive}
	if err := scanGroup(s, lib, group, opts, &result); err != nil {
		if errors.Is(err, ErrSourceTooLarge) || errors.Is(err, nfo.ErrTooLarge) || errors.Is(err, regularfile.ErrNotRegular) {
			result.Skipped += len(group)
			result.Incomplete = true
			slog.Warn("重扫跳过超限或非普通文件所在分组", "source", strmPath, "error", err)
			return result, nil
		}
		return result, err
	}
	return finishIndexScan(result)
}

func scanCandidateForPath(path string) candidate {
	base := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	item := candidate{path: path, base: base, groupKey: path}
	if match := cdPartPattern.FindStringSubmatch(base); match != nil {
		item.base = match[1]
		item.part = parsePart(match[2])
		item.groupKey = filepath.Join(filepath.Dir(path), strings.ToLower(match[1]))
	}
	return item
}

// Every mutation now commits its own version. A failed read still makes the
// inventory incomplete, so Scan skips reconciliation and reports an error.
func finishIndexScan(result Result) (Result, error) {
	if result.Failed > 0 {
		return result, errors.New("scan incomplete: source read failed")
	}
	return result, nil
}

const versionGroupKeyPrefix = "versions:"

func versionGroupKey(dir string) string {
	return versionGroupKeyPrefix + filepath.Clean(dir)
}

func versionMarkLabel(mark string) string {
	switch mark {
	case "C":
		return "中文字幕"
	case "UC":
		return "中文无码"
	case "U":
		return "无码破解"
	}
	return ""
}

var bonusVersionFolder = regexp.MustCompile(`^[A-Za-z0-9]*[A-Za-z][A-Za-z0-9]*-[0-9]+$`)

// alternateVersionName maps a sibling STRM stem to a recognized same-directory
// version label. A bonus V must immediately follow the numeric part of a catalog number.
func alternateVersionName(stem, folder string) (name, mark string, ok bool) {
	if stem == folder+"V" && bonusVersionFolder.MatchString(folder) {
		return "特典版", "", true
	}
	for _, suffix := range []string{"-C", "-UC", "-U"} {
		if strings.EqualFold(stem, folder+suffix) {
			mark = strings.ToUpper(suffix[1:])
			return versionMarkLabel(mark), mark, true
		}
	}
	if strings.HasPrefix(stem, folder+" - ") {
		label := strings.TrimSpace(stem[len(folder)+3:])
		if label == "" {
			return "", "", false
		}
		switch {
		case strings.EqualFold(label, "C"):
			return versionMarkLabel("C"), "C", true
		case strings.EqualFold(label, "UC"):
			return versionMarkLabel("UC"), "UC", true
		case strings.EqualFold(label, "U"):
			return versionMarkLabel("U"), "U", true
		}
		return label, "", true
	}
	return "", "", false
}

// VersionDisplayName returns the Emby-facing display name for a recognized
// same-directory version source (C/UC/U map to Chinese capability labels and
// other labels keep their raw text). The unmarked folder anchor returns false.
func VersionDisplayName(sourcePath string) (string, bool) {
	stem := strings.TrimSuffix(filepath.Base(sourcePath), filepath.Ext(sourcePath))
	name, _, ok := alternateVersionName(stem, filepath.Base(filepath.Dir(sourcePath)))
	return name, ok
}

// IsUnmarkedSTRM distinguishes an ordinary single source from a named
// version or CD part. It does not imply that a source joins a version group.
func IsUnmarkedSTRM(sourcePath string) bool {
	ext := filepath.Ext(sourcePath)
	if !strings.EqualFold(ext, ".strm") {
		return false
	}
	stem := strings.TrimSuffix(filepath.Base(sourcePath), ext)
	if stem == "" || cdPartPattern.MatchString(stem) {
		return false
	}
	if base, label, ok := strings.Cut(stem, " - "); ok && base != "" && strings.TrimSpace(label) != "" {
		return false
	}
	if i := strings.LastIndexByte(stem, '-'); i > 0 {
		if _, _, marked := alternateVersionName(stem, stem[:i]); marked {
			return false
		}
	}
	if strings.HasSuffix(stem, "V") || strings.HasSuffix(stem, "v") {
		return !bonusVersionFolder.MatchString(strings.TrimSuffix(stem[:len(stem)-1], "-"))
	}
	return true
}

// assignVersionGroups marks the folder's version family: the exact-name main
// anchor (optional) and recognized alternate siblings. A group is recognized
// even without an anchor so C/U/UC-only folders stay one movie; unrecognized
// neighbors in a directory of ordinary movies remain standalone.
func assignVersionGroups(items []candidate) {
	if len(items) == 0 {
		return
	}
	folder := filepath.Base(filepath.Dir(items[0].path))
	key := versionGroupKey(filepath.Dir(items[0].path))
	family := false
	for i := range items {
		if items[i].part != 0 {
			continue
		}
		if items[i].base == folder {
			items[i].groupKey = key
			items[i].anchor = true
			family = true
			continue
		}
		if name, mark, ok := alternateVersionName(items[i].base, folder); ok {
			items[i].groupKey = key
			items[i].versionName = name
			items[i].versionMark = mark
			family = true
		}
	}
	if !family {
		return
	}
}

// collectGroup finds all files that belong to the target's group. CD targets
// collect CD parts only (never version siblings); other targets collect their
// same-directory version group, or themselves when no anchor applies.
// Directory listing failures are returned: a temporary read error must not
// shrink a group's dependency set or let a commit proceed.
func collectGroup(target candidate) ([]candidate, error) {
	dir := filepath.Dir(target.path)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	if target.part == 0 {
		var items []candidate
		for _, entry := range entries {
			if entry.IsDir() || !strings.EqualFold(filepath.Ext(entry.Name()), ".strm") {
				continue
			}
			path := filepath.Join(dir, entry.Name())
			item := scanCandidateForPath(path)
			if item.part > 0 {
				continue
			}
			if path == target.path {
				item = target // Legacy single-file scans still use the target's stat.
			}
			items = append(items, item)
		}
		if len(items) == 0 {
			return []candidate{target}, nil
		}
		sort.Slice(items, func(i, j int) bool { return items[i].path < items[j].path })
		assignVersionGroups(items)
		for _, item := range items {
			if item.path != target.path {
				continue
			}
			group := make([]candidate, 0)
			for _, member := range items {
				if member.groupKey == item.groupKey {
					group = append(group, member)
				}
			}
			return group, nil
		}
		return []candidate{target}, nil
	}
	group := []candidate{target}
	want := strings.ToLower(target.base)
	for _, entry := range entries {
		if entry.IsDir() || !strings.EqualFold(filepath.Ext(entry.Name()), ".strm") {
			continue
		}
		name := strings.TrimSuffix(entry.Name(), filepath.Ext(entry.Name()))
		match := cdPartPattern.FindStringSubmatch(name)
		if match == nil || strings.ToLower(match[1]) != want {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		if path == target.path {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return nil, err
		}
		group = append(group, candidate{path: path, info: info, base: match[1],
			part: parsePart(match[2]), groupKey: target.groupKey})
	}
	return group, nil
}

func stackedGroup(group []candidate) (candidate, []candidate, bool) {
	var primary candidate
	var found bool
	for _, item := range group {
		if item.part == 1 {
			primary, found = item, true
			break
		}
	}
	if !found || len(group) < 2 {
		return candidate{}, nil, false
	}
	sort.Slice(group, func(i, j int) bool { return group[i].part < group[j].part })
	parts := make([]candidate, 0, len(group)-1)
	for _, item := range group {
		if item.path != primary.path {
			parts = append(parts, item)
		}
	}
	return primary, parts, true
}

func containerForSource(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" {
		return ""
	}
	return container(u.Path)
}

// scanGroup shares CD stacking between legacy single-file reindexing.
// Progress reporting and missing-source reconciliation remain with the caller.
func scanGroup(s *store.Store, lib store.Library, group []candidate, opts scanOptions, result *Result) error {
	primary, parts, ok := stackedGroup(group)
	if !ok {
		for _, item := range group {
			if err := scanCandidate(s, lib, item, nil, opts, result); err != nil {
				if errors.Is(err, ErrSourceTooLarge) || errors.Is(err, nfo.ErrTooLarge) || errors.Is(err, regularfile.ErrNotRegular) {
					// Without CD1 these are independent rows, not a stack.
					result.Skipped++
					result.Incomplete = true
					slog.Warn("重扫跳过超限或非普通文件", "source", item.path, "error", err)
					continue
				}
				return err
			}
		}
		return nil
	}
	partPaths := make([]string, 0, len(parts))
	for _, part := range parts {
		// A stacked row depends on every member, not only its primary URL.
		if _, err := readSourceFile(part.path); err != nil {
			return err
		}
		partPaths = append(partPaths, part.path)
	}
	return scanCandidate(s, lib, primary, partPaths, opts, result)
}

func scanCandidate(s *store.Store, lib store.Library, item candidate, additionalParts []string, opts scanOptions, result *Result) error {
	line, hash, err := ReadSourceWithHash(item.path)
	if err != nil {
		if errors.Is(err, ErrSourceTooLarge) || errors.Is(err, regularfile.ErrNotRegular) {
			return err
		}
		result.Failed++
		// Continue indexing readable items, but report an incomplete scan at
		// the end and never run missing-source cleanup on this inventory.
		return nil
	}
	// Even if CD1 wins or the source is non-HTTP, both stack dependencies
	// must pass the size/type checks before any single-row mutation.
	var sidecars [2]scanSidecar
	for i := range sidecars {
		if i == 1 && len(additionalParts) == 0 {
			break
		}
		path := nfo.SidecarPath(item.path, i == 1)
		data, err := nfo.ReadFile(path)
		if errors.Is(err, nfo.ErrTooLarge) || errors.Is(err, regularfile.ErrNotRegular) {
			return err
		}
		// Other read failures are per-movie notes here, not inventory failures.
		sidecars[i] = scanSidecar{path: path, present: !errors.Is(err, os.ErrNotExist), data: data, readErr: err}
	}
	// Non-HTTP sources keep their existing removal policy, but only after
	// dependencies have passed the size boundary, like library scans.
	if !ValidHTTP(line) {
		if opts.nonDestructive {
			result.Skipped++
			return nil
		}
		if id, err := s.MovieIDByPath(item.path); err == nil {
			if err := s.DeleteIndexedMovie(id); err != nil && !store.NotFound(err) {
				return err
			}
		} else if !store.NotFound(err) {
			return err
		}
		result.Skipped++
		return nil
	}
	record := recordPlan{movie: store.Movie{
		LibraryID: lib.ID, SourcePath: item.path, OutputDir: filepath.Dir(item.path),
		Status: "pending", AdditionalParts: additionalParts,
	}}
	images, err := orderedArtwork(record.movie.OutputDir, item.path, false)
	if err != nil {
		return err
	}
	record.applyMetadata(line, hash, opts.manualPaths[item.path], sidecars[:], images)
	if record.metaUnreadable {
		// 侧车存在但读不出来：这不是「删掉元数据」的信号。已索引的行保留旧元数据
		// 与可见状态，只跟随文件刷新派生列；原因写进 last_scrape_error。
		if err := s.IndexMovieUnreadableNFO(record.movie, item.info.Size(), item.info.ModTime(), record.metaError); err != nil {
			return err
		}
		result.UnreadableNFO++
		return nil
	}
	if _, err := s.IndexMovie(record.movie, item.info.Size(), item.info.ModTime(), record.actors); err != nil {
		return err
	}
	if record.movie.NFOPath != "" {
		result.Success++
		result.IndexedSources = append(result.IndexedSources, item.path)
	} else {
		result.Pending++
	}
	return nil
}

// scanSidecar 仅携带读取结果，不复制整库指纹和刮削刷新缓存的解析对象。
type scanSidecar struct {
	path    string
	present bool
	data    []byte
	readErr error
}

// applyMetadata 只投影已读取的输入，不决定分组、提交或清理。图片独立于 NFO，
// 即使待补录也要保留；CD1 优先，只有共享侧车可读才消除前一个错误。
func (r *recordPlan) applyMetadata(line, hash string, manual bool, sidecars []scanSidecar, images []imageSnapshot) {
	setSource(&r.movie, line)
	applyArtworkSnapshots(&r.movie, images)
	var badPath string
	var badErr error
	for _, file := range sidecars {
		if !file.present {
			continue
		}
		var meta nfo.MovieMeta
		err := file.readErr
		if err == nil {
			meta, err = nfo.ReadBytes(file.data)
		}
		if err != nil {
			badPath, badErr = file.path, err
			continue
		}
		applyMeta(&r.movie, meta, file.path, line, hash)
		if manual {
			r.movie.Status = "manual"
		}
		for _, actor := range meta.Actors {
			r.actors = append(r.actors, store.ActorRef{Name: actor.Name, AvatarURL: strings.TrimSpace(actor.Thumb)})
		}
		return
	}
	if badErr != nil {
		r.metaUnreadable = true
		r.metaError = nfoNote(badPath, badErr)
	}
}

// nfoNote 描述一次「文件在但读不出来」的原因，供 last_scrape_error 展示。
func nfoNote(path string, err error) string {
	note := store.ScanNFONotePrefix + path + ": " + err.Error()
	if runes := []rune(note); len(runes) > 300 {
		note = string(runes[:300]) + "…"
	}
	return note
}

func applyMeta(movie *store.Movie, meta nfo.MovieMeta, nfoPath, url, hash string) {
	movie.Status, movie.NFOPath = "success", nfoPath
	movie.Number, movie.Title, movie.OriginalTitle, movie.Plot = meta.Number, meta.Title, meta.OriginalTitle, meta.Plot
	movie.Year, movie.Premiere, movie.Rating = meta.Year, firstNonEmpty(meta.Premiered, meta.ReleaseDate), meta.Rating
	movie.Director, movie.Series, movie.Maker, movie.Label = meta.Director, meta.Series, meta.Maker, meta.Label
	movie.Collection, movie.OfficialRating, movie.SortName = meta.Collection(), meta.Mpaa, meta.SortTitle
	movie.Taglines, movie.ProviderID = meta.TaglineList(), meta.ProviderID()
	if meta.FileInfo != nil && !meta.FileInfo.MatchesSource(url, hash) {
		meta.FileInfo = nil
	}
	movie.Genres, movie.Tags, movie.Studios, movie.RuntimeSeconds = meta.Genres, meta.Tags, meta.Studios, meta.RuntimeSeconds()
}

func parsePart(raw string) int {
	var value int
	for _, digit := range raw {
		value = value*10 + int(digit-'0')
	}
	return value
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			return value
		}
	}
	return ""
}

func setSource(movie *store.Movie, raw string) {
	u, err := url.Parse(raw)
	if err == nil && u.Scheme != "" {
		movie.SourceProtocol = strings.ToLower(u.Scheme)
		movie.SourceContainer = container(u.Path)
		return
	}
	if index := strings.Index(raw, "://"); index > 0 {
		movie.SourceProtocol = strings.ToLower(raw[:index])
	}
}

func container(path string) string {
	return strings.TrimPrefix(strings.ToLower(filepath.Ext(path)), ".")
}

func ValidHTTP(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}
