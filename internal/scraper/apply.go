package scraper

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"emby-go/internal/imageutil"
	"emby-go/internal/metatube"
	"emby-go/internal/nfo"
	"emby-go/internal/store"
)

// officialRating 与官方 Jellyfin 插件保持一致：AV 类内容统一分级。
const officialRating = "JP-18+"

const autoMarksReviewMessage = "NFO 已保存，自动标记归属记录失败；请人工核对标签与归属记录，不要直接重新刮削；重扫不能恢复归属记录。"

// maxImageBytes 单张图片的下载上限，避免上游返回异常大文件把内存打满。
const maxImageBytes = 32 << 20

// 图片落位（需求 5c 步骤 7）：MetaTube 的图片类型 → 本库惯用文件名。
var imageTargets = []struct {
	kind string
	name string
}{
	{"primary", "poster.webp"},
	{"backdrop", "fanart.webp"},
	{"thumb", "landscape.webp"},
}

// ApplyOptions 一次落盘的参数。
type ApplyOptions struct {
	Provider  string
	ID        string
	Overwrite bool
	// Refresh 为真时写入后立即单文件重扫该片（单条手动路径用）；
	// 批量/定时路径传 false，由调用方根据落盘结果定向刷新。
	Refresh bool
	// Position 是标记里的裁切位置，只作用于主海报（primary）；nil 表示沿用上游默认。
	Position *float64
	// StillURLs overrides the upstream still list with trusted server-resolved URLs.
	// Nil downloads all upstream stills; an explicit empty slice downloads none.
	StillURLs  []string
	CreateOnly bool // create a missing NFO but never update a path that appeared concurrently.
}

// ApplyResult 一次刮削的结果。
type ApplyResult struct {
	MovieID    int64
	Provider   string
	ProviderID string
	Number     string
	Title      string
	Translated bool
	NFOPath    string   // 实际提交的 NFO；即使随后取消也保留
	Images     []string // 落盘的图片路径（供上层失效 tag 缓存）
	ImageCount int
	ImageWarn  []string
	// RefreshError 记录「元数据已写入但索引刷新失败」，供上层提示（不算整体失败）。
	RefreshError string
	// AutoMarksError 记录 NFO 已保存但生成标签归属未持久化；重扫不能恢复归属。
	AutoMarksError string
}

// Apply 把指定候选写入 NFO 与图片。
//
// 顺序刻意是「先图片后 NFO」：图片尽力而为（失败只记 warn），
// 元数据成功即算成功；若先写 NFO 再下图，中途失败会留下「元数据已更新但图没换」的
// 半成品且无法从 NFO 判断，反过来则最多是图旧了一点。
func (s *Scraper) Apply(ctx context.Context, movie store.Movie, info metatube.MovieInfo, opts ApplyOptions) (ApplyResult, error) {
	result := ApplyResult{MovieID: movie.ID, Provider: info.Provider, ProviderID: providerID(info.Provider, info.ID)}
	result.Number = info.Number
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if opts.CreateOnly {
		if exists, err := existingMovieSidecar(movie); exists || err != nil {
			return result, err
		}
	}

	title, plot, translated := s.translateFields(ctx, info)
	if err := ctx.Err(); err != nil {
		return result, err
	}
	result.Title, result.Translated = title, translated

	// 版本标记（-C / -U / -UC）取自文件名，文件名没有标记时再看同目录外挂字幕：
	// 既写进 NFO 标签，也给主海报贴角标。多版本组共享一部影片的 NFO/海报，
	// 不能把某个成员的文件名标记当成整部影片的标记写入或贴角标。
	mark, hasMark := versionMark{}, false
	var currentMarks []string
	if !movie.HasVersions() {
		mark, hasMark = versionMarkFor(movie.SourcePath)
	} else {
		// 组内已有归属的旧自动标记保留，但不再新增/移除任何单成员标记。
		currentMarks = append([]string(nil), movie.AutoMarks...)
	}

	// 图片落盘（只补缺失时不覆盖已有文件）。
	dir := strings.TrimSpace(movie.OutputDir)
	if dir == "" {
		dir = filepath.Dir(movie.SourcePath)
	}
	if s.cfg.DownloadImages {
		for _, target := range imageTargets {
			if err := ctx.Err(); err != nil {
				return result, err
			}
			// 角标只贴主海报（primary）：thumb/backdrop 在客户端是宽幅背景图，贴角标会挡画面。
			badge := ""
			var position *float64
			if target.kind == "primary" {
				if hasMark {
					badge = mark.Badge
				}
				position = opts.Position
			}
			path, err := s.downloadImage(ctx, info, target.kind, filepath.Join(dir, target.name), badge, position, opts.Overwrite)
			if err != nil {
				if ctxErr := ctx.Err(); ctxErr != nil {
					return result, ctxErr
				}
				// 图片尽力而为：元数据成功即算成功（需求 A5 #28）。
				slog.Warn("刮削下载图片失败", "movie_id", movie.ID, "kind", target.kind, "error", err)
				result.ImageWarn = append(result.ImageWarn, target.kind+": "+err.Error())
				continue
			}
			if path != "" {
				result.Images = append(result.Images, path)
				result.ImageCount++
			}
		}
		urls := opts.StillURLs
		if urls == nil {
			// 上游详情是自动、批量和手动刮削共用的来源；默认下载全部，
			// 不受管理界面候选预览的 24 张上限影响。
			urls = make([]string, 0, len(info.PreviewImages))
			seen := make(map[string]bool, len(info.PreviewImages))
			for _, raw := range info.PreviewImages {
				url := strings.TrimSpace(raw)
				if url == "" || seen[url] {
					continue
				}
				seen[url] = true
				urls = append(urls, url)
			}
		}
		for i, url := range urls {
			if err := ctx.Err(); err != nil {
				return result, err
			}
			name := fmt.Sprintf("fanart%d.webp", i+1)
			path, err := s.downloadExtraBackdrop(ctx, info, url, filepath.Join(dir, "extrafanart", name), opts.Overwrite)
			if err != nil {
				if ctxErr := ctx.Err(); ctxErr != nil {
					return result, ctxErr
				}
				slog.Warn("刮削下载剧照失败", "movie_id", movie.ID, "image", name, "error", err)
				result.ImageWarn = append(result.ImageWarn, "extrafanart/"+name+": "+err.Error())
				continue
			}
			if path != "" {
				result.Images = append(result.Images, path)
				result.ImageCount++
			}
		}
	}

	fields := buildFields(info, title, plot, opts.Overwrite)
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if hasMark {
		currentMarks = []string{mark.Tag}
	}
	var path string
	var owned []string
	var err error
	if opts.CreateOnly {
		path, owned, err = writeNFOCreateOnly(movie, fields, currentMarks)
	} else {
		path, owned, err = writeNFO(movie, fields, currentMarks)
	}
	if err != nil {
		return result, err
	}
	if opts.CreateOnly && path == "" {
		return result, nil
	}
	result.NFOPath = path
	// NFO 已提交，先记下实际归属再检查取消，避免后续重扫或取消漏记已提交的标签。
	// 这不是联合事务；失败必须保留为部分成功，不能用重扫猜回归属。
	if !slices.Equal(movie.AutoMarks, owned) {
		if s.store == nil {
			result.AutoMarksError = "auto marks persistence unavailable: store is nil"
		} else if err := s.store.SetAutoMarks(movie.ID, owned); err != nil {
			result.AutoMarksError = err.Error()
		}
		if result.AutoMarksError != "" {
			slog.Warn("NFO 已保存但标记归属记录失败", "movie_id", movie.ID, "error", result.AutoMarksError)
		}
	}
	// 已提交的文件不回滚，但取消后不再更新刮削状态或触发重扫。
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if s.store != nil {
		// NFO 成功但归属失败仍计成功，同时保留可供批量诊断的人工核对提示。
		note := ""
		if result.AutoMarksError != "" {
			note = autoMarksReviewMessage
		}
		if err := s.store.SetScrapeResult(movie.ID, note); err != nil {
			slog.Warn("写入刮削结果失败", "movie_id", movie.ID, "error", err)
		}
	}
	// 单条路径：写完立即单文件重扫，让元数据马上对 API 生效。
	// 批量路径交付实际落盘结果，由调用方在任务收尾按组刷新。
	if opts.Refresh && s.store != nil {
		if err := s.rescan(movie); err != nil {
			// 重扫失败不算刮削失败：NFO 已落盘，下次扫库会把元数据带进索引。
			slog.Warn("刮削后单文件重扫失败", "movie_id", movie.ID, "error", err)
			result.RefreshError = err.Error()
		}
	}
	return result, nil
}

// translateFields 按开关翻译标题与简介。任一失败都回退原文并记日志，不阻断刮削（需求 A5 #31）。
func (s *Scraper) translateFields(ctx context.Context, info metatube.MovieInfo) (title, plot string, translated bool) {
	title = strings.TrimSpace(info.Title)
	plot = strings.TrimSpace(info.Summary)
	if !s.cfg.Translate.Enabled() {
		return title, plot, false
	}
	// 只翻开启的字段；两个都开时合成一次请求，省一次往返与一份配额。
	texts := make([]string, 0, 2)
	kinds := make([]string, 0, 2)
	if s.cfg.TranslateTitle && title != "" {
		texts = append(texts, title)
		kinds = append(kinds, "title")
	}
	if s.cfg.TranslatePlot && plot != "" {
		texts = append(texts, plot)
		kinds = append(kinds, "plot")
	}
	if len(texts) == 0 {
		return title, plot, false
	}
	response, err := s.tr.Translate(ctx, texts)
	if err != nil {
		// 取消交给 Apply 返回，不能作为普通失败继续用原文覆盖 NFO。
		if ctx.Err() != nil {
			return title, plot, false
		}
		slog.Warn("刮削翻译失败，已回退原文", "provider", info.Provider, "id", info.ID, "error", err)
		return title, plot, false
	}
	for i, kind := range kinds {
		if i >= len(response.Texts) {
			break
		}
		switch kind {
		case "title":
			title = response.Texts[i]
		case "plot":
			plot = response.Texts[i]
		}
	}
	slog.Debug("刮削翻译完成", "provider", info.Provider, "id", info.ID,
		"target_lang", s.tr.TargetLang(), "cache", response.CacheStatus, "detected", response.DetectedSrc)
	return title, plot, true
}

// imageCommitLock 是「某个图片目标路径一把锁」的条目。
// refs 是正在持有或正在等待该锁的调用数，只在 imageCommitGuard 下读写。
type imageCommitLock struct {
	mu   sync.Mutex
	refs int
}

// 唯一临时文件隔离编码，目标路径锁串行提交，兼容 Windows 的并发替换限制。
//
// 条目必须能回收：此前这是只增不删的 sync.Map，条目随「见过的图片路径数」永久驻留
// （每条约 100B+），一部片 N 张图 × 全库影片，长跑进程会被历史路径数拖住。
// 改为引用计数 + 归零摘除：驻留量只与「此刻在飞行的路径数」成正比。
// 不能用有界 LRU 放锁——淘汰一把仍被持有的锁会让同一路径出现第二把 mutex，
// 互斥语义当场失效（提交期 rename 撞车正是这把锁要防的）。
var (
	imageCommitGuard sync.Mutex
	imageCommitLocks = make(map[string]*imageCommitLock)
)

// lockImageCommit 取得某个目标路径的提交权，返回的函数调用即释放。
func lockImageCommit(key string) func() {
	imageCommitGuard.Lock()
	entry := imageCommitLocks[key]
	if entry == nil {
		entry = &imageCommitLock{}
		imageCommitLocks[key] = entry
	}
	// 先加引用再等锁：只有 refs 归零的条目才会被摘除，所以「有人持有或排队」的
	// 条目不会被后来者当成不存在而新建第二把锁（否则互斥就破了）。
	entry.refs++
	imageCommitGuard.Unlock()

	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		imageCommitGuard.Lock()
		entry.refs--
		if entry.refs == 0 {
			if current, ok := imageCommitLocks[key]; ok && current == entry {
				delete(imageCommitLocks, key)
			}
		}
		imageCommitGuard.Unlock()
	}
}

// downloadImage 下载一张图并转 webp 落盘；只补缺失模式下已有文件则跳过（返回空路径）。
// badge 非空时由后端把角标合成进图里再返回（只对主海报传）。
func (s *Scraper) downloadImage(ctx context.Context, info metatube.MovieInfo, kind, dest, badge string,
	position *float64, overwrite bool) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if !overwrite {
		if stat, err := os.Stat(dest); err == nil && !stat.IsDir() && stat.Size() > 0 {
			return "", nil
		}
	}
	// 不传 url 参数：后端按 provider:id 自己取源图并按类型裁到约定比例。
	// 某些来源没有某类图时后端会返回错误，我们记 warn 跳过（图片尽力而为）。
	url := s.client.ImageURL(kind, info.Provider, info.ID, metatube.ImageOptions{
		Quality: s.cfg.ImageQuality, Badge: badge, Position: position,
	})
	data, err := s.client.Download(ctx, url, maxImageBytes)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return "", ctxErr
	}
	if err != nil {
		return "", err
	}
	if len(data) == 0 {
		return "", errors.New("图片内容为空")
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return "", err
	}
	// 同目录唯一临时文件：独立刮削请求可并发写同一目标，清理只涉及本次文件。
	file, err := os.CreateTemp(filepath.Dir(dest), filepath.Base(dest)+"-*.tmp")
	if err != nil {
		return "", err
	}
	tmp := file.Name()
	defer os.Remove(tmp)
	// EncodeWebP 按路径打开文件；先关闭 CreateTemp 的句柄以兼容 Windows。
	if err := file.Close(); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := imageutil.EncodeWebP(bytes.NewReader(data), tmp); err != nil {
		return "", fmt.Errorf("转 webp 失败: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	key, err := filepath.Abs(dest)
	if err != nil {
		return "", err
	}
	// 归一化到「绝对路径 + Clean」：同一目标的不同写法必须落到同一把提交锁。
	release := lockImageCommit(filepath.Clean(key))
	defer release()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if !overwrite {
		if stat, err := os.Stat(dest); err == nil && !stat.IsDir() && stat.Size() > 0 {
			return "", nil
		}
	}
	if err := os.Rename(tmp, dest); err != nil {
		return "", err
	}
	return dest, nil
}

// providerID writes the MetaTube plugin identity used by NFOs and lookups.
func providerID(provider, id string) string {
	return metatube.FormatProviderID(provider, id)
}

// ParseStoredProviderID accepts plugin identities and the old
// metatube:provider:id marker. Legacy IDs are opaque raw values: never
// percent-decode them, and they carry no Position/Update suffix.
func ParseStoredProviderID(raw string) (metatube.ProviderID, bool) {
	if !strings.HasPrefix(raw, "metatube:") {
		return metatube.ParseProviderIDValue(raw)
	}
	parts := strings.SplitN(strings.TrimPrefix(raw, "metatube:"), ":", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return metatube.ProviderID{}, false
	}
	return metatube.ProviderID{Provider: parts[0], ID: parts[1]}, true
}

// CanonicalProviderID turns a stored marker into the official search value the
// admin UI may display and prefill. Legacy metatube: markers are opaque: the
// text after the prefix is only reusable when it already is that identity's
// official format, otherwise callers must not build a search from it (the
// opaque ID could name a different film).
func CanonicalProviderID(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false
	}
	if rest, legacy := strings.CutPrefix(raw, "metatube:"); legacy {
		pid, ok := ParseStoredProviderID(raw)
		if !ok || providerID(pid.Provider, pid.ID) != rest {
			return "", false
		}
		return rest, true
	}
	pid, ok := metatube.ParseProviderIDValue(raw)
	if !ok {
		return "", false
	}
	return pid.String(), true
}

// SplitProviderID keeps the lookup pair for callers that do not act on the suffix.
func SplitProviderID(raw string) (provider, id string, ok bool) {
	pid, ok := ParseStoredProviderID(raw)
	return pid.Provider, pid.ID, ok
}

// buildFields 把详情映射为 NFO 字段（映射表见需求 4.4）。
// 生成的版本标签独立交给 NFO 归属合并，不混入上游 Tags。
func buildFields(info metatube.MovieInfo, title, plot string, overwrite bool) nfo.ScrapeFields {
	premiered, year := splitReleaseDate(info.ReleaseDate)
	// 映射表：genres → Genres（不翻译）、label → Label + Tags。
	// 刻意不把 genres 也塞进 tags：Emby 里两者是不同维度，重复写入会让客户端
	// 的类型/标签筛选出现同一批重复项。
	tags := []string{}
	if label := strings.TrimSpace(info.Label); label != "" {
		tags = append(tags, label)
	}
	studios := []string{}
	if maker := strings.TrimSpace(info.Maker); maker != "" {
		studios = append(studios, maker)
	}
	actors := make([]nfo.Actor, 0, len(info.Actors))
	for _, name := range info.Actors {
		if name = strings.TrimSpace(name); name != "" {
			actors = append(actors, nfo.Actor{Name: name, Type: "Actor"})
		}
	}
	runtime := max(info.Runtime, 0)
	// 番号先归一化：强制大写、统一分隔符，再补上破折号
	//（abf_018 / ABF 018 / ABF018 → ABF-018，T28036 → T28-036），<num> 与标题前缀都用它。
	// <title>/<sorttitle> 统一为「番号 标题」：库内条目按番号聚拢、排序也按番号走；
	// 标题取译文（未开翻译或翻译失败时 translateFields 已回退原文）。
	number := dashedNumber(metatube.Normalize(info.Number))
	displayTitle := joinNumberTitle(number, title)
	return nfo.ScrapeFields{
		Number:        number,
		Title:         displayTitle,
		OriginalTitle: strings.TrimSpace(info.Title),
		SortTitle:     displayTitle,
		Plot:          plot,
		Year:          year,
		Premiered:     premiered,
		Rating:        info.Score,
		Mpaa:          officialRating,
		Director:      strings.TrimSpace(info.Director),
		Maker:         strings.TrimSpace(info.Maker),
		Label:         strings.TrimSpace(info.Label),
		Runtime:       runtime,
		Series:        strings.TrimSpace(info.Series),
		ProviderID:    providerID(info.Provider, info.ID),
		Genres:        info.Genres,
		Tags:          tags,
		Studios:       studios,
		Actors:        actors,
		Overwrite:     overwrite,
	}
}

// joinNumberTitle 拼「番号 标题」（单个空格分隔）；番号或标题缺失时只保留非空的一项。
//
// 标题开头已带该番号时不再重复拼，而是把那段番号改写成传入的规范形态
// （强制大写、统一分隔符、带破折号），免得同一部片在库里出现 ABF-018 / abf_018 / ABF018 混杂。
// 判定走 metatube.SameNumber：ABF018 / abf_018 / ABF-018 视为同一个番号；
// ABF-0182、ABF-018X 这类「番号只是前缀片段」的标题不算已带番号，照常拼前缀。
func joinNumberTitle(number, title string) string {
	number, title = strings.TrimSpace(number), strings.TrimSpace(title)
	switch {
	case number == "":
		return title
	case title == "":
		return number
	}
	lead := leadingNumber(title)
	if !metatube.SameNumber(lead, number) {
		return number + " " + title
	}
	return number + title[len(lead):]
}

// numberWithDash 匹配「2 个以上字母 + 纯数字」这种断点无歧义的番号写法
// （可选的前导数字：259LUXU1234 → 259LUXU-1234）。
// 前缀里夹着数字的写法（FC2PPV1234567、H4610）断点在哪无法判断，一律不猜，
// 留给 dashedSeries 逐系列登记。
var numberWithDash = regexp.MustCompile(`^(\d*[A-Z]{2,})(\d+)$`)

// seriesNumberRules 系列级番号规则：前缀命中且剩余部分全为数字时，改写成 alias + "-" + 数字。
// 通用规则覆盖不到的系列逐条登记，新增一条即可；前缀互相包含时长的写在前面。
var seriesNumberRules = []struct {
	prefix string
	alias  string
}{
	// 系列名自带数字，断点在系列名之后：通用规则会错补成 T-28036。
	{"T28", "T28"},
	// 数字前缀是来源站的编号，不属于番号：259LUXU-1234 应为 LUXU-1234。
	{"259LUXU", "LUXU"},
}

// dashedNumber 把番号规范成带破折号的形态：ABF018 → ABF-018、T28036 → T28-036、
// 259LUXU1234 → LUXU-1234。入参须已过 metatube.Normalize（大写、分隔符统一）。
// 已有分隔符（ABF-018、123456-789）或断点无法判断（FC2PPV1234567、H4610）的番号原样保留。
func dashedNumber(number string) string {
	if number == "" || strings.Contains(number, "-") {
		return number
	}
	for _, rule := range seriesNumberRules {
		if rest := strings.TrimPrefix(number, rule.prefix); rest != number && digitsOnly(rest) {
			return rule.alias + "-" + rest
		}
	}
	return numberWithDash.ReplaceAllString(number, "$1-$2")
}

// digitsOnly 判断字符串是否非空且全为 ASCII 数字。
func digitsOnly(value string) bool {
	if value == "" {
		return false
	}
	for index := 0; index < len(value); index++ {
		if value[index] < '0' || value[index] > '9' {
			return false
		}
	}
	return true
}

// leadingNumber 取标题开头的番号样片段：字母、数字与 -_. 组成的连续段。
// 到空白、括号、中文等任意其它字符为止（"ABF-018（标题）" 取到 "ABF-018"）。
func leadingNumber(title string) string {
	index := 0
	for index < len(title) {
		char := title[index]
		switch {
		case char >= '0' && char <= '9', char >= 'a' && char <= 'z', char >= 'A' && char <= 'Z',
			char == '-', char == '_', char == '.':
			index++
			continue
		}
		break
	}
	return title[:index]
}

// splitReleaseDate 把 YYYY-MM-DD 拆成 premiered 与年份；解析不出来就都留空。
func splitReleaseDate(raw string) (string, int) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", 0
	}
	// 上游可能给完整时间戳，只取日期部分。
	if index := strings.IndexAny(raw, "T "); index > 0 {
		raw = raw[:index]
	}
	parsed, err := time.Parse("2006-01-02", raw)
	if err != nil {
		return "", 0
	}
	return parsed.Format("2006-01-02"), parsed.Year()
}

// movieNFOWritePath is the canonical NFO target for scrapes. Version groups
// always write their folder-level shared NFO so an old per-member NFO read as
// metadata fallback is never modified in place.
func movieNFOWritePath(movie store.Movie) string {
	if movie.VersionGroupKey != "" {
		return nfo.SharedVersionNFOPath(movie.SourcePath)
	}
	if path := strings.TrimSpace(movie.NFOPath); path != "" {
		return path
	}
	return nfo.SidecarPath(movie.SourcePath, len(movie.AdditionalParts) > 0)
}

// existingMovieSidecar checks the scanner's grouped sidecar names without parsing them.
// A malformed file or dangling link also belongs to the external writer, not discovery.
func existingMovieSidecar(movie store.Movie) (bool, error) {
	var paths []string
	if movie.VersionGroupKey != "" {
		// 多版本组只有一个共享目标；旧版成员 NFO 是只读元数据来源，不能因为
		// 它存在就阻止创建标准共享 NFO。
		paths = append(paths, nfo.SharedVersionNFOPath(movie.SourcePath))
	} else {
		paths = append(paths, nfo.SidecarPath(movie.SourcePath, false))
	}
	if path := strings.TrimSpace(movie.NFOPath); path != "" && path != paths[0] {
		paths = append(paths, path)
	}
	if len(movie.AdditionalParts) != 0 {
		paths = append(paths, nfo.SidecarPath(movie.SourcePath, true))
		for _, part := range movie.AdditionalParts {
			paths = append(paths, nfo.SidecarPath(part, false))
		}
	}
	for _, path := range paths {
		_, err := os.Lstat(path)
		if !errors.Is(err, os.ErrNotExist) {
			return err == nil, err
		}
	}
	return false, nil
}

func writeNFOCreateOnly(movie store.Movie, fields nfo.ScrapeFields, current []string) (string, []string, error) {
	// Artwork downloads may have given an external writer time to add a per-part
	// sidecar. The atomic create below still handles races on the output path itself.
	if exists, err := existingMovieSidecar(movie); exists || err != nil {
		return "", nil, err
	}
	path := movieNFOWritePath(movie)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", nil, err
	}
	owned, written, err := nfo.UpdateScrapedCreateOnlyWithAutoMarks(path, fields, movie.AutoMarks, current)
	if !written {
		path = ""
	}
	return path, owned, err
}

// writeNFO 走标签级更新器写盘。NFO 位置以影片已登记的 NFOPath 为准；
// 没有时按 scanner 的约定新建，多分段影片使用去掉 CD 后缀的共享 NFO。
func writeNFO(movie store.Movie, fields nfo.ScrapeFields, current []string) (string, []string, error) {
	path := movieNFOWritePath(movie)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", nil, err
	}
	owned, written, err := nfo.UpdateScrapedWithAutoMarks(path, fields, movie.AutoMarks, current)
	if !written {
		path = ""
	}
	return path, owned, err
}
