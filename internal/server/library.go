package server

import (
	"encoding/base64"
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"emby-go/internal/avatar"
	"emby-go/internal/cache"
	"emby-go/internal/imageutil"
	"emby-go/internal/metatube"
	"emby-go/internal/scraper"
	"emby-go/internal/store"
)

// settingAvatarsDir 演员头像目录的设置键；未设置时用 <db 同级>/avatars（需求 A4 #20）。
const settingAvatarsDir = "scrape.avatars_dir"

// avatarsDir 返回头像本地副本目录：设置项优先，否则与数据库文件同级。
func (a *App) avatarsDir() string {
	if dir, err := a.db.Setting(settingAvatarsDir); err == nil && strings.TrimSpace(dir) != "" {
		return strings.TrimSpace(dir)
	}
	return avatar.DefaultDir(a.cfg.DBPath)
}

// personAvatar 返回演员本地头像副本的路径与内容标识。
// 只有在「索引里有该演员」且「本地副本确实存在」时才返回；否则返回空串，
// 调用方回退到既有的「参演影片海报」占位行为。
//
// 走进程内短缓存：头像网格是「一个演员一张图」，逐张查库 + stat 在单连接
// SQLite 下会串行排队。命中的是查库结果而不是文件内容，文件被替换时
// tag（mtime）随之变化，客户端仍会取到新图。
func (a *App) personAvatar(name string) (string, string) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", ""
	}
	key := "av:" + name
	if raw, ok := a.imgMeta.Get(key); ok {
		path, tag, _ := strings.Cut(string(raw), "\n")
		return path, tag
	}
	path, tag := a.loadPersonAvatar(name)
	ttl := 5 * time.Minute
	if path == "" {
		// 负缓存：头像任务可能刚写入，别把「还没有」记太久。
		ttl = 30 * time.Second
	}
	a.imgMeta.Set(key, []byte(path+"\n"+tag), ttl)
	return path, tag
}

func (a *App) loadPersonAvatar(name string) (string, string) {
	actor, err := a.db.ActorAvatar(name)
	if err != nil || actor.Name == "" {
		return "", ""
	}
	path := avatar.Path(a.avatarsDir(), actor.Name)
	if info, err := os.Stat(path); err != nil || info.IsDir() {
		return "", ""
	}
	tag := actor.AvatarTag
	if tag == "" {
		// 索引里没记标识（如头像文件由外部直接放入）时按文件 mtime 兜底。
		tag = a.posterTag(path)
	}
	return path, tag
}

// entityPosterPath 返回某实体（Genre/Tag/Studio/Person）的代表性海报路径（带短缓存）。
//
// 缓存走进程内而不是 Redis：实体网格一页就是上百个实体，一个实体一次 Redis GET
// 意味着一个请求上百次网络往返。结果只依赖库内容，本进程缓存即可。
func (a *App) entityPosterPath(kind, name string) string {
	key := "ep:" + kind + ":" + name
	if raw, ok := a.imgMeta.Get(key); ok {
		return string(raw)
	}
	p, err := a.db.EntityPoster(kind, name, 0, "")
	if err != nil {
		p = ""
	}
	a.imgMeta.Set(key, []byte(p), 5*time.Minute)
	return p
}

// entityKind 解析 “genre:<base64url>” 这类虚拟实体 id 为规范实体类型与名称。
// 名称 base64url 编码是为了放进 URL 路径时不含 / ? # 等破坏路径的字符。
func entityKind(rawID string) (kind, name string, ok bool) {
	index := strings.IndexByte(rawID, ':')
	if index <= 0 || index == len(rawID)-1 {
		return "", "", false
	}
	switch strings.ToLower(rawID[:index]) {
	case "genre":
		kind = "Genre"
	case "tag":
		kind = "Tag"
	case "studio":
		kind = "Studio"
	case "person":
		kind = "Person"
	default:
		return "", "", false
	}
	encoded := rawID[index+1:]
	if decoded, err := base64.RawURLEncoding.DecodeString(encoded); err == nil {
		return kind, string(decoded), true
	}
	// 兼容旧明文 id（如 genre:Drama）。
	return kind, encoded, true
}

// 合集媒体库（CollectionType=boxsets）在 Views 中使用的固定 Id。
const boxsetViewID = "boxsets"

// 媒体库对外 id = libraryIDBase + 内部库 id。
// 影片 id 是自增小整数，两者相加后永不冲突（对齐 Emby 全局唯一 item id），
// 这样 /Items/{库id}/Images/Primary 能稳定取到库封面而不是撞上同名影片。
const libraryIDBase int64 = 1_000_000_000_000

func externalLibraryID(id int64) string { return strconv.FormatInt(libraryIDBase+id, 10) }

// Redis may survive a restart: isolate cached DTOs that predate runtime validation.
const movieDTOCacheRevision = "source-runtime-v2"

// parseLibraryExternal 判断一个数值 id 是否落在媒体库外部 id 区间；命中返回内部库 id。
// 区间外的数值视为普通影片/旧内部库 id（兼容旧客户端把库 id 直接当 ParentId）。
func parseLibraryExternal(num int64) (int64, bool) {
	if num >= libraryIDBase {
		return num - libraryIDBase, true
	}
	return num, false
}

// boxsetID / parseBoxsetID：单个合集的复合 Id（boxset:<base64(name)>）。
func boxsetID(name string) string {
	return "boxset:" + base64.RawURLEncoding.EncodeToString([]byte(name))
}
func parseBoxsetID(raw string) (string, bool) {
	const prefix = "boxset:"
	if !strings.HasPrefix(raw, prefix) || len(raw) == len(prefix) {
		return "", false
	}
	encoded := raw[len(prefix):]
	if name, err := base64.RawURLEncoding.DecodeString(encoded); err == nil {
		return string(name), true
	}
	return encoded, true // 兼容旧明文 id
}

// parseParentScope 在请求边界解析 ParentId，最后一项标记范围是否有效。
// collection：""=不限；"*"=任意合集成员（合集媒体库上下文）；其它=具体合集名。
func parseParentScope(parent string) (int64, string, bool) {
	parent = strings.TrimSpace(parent)
	if parent == "" || parent == "0" {
		return 0, "", true
	}
	if id, err := strconv.ParseInt(parent, 10, 64); err == nil {
		internal, _ := parseLibraryExternal(id)
		return internal, "", internal > 0
	}
	if parent == boxsetViewID {
		return 0, "*", true
	}
	if name, ok := parseBoxsetID(parent); ok && name != "" {
		return 0, name, true
	}
	return 0, "", false
}

// artRatio 依图像文件基础名估算主视觉纵横比：宽图(16:9) vs 海报(2:3)。
// 没有真实解码尺寸时用这个近似值，客户端据此决定卡片比例。
func artRatio(path string) float64 {
	base := strings.ToLower(filepath.Base(path))
	if strings.Contains(base, "fanart") || strings.Contains(base, "backdrop") || strings.Contains(base, "landscape") {
		return 16.0 / 9.0
	}
	return 2.0 / 3.0
}

// posterTag 用海报文件 mtime 生成稳定缓存标签，文件被替换后 tag 变化触发客户端刷新。
// 结果做进程内短缓存，避免列表/图片请求对（可能较慢的）媒体盘反复 stat。
func (a *App) posterTag(path string) string {
	now := time.Now()
	a.tagMu.Lock()
	if a.tags == nil {
		a.tags = make(map[string]tagEntry)
	}
	if e, ok := a.tags[path]; ok {
		ttl := 5 * time.Minute
		if e.neg {
			ttl = 30 * time.Second
		}
		if now.Sub(e.ts) < ttl {
			a.tagMu.Unlock()
			return e.tag
		}
	}
	a.tagMu.Unlock()
	info, err := os.Stat(path)
	if err != nil {
		a.tagMu.Lock()
		a.pruneTagsLocked(now)
		a.tags[path] = tagEntry{tag: "0", ts: now, neg: true}
		a.tagMu.Unlock()
		return "0"
	}
	tag := strconv.FormatInt(info.ModTime().UnixNano(), 36)
	a.tagMu.Lock()
	a.pruneTagsLocked(now)
	a.tags[path] = tagEntry{tag: tag, ts: now}
	a.tagMu.Unlock()
	return tag
}

// tagCacheLimit 是 tag 缓存条目数的上限（见 pruneTagsLocked）。
const tagCacheLimit = 8192

// tagCacheSlack 是超过上限后仍允许继续插入的余量：清理是 O(len) 的整表扫描，
// 若每次插入都扫一遍，饱和后一页 200 条（最多 ~600 次插入）就是几十万次 map
// 迭代。留 1/4 余量后，每 2048 次插入才扫一次 8192 条 ≈ 每次插入 4 次 map 操作。
const tagCacheSlack = tagCacheLimit / 4

// pruneTagsLocked 把 tag 缓存压回 tagCacheLimit 以内，调用方须持 a.tagMu。
//
// 为什么需要（§2.3 #2）：tags 只在 invalidateImageTag 时删除，而路径来自库内
// 影片行；库被删除/影片被移除后旧路径的条目会永久驻留 —— 长时间运行 + 反复
// 重建库的实例上这是无界增长（每条 ~100B，十万级路径就是十几 MB）。
//
// 语义可以安全删除：条目只缓存"该路径文件的 mtime 派生标签"，删掉之后下次访问
// 会重新 stat 得到同一个 tag（文件没变 → 同一个 tag；变了 → 本来就该变）。
// 因此这里只做容量兜底，不做 LRU 记账：先清过期条目（5 分钟/负缓存 30 秒），
// 仍然超限时按 map 迭代顺序丢弃 —— 顺序不重要，代价只是将来一次多余的 stat。
//
// 触发条件是 tagCacheLimit+tagCacheSlack（摊销，见 tagCacheSlack 的说明），
// 清理后压回 tagCacheLimit。命中路径完全不参与，仍是单次 map 查找。
func (a *App) pruneTagsLocked(now time.Time) {
	if len(a.tags) < tagCacheLimit+tagCacheSlack {
		return
	}
	for p, e := range a.tags {
		ttl := 5 * time.Minute
		if e.neg {
			ttl = 30 * time.Second
		}
		if now.Sub(e.ts) >= ttl {
			delete(a.tags, p)
		}
	}
	if over := len(a.tags) - tagCacheLimit; over > 0 {
		for p := range a.tags {
			if over <= 0 {
				break
			}
			delete(a.tags, p)
			over--
		}
	}
}

// imageTagsFor 一次解析一条影片所需的三个图片标签（Primary/Thumb/Backdrop）。
//
// 为什么不再逐条调 posterTag（P2-2）：每条 item 要取 3 个 tag，旧实现是 3 次
// posterTag —— 每次各自 time.Now() + tagMu 加锁/解锁，实测 200 条一页要 600 次
// 加锁 + 600 次取时钟，共约 58µs（BenchmarkPosterTagHitPerPage），占整页 0.5ms
// 预算的 11%。这里合并成"一次取时钟 + 一次加锁读 + 一次加锁写"，且用定长数组
// 记账，零额外分配。
//
// 语义与 posterTag 完全一致（同一份 tags map、同样的 5 分钟/30 秒 TTL、
// stat 失败记 "0" 并写负缓存、stat 在锁外做），只是把三次合成一次；
// posterTag 保留给只取单张图的位置（图片代理、详情页等）。
func (a *App) imageTagsFor(poster, landscape, backdrop string) (primary, thumb, backdropTag string) {
	paths := [3]string{poster, landscape, backdrop}
	var tags [3]string
	var miss [3]bool
	now := time.Now()
	a.tagMu.Lock()
	if a.tags == nil {
		a.tags = make(map[string]tagEntry)
	}
	for i, p := range paths {
		if p == "" {
			continue
		}
		if e, ok := a.tags[p]; ok {
			ttl := 5 * time.Minute
			if e.neg {
				ttl = 30 * time.Second
			}
			if now.Sub(e.ts) < ttl {
				tags[i] = e.tag
				continue
			}
		}
		miss[i] = true
	}
	a.tagMu.Unlock()

	statAny := false
	for i := range miss {
		if !miss[i] {
			continue
		}
		statAny = true
		info, err := os.Stat(paths[i])
		if err != nil {
			tags[i] = "0"
			continue
		}
		tags[i] = strconv.FormatInt(info.ModTime().UnixNano(), 36)
	}
	if statAny {
		a.tagMu.Lock()
		a.pruneTagsLocked(now)
		for i := range miss {
			if !miss[i] {
				continue
			}
			a.tags[paths[i]] = tagEntry{tag: tags[i], ts: now, neg: tags[i] == "0"}
		}
		a.tagMu.Unlock()
	}

	primary, thumb, backdropTag = tags[0], tags[1], tags[2]
	if thumb == "" {
		// 无宽图时 Thumb 回退主海报，保证给客户端的 Thumb 标记总是可取图。
		thumb = primary
	}
	return primary, thumb, backdropTag
}

// invalidateImageTag 立即失效指定图片路径的 tag 缓存。
//
// posterTag 是 5 分钟进程内缓存，且 cache.Clear() 只清 Redis、清不到它——
// 覆盖同名图片（上传海报、写入演员头像）后若不显式失效，
// 客户端会拿着旧的 ImageTag 继续显示旧图，最长 5 分钟。
func (a *App) invalidateImageTag(paths ...string) {
	a.tagMu.Lock()
	defer a.tagMu.Unlock()
	for _, path := range paths {
		delete(a.tags, path)
	}
}

// invalidateNFOStreams invalidates both the stream entries and their tags.
// Walk the cache once for a batch. A tag contains no '|', but the path can.
func (a *App) invalidateNFOStreams(nfoPaths ...string) {
	if len(nfoPaths) == 0 {
		return
	}
	paths := make(map[string]struct{}, len(nfoPaths))
	for _, path := range nfoPaths {
		paths[path] = struct{}{}
	}
	a.nfoMu.Lock()
	for key := range a.nfos {
		path := key[:strings.LastIndexByte(key, '|')]
		if _, ok := paths[path]; ok {
			delete(a.nfos, key)
		}
	}
	a.nfoMu.Unlock()
	a.invalidateImageTag(nfoPaths...)
}

// libraryCoverFileName 管理端上传的库封面文件名（固定名，上传时统一转 webp）。
// 刻意不复用 poster/cover 这些常见名——那些是用户自己往库根目录放的图，
// 上传件用独立文件名才能让「上传优先、移除后回退自动封面」有确定行为。
const libraryCoverFileName = "library-cover.webp"

// cachedBody 读进程内列表/详情缓存：Memory 后端支持零拷贝视图
// （cache.Viewer），Redis 等后端退回带复制的 Get。
//
// 返回值只能立刻写进响应或转成 string，不得改写、append 或继续持有——见
// cache.Memory.View 的三条契约。这省掉的是每次命中 600KB 的整值克隆：
// BenchmarkGetHit600K 是 614,400 B/op、BenchmarkViewHit600K 是 0 B/op。
func (a *App) cachedBody(key string) ([]byte, bool) {
	if v, ok := a.cache.(cache.Viewer); ok {
		return v.View(key)
	}
	return a.cache.Get(key)
}

// libraryCoverPath 返回媒体库封面路径，优先级：
// 管理端上传 → 库根目录自带的 poster/folder/cover/default 图片（webp/jpg/jpeg/png 均可）
// → 已生效的自动拼贴封面（Emby 的媒体库封面形态，960×540）
// → 库内最近入库影片的代表图（宽图优先）。
// 解析要多次 stat 媒体盘并可能回查库，正负结果都按封面版本缓存。
// 生效记录的 SourceHash 进缓存键：换封面后自然换键，不用遍历删旧键。
func (a *App) libraryCoverPath(l store.Library) string {
	applied := a.appliedLibraryCovers()[l.ID]
	key := "libcover:v2:" + a.db.LibraryCoverVersion() + ":" + strconv.FormatInt(l.ID, 10) + ":" + applied.SourceHash
	if b, ok := a.cachedBody(key); ok {
		return string(b)
	}
	path, _ := a.resolveLibraryCover(l, applied)
	a.cache.Set(key, []byte(path), 5*time.Minute)
	return path
}

func (a *App) resolveLibraryCover(l store.Library, applied store.LibraryCover) (string, string) {
	for _, root := range l.Roots() {
		if path := uploadedLibraryCover(root); path != "" {
			return path, "upload"
		}
		if path := imageutil.FindPoster(root); path != "" {
			return path, "directory"
		}
	}
	if path := appliedLibraryCoverFile(applied); path != "" {
		return path, "collage"
	}
	if path, _ := a.db.RepresentativeArt(l.ID); path != "" {
		return path, "representative"
	}
	return "", "none"
}

// uploadedLibraryCover 返回管理端上传的库封面路径，没有则空串。
func uploadedLibraryCover(libraryPath string) string {
	path := filepath.Join(libraryPath, libraryCoverFileName)
	if info, err := os.Stat(path); err == nil && !info.IsDir() {
		return path
	}
	return ""
}

// libraryCoverPathByID 按库内部 id 解析封面；库不存在返回空串。
func (a *App) libraryCoverPathByID(libraryID int64) string {
	l, err := a.db.Library(libraryID)
	if err != nil {
		return ""
	}
	return a.libraryCoverPath(l)
}

// coverRatio 优先返回图片真实宽高比（webp/jpg/png 均可读），失败再按文件名猜测。
func coverRatio(path string) float64 {
	if ratio := imageutil.AspectRatio(path); ratio > 0 {
		return ratio
	}
	return artRatio(path)
}

// cachedCoverRatio 与 coverRatio 相同，但结果按「路径 + 文件 tag」缓存。
// 真实比例要读图片头解码，而 Views 每次请求都会问一遍每个库的封面比例；
// tag 进 key 保证图片被替换后比例会重新算。
func (a *App) cachedCoverRatio(path string) float64 {
	if path == "" {
		return 0
	}
	key := "ar:" + path + ":" + a.posterTag(path)
	if raw, ok := a.imgMeta.Get(key); ok {
		if ratio, err := strconv.ParseFloat(string(raw), 64); err == nil {
			return ratio
		}
	}
	ratio := coverRatio(path)
	a.imgMeta.Set(key, []byte(strconv.FormatFloat(ratio, 'f', 6, 64)), 30*time.Minute)
	return ratio
}

// cachedUnplayed 未播数量（Views 每次都统计，按库 + 全局版本号缓存）。
// 版本号一变（扫描/刮削/标记已看）自动失效，TTL 再兜一层。
func (a *App) cachedUnplayed(c *gin.Context, libraryID int64) int {
	userID := a.currentUserID(c)
	key := "unplayed:" + a.db.Version("g:version") + ":" + strconv.FormatInt(userID, 10) + ":" + strconv.FormatInt(libraryID, 10)
	if raw, ok := a.imgMeta.Get(key); ok {
		if count, err := strconv.Atoi(string(raw)); err == nil {
			return count
		}
	}
	count, err := a.db.UnplayedInLibraryUser(userID, libraryID)
	if err != nil {
		return 0
	}
	a.imgMeta.Set(key, []byte(strconv.Itoa(count)), 30*time.Second)
	return count
}

// 合集最低影片数（设置键 collection.min_movies）：
// NFO <set> 指向的影片少于这个数量时不算合集——只有一部影片的「合集」
// 在客户端里只是一个多余的文件夹。默认 2。
const (
	settingCollectionMinMovies = "collection.min_movies"
	defaultCollectionMinMovies = 2
)

// collectionMinMovies 读取合集最低影片数；设置缺失或写坏了用默认值。
func (a *App) collectionMinMovies() int {
	values, err := a.db.Settings()
	if err != nil {
		return defaultCollectionMinMovies
	}
	minMovies := settingInt(values, settingCollectionMinMovies, defaultCollectionMinMovies)
	if minMovies < 1 {
		return defaultCollectionMinMovies
	}
	return minMovies
}

// cachedCollections 合集名清单（Views 与合集列表共用，按全局版本号缓存）。
func (a *App) cachedCollections() []string {
	minMovies := a.collectionMinMovies()
	key := "collections:" + a.db.Version("g:version") + ":" + strconv.Itoa(minMovies)
	if raw, ok := a.imgMeta.Get(key); ok {
		var names []string
		if json.Unmarshal(raw, &names) == nil {
			return names
		}
	}
	names, err := a.db.Collections(minMovies)
	if err != nil {
		return nil
	}
	if raw, err := json.Marshal(names); err == nil {
		a.imgMeta.Set(key, raw, 30*time.Second)
	}
	return names
}

func zeroUserData() gin.H {
	return gin.H{"PlaybackPositionTicks": 0, "PlayCount": 0, "IsFavorite": false, "Played": false}
}

// collectionFolderDTO 把内部媒体库渲染为 Emby 的 CollectionFolder（电影库）BaseItemDto。
// Id 用外部命名空间（libraryIDBase+内部id），与影片 id 全局不冲突。
func (a *App) collectionFolderDTO(c *gin.Context, l store.Library) gin.H {
	unplayed := a.cachedUnplayed(c, l.ID)
	item := gin.H{
		"Id":                   externalLibraryID(l.ID),
		"Name":                 l.Name,
		"Type":                 "CollectionFolder",
		"CollectionType":       "movies",
		"ServerId":             a.serverID,
		"DisplayPreferencesId": strconv.FormatInt(l.ID, 10),
		"IsFolder":             true,
		"BackdropImageTags":    []string{},
		"UserData": gin.H{
			"UnplayedItemCount": unplayed, "PlaybackPositionTicks": 0,
			"IsFavorite": false, "Played": false,
		},
	}
	if cover := a.libraryCoverPath(l); cover != "" {
		item["ImageTags"] = gin.H{"Primary": a.posterTag(cover)}
		item["PrimaryImageAspectRatio"] = a.cachedCoverRatio(cover)
	}
	return item
}

// boxsetFolderDTO 返回「合集」媒体库文件夹项（Views / 详情共用）。
func (a *App) boxsetFolderDTO(collections map[string]store.CollectionStat) gin.H {
	item := gin.H{
		"Id": boxsetViewID, "Name": "合集", "Type": "CollectionFolder",
		"CollectionType": "boxsets", "ServerId": a.serverID,
		"DisplayPreferencesId": boxsetViewID, "IsFolder": true,
		"BackdropImageTags": []string{},
		"UserData":          gin.H{"UnplayedItemCount": len(collections), "PlaybackPositionTicks": 0, "IsFavorite": false, "Played": false},
	}
	names := slices.Sorted(maps.Keys(collections))
	if poster := a.firstCollectionCover(names); poster != "" {
		item["ImageTags"] = gin.H{"Primary": a.posterTag(poster)}
		item["PrimaryImageAspectRatio"] = a.cachedCoverRatio(poster)
		return item
	}
	for _, name := range names {
		if poster := collections[name].Poster; poster != "" {
			item["ImageTags"] = gin.H{"Primary": a.posterTag(poster)}
			item["PrimaryImageAspectRatio"] = artRatio(poster)
			break
		}
	}
	return item
}

// boxsetItemFrom 用已取回的聚合信息渲染 BoxSet DTO（列表页批量取数时复用）。
func (a *App) boxsetItemFrom(name string, stat store.CollectionStat) gin.H {
	item := gin.H{
		"Id": boxsetID(name), "Name": name, "Type": "BoxSet", "IsFolder": true,
		"ServerId": a.serverID, "ChildCount": stat.Count,
		"BackdropImageTags": []string{},
		"UserData":          zeroUserData(),
	}
	// 已生效的拼贴封面优先于代表海报：拼贴是 16:9，比例必须读真实尺寸，
	// artRatio 会按文件名猜成 2:3，客户端会把它当竖版海报排。
	if cover, ok := a.appliedCover(name); ok {
		item["ImageTags"] = gin.H{"Primary": a.posterTag(cover)}
		item["PrimaryImageAspectRatio"] = a.cachedCoverRatio(cover)
	} else if stat.Poster != "" {
		item["ImageTags"] = gin.H{"Primary": a.posterTag(stat.Poster)}
		item["PrimaryImageAspectRatio"] = artRatio(stat.Poster)
	}
	if len(stat.Genres) > 0 {
		sort.Strings(stat.Genres)
		item["Genres"] = stat.Genres
		item["GenreItems"] = nameObjects("Genre", stat.Genres)
	}
	return item
}

func (a *App) counts(c *gin.Context) {
	if !a.validQueryUser(c) {
		return
	}
	libs, _, ok := a.viewerLibraries(c)
	if !ok {
		itemDataUnavailable(c)
		return
	}
	_, total, err := a.db.SearchFilteredVisible(a.currentUserID(c), 0, libs, "", "", "", false, "title", false, 1, 0)
	if err != nil {
		itemDataUnavailable(c)
		return
	}
	collections, ok := a.collectionStats(c, 0)
	if !ok {
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"MovieCount": total, "SeriesCount": 0, "EpisodeCount": 0, "GameCount": 0,
		"ArtistCount": 0, "ProgramCount": 0, "GameSystemCount": 0, "TrailerCount": 0,
		"SongCount": 0, "AlbumCount": 0, "MusicVideoCount": 0, "BoxSetCount": len(collections),
		"BookCount": 0, "ItemCount": total + len(collections),
	})
}

// genres 处理 GET /Genres（库内流派实体列表，可按媒体库/合集范围过滤）。
func (a *App) genres(c *gin.Context) {
	if !a.validQueryUser(c) {
		return
	}
	libraryID, collection, ok := parseParentScope(c.Query("ParentId"))
	if !ok {
		a.emptyItems(c)
		return
	}
	a.entityBrowse(c, "Genre", libraryID, collection)
}

// tags / studios / persons 复用实体聚合：文档这三个端点与 /Genres 同源，
// 只是实体类型不同（Tag/Studio/Person），返回 QueryResult_BaseItemDto。
func (a *App) tagList(c *gin.Context)    { a.entityEndpoint(c, "Tag") }
func (a *App) studioList(c *gin.Context) { a.entityEndpoint(c, "Studio") }
func (a *App) personList(c *gin.Context) { a.entityEndpoint(c, "Person") }

func (a *App) entityEndpoint(c *gin.Context, kind string) {
	if !a.validQueryUser(c) {
		return
	}
	libraryID, collection, ok := parseParentScope(c.Query("ParentId"))
	if !ok {
		a.emptyItems(c)
		return
	}
	a.entityBrowse(c, kind, libraryID, collection)
}

// genreByName 返回单个流派（文档 GET /Genres/{Name} → BaseItemDto）。
// 不存在时 404，与真实 Emby 一致。
func (a *App) genreByName(c *gin.Context) {
	if !a.validQueryUser(c) {
		return
	}
	name := strings.TrimSpace(c.Param("name"))
	libraryID, collection, ok := parseParentScope(c.Query("ParentId"))
	if !ok || name == "" {
		apiError(c, http.StatusNotFound, "not found")
		return
	}
	visible, _, viewerOK := a.viewerLibraries(c)
	if !viewerOK {
		itemDataUnavailable(c)
		return
	}
	names, err := a.db.EntityNamesVisible("Genre", libraryID, visible, collection)
	if err != nil {
		itemDataUnavailable(c)
		return
	}
	for _, candidate := range names {
		if !strings.EqualFold(candidate, name) {
			continue
		}
		item := gin.H{
			"Id": entityId("Genre", candidate), "Name": candidate, "Type": "Genre",
			"IsFolder": false, "ServerId": a.serverID,
		}
		poster, err := a.db.EntityPosterVisible("Genre", candidate, libraryID, visible, collection)
		if err != nil {
			itemDataUnavailable(c)
			return
		}
		if poster != "" {
			item["ImageTags"] = gin.H{"Primary": a.posterTag(poster)}
		}
		respondItemJSON(c, item)
		return
	}
	apiError(c, http.StatusNotFound, "not found")
}

// mediaFolders 对应文档 GET /Library/MediaFolders（QueryResult_BaseItemDto）。
// 与 /Users/{uid}/Views 同一份库列表，只是不含「合集」虚拟视图。
func (a *App) mediaFolders(c *gin.Context) {
	if !a.validQueryUser(c) {
		return
	}
	visible, admin, ok := a.viewerLibraries(c)
	if !ok {
		itemDataUnavailable(c)
		return
	}
	libs, err := a.db.Libraries()
	if err != nil {
		itemDataUnavailable(c)
		return
	}
	granted := map[int64]bool{}
	for _, id := range visible {
		granted[id] = true
	}
	out := make([]gin.H, 0, len(libs))
	for _, l := range libs {
		if !admin && !granted[l.ID] {
			continue
		}
		out = append(out, a.collectionFolderDTO(c, l))
	}
	respondItemJSON(c, gin.H{"Items": out, "TotalRecordCount": len(out), "StartIndex": 0})
}

// rootItem 对应文档 GET /Users/{UserId}/Items/Root（BaseItemDto，单个根条目）。
// Id 固定 "0"：客户端拿到后会用 ParentId=0 请求子项，而 parseParentScope
// 把 ""/"0" 视为不限范围，正好等价于「根之下全部媒体库」。
func (a *App) rootItem(c *gin.Context) {
	if !a.validUser(c) {
		return
	}
	respondItemJSON(c, gin.H{
		"Id": "0", "Name": a.serverName, "Type": "AggregateFolder",
		"ServerId": a.serverID, "IsFolder": true,
		"BackdropImageTags": []string{},
	})
}

// ancestors 对应文档 GET /Items/{Id}/Ancestors（BaseItemDto[]，由近及远）。
// 影片的祖先链最多两级：所属合集（若有）→ 所属媒体库。
func (a *App) ancestors(c *gin.Context) {
	if !a.validQueryUser(c) {
		return
	}
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		apiError(c, http.StatusNotFound, "not found")
		return
	}
	m, err := a.db.Movie(id)
	if err != nil || !m.IsVisible() || !a.canViewMovie(c, m) {
		apiError(c, http.StatusNotFound, "not found")
		return
	}
	out := make([]gin.H, 0, 2)
	if m.Collection != "" {
		if stats, ok := a.collectionStats(c, 0); ok {
			if stat, found := stats[m.Collection]; found {
				out = append(out, a.boxsetItemFrom(m.Collection, stat))
			}
		}
	}
	libs, err := a.db.Libraries()
	if err != nil {
		itemDataUnavailable(c)
		return
	}
	for _, l := range libs {
		if l.ID == m.LibraryID {
			out = append(out, a.collectionFolderDTO(c, l))
			break
		}
	}
	respondItemJSON(c, out)
}

func (a *App) resume(c *gin.Context) {
	if !a.validUser(c) {
		return
	}
	libraryID, collection, valid := parseParentScope(c.Query("ParentId"))
	if !valid {
		a.emptyItems(c)
		return
	}
	start, _ := strconv.Atoi(c.DefaultQuery("StartIndex", "0"))
	limit, _ := strconv.Atoi(c.DefaultQuery("Limit", "30"))
	if start < 0 {
		start = 0
	}
	if limit < 1 || limit > 1000 {
		limit = 30
	}
	libs, _, ok := a.viewerLibraries(c)
	if !ok {
		itemDataUnavailable(c)
		return
	}
	movies, total, err := a.db.ResumedVisible(a.currentUserID(c), libraryID, libs, collection, limit, start)
	if err != nil {
		itemDataUnavailable(c)
		return
	}
	a.respondItems(c, movies, total, start, "")
}

// nextUp 无剧集库，恒为空结果（Emby 客户端主屏会调用）。
func (a *App) nextUp(c *gin.Context) {
	if !a.validQueryUser(c) {
		return
	}
	a.emptyItems(c)
}

// similar 返回与当前影片共享 流派/标签/制片商 的近似影片。
func (a *App) similar(c *gin.Context) {
	if !a.validQueryUser(c) {
		return
	}
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		apiError(c, http.StatusNotFound, "not found")
		return
	}
	// The source movie participates in the result: bind its read, not just the
	// later candidate query/cache write, to the captured version namespace.
	version := a.db.Version("g:version")
	src, err := a.db.Movie(id)
	if err != nil {
		if store.NotFound(err) {
			apiError(c, http.StatusNotFound, "not found")
		} else {
			itemDataUnavailable(c)
		}
		return
	}
	// One immutable authorization snapshot drives source, cache and candidates.
	visible, admin, ok := a.viewerLibraries(c)
	if !ok {
		itemDataUnavailable(c)
		return
	}
	canView := func(libraryID int64) bool {
		if admin {
			return true
		}
		return slices.Contains(visible, libraryID)
	}
	if !src.IsVisible() || !canView(src.LibraryID) {
		apiError(c, http.StatusNotFound, "not found")
		return
	}
	limit, _ := strconv.Atoi(c.DefaultQuery("Limit", "12"))
	if limit < 1 || limit > 50 {
		limit = 12
	}
	// 相似度结果按 (版本,账户,授权,影片,limit) 短缓存：候选过滤依赖当前账户的
	// 媒体库授权，不能跨账户复用。
	grantKey := libraryScopeCacheKey(visible, admin)
	fields := requestedFields(c)
	simKey := "similar:" + movieDTOCacheRevision + ":" + version + ":" + strconv.FormatInt(a.currentUserID(c), 10) + ":" + grantKey + ":" + strconv.FormatInt(id, 10) + ":" + strconv.Itoa(limit) + ":" + fields.key()
	if !fields.sourceBound() {
		if b, ok := a.cachedBody(simKey); ok {
			respondMediaJSON(c, b)
			return
		}
	}
	// 候选与特征重合度打分都在 SQL 的倒排表上完成（类型/标签/厂商/导演/演员/系列），
	// 这里再按可解释的层级与影片级信号重排，见 similarTier。
	candidates, err := a.db.SimilarCandidates(src, similarPoolSize(limit))
	if err != nil {
		itemDataUnavailable(c)
		return
	}
	candidateIDs := make([]int64, 0, len(candidates))
	for _, item := range candidates {
		candidateIDs = append(candidateIDs, item.ID)
	}
	movies, err := a.db.MoviesByIDs(candidateIDs)
	if err != nil {
		itemDataUnavailable(c)
		return
	}
	srcActors, err := a.db.Actors(src.ID)
	if err != nil {
		itemDataUnavailable(c)
		return
	}
	srcActorSet := make(map[string]bool, len(srcActors))
	for _, actor := range srcActors {
		srcActorSet[strings.ToLower(actor.Name)] = true
	}
	candidateActors, err := a.db.ActorsFor(candidateIDs)
	if err != nil {
		itemDataUnavailable(c)
		return
	}

	type scored struct {
		movie    store.Movie
		tier     int
		actors   int
		score    int
		yearDiff int
		prefix   bool
	}
	results := make([]scored, 0, len(candidates))
	for _, item := range candidates {
		movie, ok := movies[item.ID]
		if !ok {
			continue
		}
		// 可见性：未授权媒体库的候选不能出现在相似列表里（缓存键已按账户隔离）。
		if !movie.IsVisible() || !canView(movie.LibraryID) {
			continue
		}
		shared := sharedActorCount(srcActorSet, candidateActors[movie.ID])
		tier, ok := similarTier(src, movie, item.SeriesMatch, shared, item.Score)
		if !ok {
			continue
		}
		yearDiff := 0
		if src.Year > 0 && movie.Year > 0 {
			yearDiff = src.Year - movie.Year
			if yearDiff < 0 {
				yearDiff = -yearDiff
			}
		}
		results = append(results, scored{
			movie: movie, tier: tier, actors: shared, score: item.Score,
			yearDiff: yearDiff, prefix: sameNumberSeries(src, movie),
		})
	}
	sort.Slice(results, func(i, j int) bool {
		if results[i].tier != results[j].tier {
			return results[i].tier < results[j].tier
		}
		if results[i].actors != results[j].actors {
			return results[i].actors > results[j].actors
		}
		if results[i].score != results[j].score {
			return results[i].score > results[j].score
		}
		if results[i].yearDiff != results[j].yearDiff {
			return results[i].yearDiff < results[j].yearDiff
		}
		if results[i].prefix != results[j].prefix {
			return results[i].prefix
		}
		return results[i].movie.Title < results[j].movie.Title
	})
	if len(results) > limit {
		results = results[:limit]
	}
	ids := make([]int64, 0, len(results))
	for _, r := range results {
		ids = append(ids, r.movie.ID)
	}
	dataMap, actorMap, ok := a.itemAssociations(c, ids)
	if !ok {
		return
	}
	out := make([]gin.H, 0, len(results))
	cacheable := !fields.sourceBound()
	for _, r := range results {
		item, bound := a.embyItemActors(r.movie, dataMap[r.movie.ID], actorMap[r.movie.ID], true)
		cacheable = cacheable && !bound
		// Shared cache entries must not contain the requesting session's token.
		a.applyItemFields(item, r.movie, fields, nil)
		out = append(out, item)
	}
	body, _ := json.Marshal(gin.H{"Items": out, "TotalRecordCount": len(out), "StartIndex": 0})
	if cacheable {
		a.cachePut(simKey, body, 20*time.Second)
	}
	respondMediaJSON(c, body)
}

// similarPoolSize 候选池大小：最终只要 limit 条，但年份/番号前缀这类加分只在候选内部
// 排序，取松一点避免它们把本该入选的片子挤出池子。
func similarPoolSize(limit int) int {
	pool := min(max(limit*6, 60), 400)
	return pool
}

// similarFeatureThreshold 仅靠类型/标签/厂商/导演特征入选的最低分。
// 类型权重 10，因此到达该阈值通常意味着至少一个非高频特征重合；
// 分级（官方分级）这类全库恒定字段不再参与打分。
const similarFeatureThreshold = 10

// similarTier 把候选分为可解释的相关层级（数字越小越相关）：
//
//	0 同系列（NFO <set> 优先，退回 <series>）
//	1 同番号前缀（≥3 个字母，如 ZOZO）
//	2 共同演员 ≥2
//	3 共同演员 1 且同厂牌/片商/工作室
//	4 共同演员 1
//	5 仅类型/标签等特征重合（分数 ≥ similarFeatureThreshold）
//
// 全部不满足则丢弃。分级优先于分数：系列/番号系列是影片级归属，比演员、类型更可靠。
func similarTier(src, cand store.Movie, seriesMatch bool, sharedActors, featureScore int) (int, bool) {
	switch {
	case seriesMatch || sameSeries(src, cand):
		return 0, true
	case sameNumberSeries(src, cand):
		return 1, true
	case sharedActors >= 2:
		return 2, true
	case sharedActors == 1 && sameBrand(src, cand):
		return 3, true
	case sharedActors == 1:
		return 4, true
	case featureScore >= similarFeatureThreshold:
		return 5, true
	}
	return 0, false
}

// sameSeries 判断两部影片是否同系列：NFO <set>（Collection）优先，退回 <series>。
// 作为特征打分之外的兜底，覆盖历史库中特征尚未重建的情形。
func sameSeries(x, y store.Movie) bool {
	name := strings.TrimSpace(x.Collection)
	if name == "" {
		name = strings.TrimSpace(x.Series)
	}
	if name == "" {
		return false
	}
	return name == strings.TrimSpace(y.Collection) || name == strings.TrimSpace(y.Series)
}

// sharedActorCount 统计候选与来源影片的共同演员数（姓名大小写不敏感）。
func sharedActorCount(src map[string]bool, cand []store.ActorRef) int {
	count := 0
	for _, actor := range cand {
		if src[strings.ToLower(actor.Name)] {
			count++
		}
	}
	return count
}

// sameBrand 判断两部影片是否同一厂牌/片商/工作室（只用于演员重合后的细分）。
func sameBrand(x, y store.Movie) bool {
	if x.Maker != "" && x.Maker == y.Maker {
		return true
	}
	if x.Label != "" && x.Label == y.Label {
		return true
	}
	for _, studio := range x.Studios {
		if studio == "" {
			continue
		}
		if slices.Contains(y.Studios, studio) {
			return true
		}
	}
	return false
}

// sameNumberSeries 判断番号是否同一系列：前缀至少 3 个字母（ZOZO-226/ZOZO-225）。
// 单字母或双字母前缀过于宽泛，不作为系列信号。
func sameNumberSeries(x, y store.Movie) bool {
	prefix := numberPrefix(x.Number)
	return len(prefix) >= 3 && prefix == numberPrefix(y.Number)
}

// numberPrefix 取番号开头的字母前缀（AFB-018 → ABF）；不足 2 个字母时返回空串
// （T28-036 这类系列名自带数字的番号，单字母前缀太宽泛，不作为信号）。
func numberPrefix(number string) string {
	number = strings.ToUpper(strings.TrimSpace(number))
	end := 0
	for end < len(number) && number[end] >= 'A' && number[end] <= 'Z' {
		end++
	}
	if end < 2 {
		return ""
	}
	return number[:end]
}

func (a *App) views(c *gin.Context) {
	if !a.validUser(c) {
		return
	}
	visible, admin, ok := a.viewerLibraries(c)
	if !ok {
		itemDataUnavailable(c)
		return
	}
	out, ok := a.libraryFolders(c, visible, admin)
	if !ok {
		return
	}
	respondItemJSON(c, gin.H{"Items": out, "TotalRecordCount": len(out)})
}

// libraryFolders 为 Views 和 Folder 查询提供相同的媒体库 DTO 与可见性。
func (a *App) libraryFolders(c *gin.Context, visible []int64, admin bool) ([]gin.H, bool) {
	libs, e := a.db.Libraries()
	if e != nil {
		itemDataUnavailable(c)
		return nil, false
	}
	granted := map[int64]bool{}
	for _, id := range visible {
		granted[id] = true
	}
	out := make([]gin.H, 0, len(libs))
	for _, l := range libs {
		if !admin && !granted[l.ID] {
			continue
		}
		out = append(out, a.collectionFolderDTO(c, l))
	}
	// 有合集（NFO <set>）时追加「合集」媒体库视图（CollectionType=boxsets）。
	collections, ok := a.collectionStats(c, 0)
	if !ok {
		return nil, false
	}
	if len(collections) > 0 {
		out = append(out, a.boxsetFolderDTO(collections))
	}
	return out, true
}

// nameObjects 把字符串名列表映射成 Emby 惯用的 {Name, Id} 实体对象。
// Id 使用 URL 安全的复合 id（kind:<base64(name)>），客户端会原样回传用于实体过滤/图片。
func nameObjects(kind string, names []string) []gin.H {
	out := make([]gin.H, 0, len(names))
	for _, name := range names {
		if name = strings.TrimSpace(name); name == "" {
			continue
		}
		out = append(out, gin.H{"Name": name, "Id": entityId(kind, name)})
	}
	return out
}

// peopleOfActors 组装影片人员：导演（若 NFO 有）+ 演员，Type 与真实 Emby 一致。
// 允许调用方传入批量预取的演员（含头像索引）。
// loaded=false 时 actors 视为未预取，回退单条查询；loaded=true 时即使 actors 为空也不查库。
//
// 有头像时补 PrimaryImageTag：客户端据此请求 Items/{personId}/Images/Primary，
// 缺这个字段它们根本不会去取图（见需求 R3b 契约一项）。
func (a *App) peopleOfActors(m store.Movie, actors []store.ActorRef, loaded bool) []gin.H {
	people := make([]gin.H, 0, 4)
	if name := strings.TrimSpace(m.Director); name != "" {
		people = append(people, gin.H{"Name": name, "Id": entityId("Person", name), "Type": "Director"})
	}
	if !loaded {
		if list, err := a.db.Actors(m.ID); err == nil {
			actors = list
		}
	}
	for _, actor := range actors {
		name := strings.TrimSpace(actor.Name)
		if name == "" {
			continue
		}
		person := gin.H{"Name": name, "Id": entityId("Person", name), "Type": "Actor"}
		if tag := actor.AvatarTag; tag != "" {
			person["PrimaryImageTag"] = tag
		}
		people = append(people, person)
	}
	return people
}

// embyItem 把 DB 影片映射为 BaseItemDto（Movie）。字段名与真实 Emby 对齐，
// 并保证 iPlay 等脆弱客户端必须的 UserData / ImageTags / BackdropImageTags 恒存在。
func (a *App) embyItem(m store.Movie, d store.UserData) gin.H {
	item, _ := a.embyItemActors(m, d, nil, false)
	return item
}

// embyItemActors 与 embyItem 相同，但允许传入批量预取的演员列表避免逐片查库。
// loaded=true 表示 actors 已由调用方批量取回（可为空，不再单条回查）。
func (a *App) embyItemActors(m store.Movie, d store.UserData, actors []store.ActorRef, loaded bool) (gin.H, bool) {
	id := strconv.FormatInt(m.ID, 10)
	v := gin.H{
		"Id": id, "Name": m.DisplayTitle(), "SortName": m.DisplaySortName(),
		"Type": "Movie", "MediaType": "Video", "IsFolder": false,
		"ParentId":  externalLibraryID(m.LibraryID),
		"ServerId":  a.serverID,
		"Container": m.SourceContainer,
		"CanDelete": false, "CanDownload": false, "SupportsSync": false,
		// 条目级 UserData 必须带 ItemId/Key/ServerId（文档 UserItemDataDto）。
		"UserData": a.userDataJSON(m.ID, d),
	}
	if len(m.AdditionalParts) > 0 {
		v["PartCount"] = len(m.AdditionalParts) + 1
	}
	// 保留现有合成合集 ID；本地归属不等同于精确 Ids 查询，也不推断客户端回退行为。
	if m.Collection != "" {
		v["CollectionIds"] = []string{boxsetID(m.Collection)}
	}
	if m.OriginalTitle != "" {
		v["OriginalTitle"] = m.OriginalTitle
	}
	if m.Plot != "" {
		v["Overview"] = m.Plot
	}
	if m.Year > 0 {
		v["ProductionYear"] = m.Year
	}
	if m.Premiere != "" {
		v["PremiereDate"] = normalizeDate(m.Premiere)
	}
	if m.Rating > 0 {
		v["CommunityRating"] = m.Rating
	}
	if m.OfficialRating != "" {
		v["OfficialRating"] = m.OfficialRating
	}
	if len(m.Taglines) > 0 {
		v["Taglines"] = m.Taglines
	}
	if m.ProviderID != "" {
		// Keep the published lowercase key unchanged; expose the official plugin
		// key as well. Old local metatube:provider:id values need normalization.
		ids := gin.H{"metatube": m.ProviderID}
		if strings.HasPrefix(m.ProviderID, "metatube:") {
			if provider, id, ok := scraper.SplitProviderID(m.ProviderID); ok {
				canonical := metatube.FormatProviderID(provider, id)
				if _, _, valid := metatube.ParseProviderID(canonical); valid {
					ids["MetaTube"] = canonical
				}
			}
		} else if _, _, ok := metatube.ParseProviderID(m.ProviderID); ok {
			ids["MetaTube"] = m.ProviderID
		}
		v["ProviderIds"] = ids
	}
	if len(m.Genres) > 0 {
		v["Genres"] = m.Genres
		v["GenreItems"] = nameObjects("Genre", m.Genres)
	}
	tags := mergedMovieTags(m)
	if len(tags) > 0 {
		v["Tags"] = tags
		v["TagItems"] = nameObjects("Tag", tags)
	}
	if len(m.Studios) > 0 {
		v["Studios"] = nameObjects("Studio", m.Studios)
	}
	if people := a.peopleOfActors(m, actors, loaded); len(people) > 0 {
		v["People"] = people
	}

	imageTags := gin.H{}
	backdrops := make([]string, 0, 1+len(m.ExtraBackdrops))
	if m.PosterPath != "" || m.LandscapePath != "" || m.BackdropPath != "" {
		// 三个标签一次解析（一次加锁 + 一次取时钟），见 imageTagsFor 的说明。
		primary, thumb, backdropTag := a.imageTagsFor(m.PosterPath, m.LandscapePath, m.BackdropPath)
		if m.PosterPath != "" {
			imageTags["Primary"] = primary
		}
		if m.LandscapePath != "" || m.PosterPath != "" {
			imageTags["Thumb"] = thumb
		}
		if m.BackdropPath != "" {
			backdrops = append(backdrops, backdropTag)
			imageTags["Backdrop"] = backdropTag
		}
	}
	for _, p := range m.ExtraBackdrops {
		backdrops = append(backdrops, a.posterTag(p))
	}
	if len(backdrops) > 0 {
		imageTags["Backdrop"] = backdrops[0]
	}
	// iPlay Android 对 ImageTags / BackdropImageTags 做无条件解引用：
	// 二者必须恒为对象/数组（内容可空），缺失即列表页 NPE。
	v["ImageTags"] = imageTags
	v["BackdropImageTags"] = backdrops
	runtime := m.RuntimeSeconds
	bound := false
	if runtime > 0 && m.NFOPath != "" {
		entry := a.cachedNFOEntry(m.NFOPath)
		if entry.runtime > 0 {
			runtime = entry.runtime // top-level NFO runtime is independent of the probe
		} else if entry.hasProbeSource() {
			bound = true
			if !entry.matchesSTRM(m.SourcePath) {
				runtime = 0
			}
		}
	}
	setItemRuntime(v, runtime*10000000)
	return v, bound
}

func setItemRuntime(item gin.H, ticks int64) {
	data := item["UserData"].(gin.H)
	data["PlayedPercentage"] = float64(0)
	if ticks <= 0 {
		delete(item, "RunTimeTicks")
		return
	}
	item["RunTimeTicks"] = ticks
	if position := data["PlaybackPositionTicks"].(int64); position > 0 {
		data["PlayedPercentage"] = float64(position) / float64(ticks) * 100
	}
}

// normalizeDate 把 NFO 常见的 "2006-01-02" 规整为 Emby 契约的全时间格式；
// 已是完整时间的原样透传，解析失败的字符串原样返回。
func normalizeDate(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return s
	}
	for _, layout := range []string{"2006-01-02", time.RFC3339} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC().Format("2006-01-02T15:04:05.0000000Z")
		}
	}
	return s
}

func (a *App) rootItems(c *gin.Context) {
	if !a.validQueryUser(c) {
		return
	}
	a.itemsQuery(c)
}

func (a *App) items(c *gin.Context) {
	if !a.validUser(c) {
		return
	}
	a.itemsQuery(c)
}

// publicUsers 登录页探测：本服务单用户，不公开列出。
func (a *App) publicUsers(c *gin.Context) {
	c.JSON(http.StatusOK, []gin.H{})
}

// searchHints 兼容旧客户端 /Search/Hints：实测真机对该端点返回空数组，
// 本服务检索以 /Users/{uid}/Items?SearchTerm= 为准（iPlay/Yamby 走那条）。
func (a *App) searchHints(c *gin.Context) {
	c.JSON(http.StatusOK, []gin.H{})
}

// latest 首页「最新」：真机返回 BaseItemDto 数组。
func (a *App) latest(c *gin.Context) {
	if !a.validUser(c) {
		return
	}
	// ParentId 可能是媒体库外部 id（libraryIDBase+内部 id）或旧内部 id，统一换算。
	libraryID, collection, valid := parseParentScope(c.Query("ParentId"))
	if !valid {
		respondItemJSON(c, []gin.H{})
		return
	}
	limit, _ := strconv.Atoi(c.DefaultQuery("Limit", "20"))
	if limit < 1 || limit > 100 {
		limit = 20
	}
	libs, _, ok := a.viewerLibraries(c)
	if !ok {
		itemDataUnavailable(c)
		return
	}
	if libraryID > 0 && !a.canViewLibrary(c, libraryID) {
		respondItemJSON(c, []gin.H{})
		return
	}
	if strings.TrimSpace(c.Query("ParentId")) == boxsetViewID {
		grouped := false
		if values, present := c.Request.URL.Query()["GroupItems"]; present {
			if len(values) != 1 {
				apiError(c, http.StatusBadRequest, "invalid GroupItems")
				return
			}
			var err error
			grouped, err = strconv.ParseBool(values[0])
			if err != nil {
				apiError(c, http.StatusBadRequest, "invalid GroupItems")
				return
			}
		}
		if grouped {
			stats, err := a.db.CollectionStatsVisible(a.collectionMinMovies(), 0, libs)
			if err != nil {
				itemDataUnavailable(c)
				return
			}
			names := make([]string, 0, len(stats))
			for name := range stats {
				names = append(names, name)
			}
			slices.SortFunc(names, func(x, y string) int {
				if stats[x].LatestMovieID != stats[y].LatestMovieID {
					if stats[x].LatestMovieID > stats[y].LatestMovieID {
						return -1
					}
					return 1
				}
				return strings.Compare(x, y)
			})
			out := make([]gin.H, 0, min(limit, len(names)))
			for _, name := range names[:min(limit, len(names))] {
				out = append(out, a.boxsetItemFrom(name, stats[name]))
			}
			respondItemJSON(c, out)
			return
		}
	}
	movies, err := a.db.LatestVisible(libraryID, libs, collection, limit, 0)
	if err != nil {
		itemDataUnavailable(c)
		return
	}
	dataMap, actorMap, ok := a.itemAssociations(c, movieIDs(movies))
	if !ok {
		return
	}
	// Latest 返回裸数组（实测真实 Emby 不是 {Items:...} 包裹），同样支持 ?Fields=。
	fields := requestedFields(c)
	out := make([]gin.H, 0, len(movies))
	for _, m := range movies {
		item, _ := a.embyItemActors(m, dataMap[m.ID], actorMap[m.ID], true)
		a.applyItemFields(item, m, fields, c)
		out = append(out, item)
	}
	respondItemJSON(c, out)
}

// suggestions 首页推荐：复用最近入库，返回 QueryResult 形态。
func (a *App) suggestions(c *gin.Context) {
	if !a.validUser(c) {
		return
	}
	limit, _ := strconv.Atoi(c.DefaultQuery("Limit", "20"))
	if limit < 1 || limit > 100 {
		limit = 20
	}
	visible, _, ok := a.viewerLibraries(c)
	if !ok {
		itemDataUnavailable(c)
		return
	}
	movies, err := a.db.LatestVisible(0, visible, "", limit, 0)
	if err != nil {
		itemDataUnavailable(c)
		return
	}
	dataMap, actorMap, ok := a.itemAssociations(c, movieIDs(movies))
	if !ok {
		return
	}
	out := make([]gin.H, 0, len(movies))
	for _, m := range movies {
		item, _ := a.embyItemActors(m, dataMap[m.ID], actorMap[m.ID], true)
		out = append(out, item)
	}
	respondItemJSON(c, gin.H{"Items": out, "TotalRecordCount": len(out), "StartIndex": 0})
}

// movieQueryOptions contains only the filters shared by movie-list scopes.
// Parent scope, visibility, pagination and cache identity remain with the caller.
type movieQueryOptions struct {
	sortBy                       string
	desc                         bool
	genre, tags, studios, person string
	unplayed, favorite           bool
	term, years                  string
	ids                          string
	excludeMovie                 bool
	filter                       store.MovieListFilter
}

func parseMovieQueryOptions(c *gin.Context) (movieQueryOptions, bool) {
	filters := strings.ToLower(c.Query("Filters"))
	sortBy := strings.Join(splitQueryTypes(c.Query("SortBy")), ",")
	if sortBy == "" {
		sortBy = "SortName"
	}
	exclude := splitQueryTypes(c.Query("ExcludeItemTypes"))
	containsFold := func(values []string, want string) bool {
		return slices.ContainsFunc(values, func(v string) bool { return strings.EqualFold(v, want) })
	}
	// Movie/Video are aliases for the same stored movie result in this
	// service, so excluding either name excludes that result.
	movieExcluded := containsFold(exclude, "Movie") || containsFold(exclude, "Video")
	ids := strings.Join(c.QueryArray("Ids"), ",")
	if _, present := c.GetQueryArray("Ids"); present && ids == "" {
		// An explicitly present but empty Ids parameter is a filter for no
		// items, unlike omitting Ids entirely.
		ids = "invalid"
	}
	filter := store.MovieListFilter{ImageTypes: splitQueryTypes(c.Query("ImageTypes"))}
	for _, value := range splitQueryTypes(c.Query("Filters")) {
		if strings.EqualFold(value, "IsPlayed") {
			filter.Played = true
		}
	}
	if values, present := c.Request.URL.Query()["HasTmdbId"]; present {
		if len(values) != 1 {
			apiError(c, http.StatusBadRequest, "invalid HasTmdbId")
			return movieQueryOptions{}, false
		}
		value, err := strconv.ParseBool(values[0])
		if err != nil {
			apiError(c, http.StatusBadRequest, "invalid HasTmdbId")
			return movieQueryOptions{}, false
		}
		filter.HasTmdbID = &value
	}
	return movieQueryOptions{
		filter:       filter,
		sortBy:       sortBy,
		desc:         strings.EqualFold(c.DefaultQuery("SortOrder", "Ascending"), "Descending"),
		genre:        joinEntityNames(c, "Genres", "Genre", "GenreIds"),
		tags:         joinEntityNames(c, "Tags", "Tag", "TagIds"),
		studios:      joinEntityNames(c, "Studios", "Studio", "StudioIds"),
		person:       joinEntityNames(c, "Person", "Person", "PersonIds"),
		unplayed:     strings.Contains(filters, "isunplayed"),
		favorite:     strings.Contains(filters, "isfavorite"),
		term:         c.Query("SearchTerm"),
		years:        c.Query("Years"),
		ids:          ids,
		excludeMovie: movieExcluded,
	}, true
}

// itemsQuery 处理 GET /Users/{uid}/Items 与 GET /Items。
// 依据 IncludeItemTypes 区分「影片列表」与「流派/标签/制片商/演员实体列表」，
// 不支持的类型（如 Series/Episode）返回空结果而非错把影片当该类型返回。
func (a *App) itemsQuery(c *gin.Context) {
	parentRaw := strings.TrimSpace(c.Query("ParentId"))
	lib, collection, valid := parseParentScope(parentRaw)
	isBoxsetView := parentRaw == boxsetViewID
	// Unknown parents must not turn a scoped child query into a global list.
	if !valid {
		a.emptyItems(c)
		return
	}

	start, _ := strconv.Atoi(c.DefaultQuery("StartIndex", "0"))
	if start < 0 {
		start = 0
	}
	limit, _ := strconv.Atoi(c.DefaultQuery("Limit", "100"))
	if limit < 1 {
		limit = 100
	}
	if limit > 1000 {
		limit = 1000
	}
	visible, admin, viewerOK := a.viewerLibraries(c)
	if !viewerOK {
		itemDataUnavailable(c)
		return
	}
	if lib > 0 && !admin && !a.canViewLibrary(c, lib) {
		a.emptyItems(c)
		return
	}

	include := splitQueryTypes(c.Query("IncludeItemTypes"))
	virtual := make([]string, 0, 1)
	boxsetWanted := false
	movieWanted := false
	unsupportedOnly := true
	for _, t := range include {
		switch t {
		case "Movie", "Video":
			movieWanted = true
			unsupportedOnly = false
		case "BoxSet":
			boxsetWanted = true
			unsupportedOnly = false
		case "Genre", "Tag", "Studio", "Person":
			virtual = append(virtual, t)
			unsupportedOnly = false
		}
	}

	// Folder 是现有媒体库视图的查询入口，不把影片或磁盘路径伪装为文件夹。
	// 混合查询沿用原有 Movie / BoxSet / 实体优先级。
	if slices.Contains(include, "Folder") && !movieWanted && !boxsetWanted && len(virtual) == 0 {
		if parentRaw != "" && parentRaw != "0" {
			a.emptyItems(c)
			return
		}
		folders, ok := a.libraryFolders(c, visible, admin)
		if !ok {
			return
		}
		exclude := splitQueryTypes(c.Query("ExcludeItemTypes"))
		ids := splitQueryTypes(strings.Join(c.QueryArray("Ids"), ","))
		_, hasIDs := c.GetQueryArray("Ids")
		term := strings.ToLower(c.Query("SearchTerm"))
		favoriteOnly := false
		for _, filter := range splitQueryTypes(c.Query("Filters")) {
			if strings.EqualFold(filter, "IsFavorite") {
				favoriteOnly = true
			}
		}
		out := make([]gin.H, 0, len(folders))
		for _, folder := range folders {
			if favoriteOnly && !folder["UserData"].(gin.H)["IsFavorite"].(bool) {
				continue
			}
			if slices.Contains(exclude, "Folder") || slices.Contains(exclude, "CollectionFolder") {
				continue
			}
			if hasIDs && !slices.Contains(ids, folder["Id"].(string)) {
				continue
			}
			if !strings.Contains(strings.ToLower(folder["Name"].(string)), term) {
				continue
			}
			out = append(out, folder)
		}
		desc := strings.EqualFold(c.Query("SortOrder"), "Descending")
		slices.SortStableFunc(out, func(x, y gin.H) int {
			order := strings.Compare(strings.ToLower(x["Name"].(string)), strings.ToLower(y["Name"].(string)))
			if desc {
				return -order
			}
			return order
		})
		total := len(out)
		from := min(start, total)
		out = out[from:min(from+limit, total)]
		respondItemJSON(c, gin.H{"Items": out, "TotalRecordCount": total, "StartIndex": start})
		return
	}

	// 实体（Genre/Tag/Studio/Person）浏览：仅在客户端「只要实体」时处理。
	// 若同时请求了影片（如搜索页的 IncludeItemTypes=Movie,Series,Video,Person），
	// 以影片结果为准，否则 SearchTerm 会被整份实体列表顶掉。
	if len(virtual) > 0 && !movieWanted {
		a.entityBrowse(c, virtual[0], lib, collection)
		return
	}

	// 合集媒体库（boxset view）或某个合集内部：以实体之外均按盒集/成员处理。
	if isBoxsetView || (collection != "" && collection != "*") {
		// 合集视图是「合集」的父级：客户端按影片类型递归请求（首页合集栏
		// 就是 `IncludeItemTypes=Movie,Series...&Recursive=true`）时应拿到合集本身，
		// 否则该栏会退化成单部影片。具体合集（boxset:<名>）仍列出成员；
		// 省略 Recursive 的纯 Movie 查询保持空列表，不把合集父级当成员集合。
		if isBoxsetView {
			if len(include) > 0 && !boxsetWanted && !(movieWanted && strings.EqualFold(c.Query("Recursive"), "true")) {
				a.emptyItems(c)
				return
			}
			a.boxsetListResponse(c, start, limit, c.Query("SearchTerm"))
			return
		}
		if len(include) > 0 && !movieWanted {
			a.emptyItems(c)
			return
		}
		// 具体合集列出成员；合集视图递归查询使用 "*" 列出所有已归集影片。
		options, ok := parseMovieQueryOptions(c)
		if !ok {
			return
		}
		if options.excludeMovie {
			a.emptyItems(c)
			return
		}
		ms, total, e := a.db.SearchScopedVisible(a.currentUserID(c), 0, visible, collection, options.term, options.years, options.genre, options.tags, options.studios, options.person, options.unplayed, options.favorite, options.sortBy, options.desc, limit, start, options.ids, options.filter)
		if e != nil {
			itemDataUnavailable(c)
			return
		}
		a.respondItems(c, ms, total, start, "")
		return
	}

	// 根级或媒体库上下文：请求 BoxSet 类型时给出合集列表。
	if boxsetWanted && len(virtual) == 0 && !movieWanted {
		// Small numeric item ids identify movies, not synthetic BoxSets. Keep
		// legacy numeric library parents for movie browsing, but never interpret
		// a movie id as a request for every collection in its coincident library.
		if n, err := strconv.ParseInt(parentRaw, 10, 64); err == nil && n > 0 && n < libraryIDBase {
			a.emptyItems(c)
			return
		}
		a.boxsetListResponse(c, start, limit, c.Query("SearchTerm"))
		return
	}

	if len(include) > 0 && !movieWanted {
		// 客户端请求了不支持的纯类型（如 Series/Episode）：给空结果，避免返回 Movie。
		if unsupportedOnly {
			a.emptyItems(c)
			return
		}
	}

	options, ok := parseMovieQueryOptions(c)
	if !ok {
		return
	}
	if options.excludeMovie {
		a.emptyItems(c)
		return
	}

	// Fields 决定响应体内容，须纳入缓存键，否则不同 Fields 的请求会互相串缓存。
	fields := requestedFields(c)
	// 缓存键不需要带请求来源：响应里的流地址是相对路径，与宿主无关。
	grantKey := "all"
	if !admin {
		parts := make([]string, len(visible))
		for i, id := range visible {
			parts[i] = strconv.FormatInt(id, 10)
		}
		grantKey = strings.Join(parts, ",")
	}
	key := strings.Join([]string{movieDTOCacheRevision, a.db.Version("g:version"), strconv.FormatInt(a.currentUserID(c), 10), grantKey, strconv.FormatInt(lib, 10), options.term, options.years, options.genre, options.tags, options.studios, options.person, c.Query("Filters"), c.Query("ImageTypes"), c.Query("HasTmdbId"), options.ids, strconv.FormatBool(options.excludeMovie), options.sortBy, c.Query("SortOrder"), fields.key(), strconv.Itoa(start), strconv.Itoa(limit), strconv.FormatBool(options.filter.Played)}, "|")
	if !fields.sourceBound() {
		if b, ok := a.cachedBody("items:" + key); ok {
			respondMediaJSON(c, b)
			return
		}
	}
	ms, total, e := a.db.SearchScopedVisible(a.currentUserID(c), lib, visible, "", options.term, options.years, options.genre, options.tags, options.studios, options.person, options.unplayed, options.favorite, options.sortBy, options.desc, limit, start, options.ids, options.filter)
	if e != nil {
		itemDataUnavailable(c)
		return
	}
	a.respondItemsWithFields(c, ms, total, start, key, fields)
}

// itemFields 客户端通过 ?Fields= 显式索取的可选字段集合。
// 真实 Emby 的列表接口默认不返回这些内容，只有点名要才给；
// 详情接口则恒返回（见 item handler）。
type itemFields struct {
	mediaSources bool
	dateCreated  bool
	path         bool
	size         bool
	mediaStreams bool
	imageRatio   bool
}

// Source-dependent fields can change on disk without an index write.
func (f itemFields) sourceBound() bool { return f.mediaSources || f.mediaStreams || f.size }

// key 返回可用于缓存键的稳定标识。
func (f itemFields) key() string {
	mark := make([]string, 0, 6)
	if f.mediaSources {
		mark = append(mark, "src")
	}
	if f.dateCreated {
		mark = append(mark, "date")
	}
	if f.path {
		mark = append(mark, "path")
	}
	if f.size {
		mark = append(mark, "size")
	}
	if f.mediaStreams {
		mark = append(mark, "streams")
	}
	if f.imageRatio {
		mark = append(mark, "ratio")
	}
	return strings.Join(mark, "+")
}

// requestedFields 解析 ?Fields=a,b,c（大小写不敏感）。
func requestedFields(c *gin.Context) itemFields {
	raw := strings.ToLower(c.Query("Fields"))
	has := func(name string) bool {
		for part := range strings.SplitSeq(raw, ",") {
			if strings.TrimSpace(part) == name {
				return true
			}
		}
		return false
	}
	return itemFields{
		mediaSources: has("mediasources"),
		dateCreated:  has("datecreated"),
		path:         has("path"),
		size:         has("size"),
		mediaStreams: has("mediastreams"),
		imageRatio:   has("primaryimageaspectratio"),
	}
}

// applyItemFields 按 Fields 补充真实 Emby 需要显式索取才返回的条目字段。
// 实测：Fields=MediaSources 时条目还会额外多出顶层 Bitrate/Container/Size
// （从首个 MediaSource 复制的便捷字段），客户端列表页靠它显示码率与体积。
func (a *App) applyItemFields(item gin.H, m store.Movie, fields itemFields, c *gin.Context) {
	if fields.path {
		item["Path"] = m.SourcePath
	}
	if fields.dateCreated {
		item["DateCreated"] = embyTime(m.CreatedAt)
		item["DateModified"] = embyTime(m.UpdatedAt)
	}
	if fields.imageRatio && m.PosterPath != "" {
		item["PrimaryImageAspectRatio"] = a.cachedCoverRatio(m.PosterPath)
	}
	if !fields.mediaSources && !fields.mediaStreams && !fields.size {
		return
	}
	var source gin.H
	var sources []gin.H
	if fields.mediaSources {
		sources = a.mediaSources(m, c)
		source = sources[0]
	} else {
		source = a.mediaSource(m, c)
	}
	if fields.mediaStreams {
		item["MediaStreams"] = source["MediaStreams"]
	}
	if fields.size {
		if size, ok := source["Size"]; ok {
			item["Size"] = size
		}
	}
	if !fields.mediaSources {
		return
	}
	setItemRuntime(item, source["RunTimeTicks"].(int64))
	item["MediaSources"] = sources
	for _, name := range []string{"Bitrate", "Container", "Size"} {
		if value, ok := source[name]; ok {
			item[name] = value
		}
	}
}

// embyTime 把内部存储的 RFC3339 时间转换为 Emby 契约的 7 位小数 UTC 格式
// （如 2026-03-09T11:35:44.0000000Z）。解析失败时原样返回，避免因格式问题丢字段。
func embyTime(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	parsed, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return raw
	}
	return parsed.UTC().Format("2006-01-02T15:04:05.0000000Z")
}

// cachePut 把响应体放进缓存，并在后端支持时**转移所有权**而不是复制。
//
// 为什么：列表 DTO 一页 200 条约 600KB，b 是 json.Marshal 刚产出的、之后只用于
// 写响应的一次性字节；cache.Set 会为它再分配并拷贝一份同尺寸内存（P2-5）。
// *cache.Memory 提供 SetBytes 接管所有权，其它后端（Redis）没有这个能力时
// 退回 Set 的复制语义，行为与改造前完全一致。
//
// 调用方约定：把 b 交出来之后**只能只读地使用它**（写响应、解码），不得原地修改。
// 本文件的调用点都紧跟着 respondMediaJSON/c.Data 这类只读写出，满足该约定。
func (a *App) cachePut(key string, body []byte, ttl time.Duration) {
	if ow, ok := a.cache.(interface {
		SetBytes(string, []byte, time.Duration)
	}); ok {
		ow.SetBytes(key, body, ttl)
		return
	}
	a.cache.Set(key, body, ttl)
}

// respondItems 统一输出影片分页结果。cacheKey 非空时写入 15s 缓存（供 itemsQuery 命中复用）。
// UserData 与演员表按整页批量取回，避免逐片 N+1 查询。
//
// 这个入口自己解析 ?Fields=，供不关心缓存的调用方（测试、合集列表）使用；
// 列表主路径走 respondItemsWithFields，避免同一请求解析两次（P2-3）。
func (a *App) respondItems(c *gin.Context, ms []store.Movie, total, start int, cacheKey string) {
	a.respondItemsWithFields(c, ms, total, start, cacheKey, requestedFields(c))
}

// respondItemsWithFields 与 respondItems 相同，但由调用方把已经解析好的
// itemFields 传进来：itemsQuery 为拼缓存键已经解析过一次，没必要再解析一次。
func (a *App) respondItemsWithFields(c *gin.Context, ms []store.Movie, total, start int, cacheKey string, fields itemFields) {
	ids := movieIDs(ms)
	dataMap, actorMap, ok := a.itemAssociations(c, ids)
	if !ok {
		return
	}
	out := make([]gin.H, 0, len(ms))
	cacheable := cacheKey != "" && !fields.sourceBound()
	for _, m := range ms {
		item, bound := a.embyItemActors(m, dataMap[m.ID], actorMap[m.ID], true)
		cacheable = cacheable && !bound
		// 缓存共享 DTO 时不放入会话凭据，响应时再补。
		a.applyItemFields(item, m, fields, nil)
		out = append(out, item)
	}
	v := gin.H{"Items": out, "TotalRecordCount": total, "StartIndex": start}
	b, _ := json.Marshal(v)
	if cacheable {
		// b 交给缓存后只读使用，因此可以让缓存直接持有这块内存（P2-5）。
		a.cachePut("items:"+cacheKey, b, 15*time.Second)
	}
	// 列表刚返回的这批海报是墙页马上要拉的图：后台先把 360 档位生成好，
	// 浏览器随后请求时直接命中磁盘缓存（只是优化，队列满/失败都静默跳过）。
	a.prewarmThumbnails(ms)
	respondMediaJSON(c, b)
}

// movieIDs 提取影片列表的 id 切片（供批量查询）。
func movieIDs(ms []store.Movie) []int64 {
	ids := make([]int64, 0, len(ms))
	for _, m := range ms {
		ids = append(ids, m.ID)
	}
	return ids
}

// boxsetListResponse 分页返回「合集」媒体库的 BoxSet 列表。
func (a *App) collectionStats(c *gin.Context, libraryID int64) (map[string]store.CollectionStat, bool) {
	visible, admin, ok := a.viewerLibraries(c)
	if !ok {
		itemDataUnavailable(c)
		return nil, false
	}
	if !admin && visible == nil {
		visible = []int64{}
	}
	stats, err := a.db.CollectionStatsVisible(a.collectionMinMovies(), libraryID, visible)
	if err != nil {
		itemDataUnavailable(c)
		return nil, false
	}
	return stats, true
}

func (a *App) boxsetListResponse(c *gin.Context, start, limit int, term string) {
	if slices.Contains(splitQueryTypes(c.Query("ExcludeItemTypes")), "BoxSet") {
		a.emptyItems(c)
		return
	}
	lib, _, _ := parseParentScope(c.Query("ParentId"))
	stats, ok := a.collectionStats(c, lib)
	if !ok {
		return
	}
	// ListItemIds identifies member movies, unlike Ids (the BoxSets themselves).
	// Resolve ownership separately so counts, metadata and the size threshold
	// remain based on all visible members of each collection.
	members, hasMembers := c.Request.URL.Query()["ListItemIds"]
	memberCollections := make(map[string]bool)
	if hasMembers {
		visible, admin, ok := a.viewerLibraries(c)
		if !ok {
			itemDataUnavailable(c)
			return
		}
		allowed := make(map[int64]bool, len(visible))
		for _, id := range visible {
			allowed[id] = true
		}
		seen := make(map[int64]bool)
		var movieIDs []int64
		for _, values := range members {
			for raw := range strings.SplitSeq(values, ",") {
				raw = strings.TrimSpace(raw)
				id, err := strconv.ParseInt(raw, 10, 64)
				if err == nil && id > 0 && !strings.HasPrefix(raw, "+") && !seen[id] {
					seen[id] = true
					movieIDs = append(movieIDs, id)
				}
			}
		}
		// Bound SQL placeholders for large member lists and avoid N+1 lookups.
		for len(movieIDs) > 0 {
			n := min(len(movieIDs), 500)
			movies, err := a.db.MoviesByIDs(movieIDs[:n])
			if err != nil {
				itemDataUnavailable(c)
				return
			}
			for _, movie := range movies {
				if movie.IsVisible() && (admin || allowed[movie.LibraryID]) &&
					(lib == 0 || movie.LibraryID == lib) && movie.Collection != "" {
					memberCollections[movie.Collection] = true
				}
			}
			movieIDs = movieIDs[n:]
		}
	}
	term = strings.ToLower(strings.TrimSpace(term))
	ids, hasIDs := c.GetQueryArray("Ids")
	// GetQueryArray treats an explicitly empty value as absent. An empty
	// ownership lookup must stay empty, never expand into every collection.
	if _, present := c.Request.URL.Query()["Ids"]; present {
		hasIDs = true
	}
	wanted := make(map[string]bool)
	for _, values := range ids {
		for id := range strings.SplitSeq(values, ",") {
			wanted[strings.TrimSpace(id)] = true
		}
	}
	names := make([]string, 0, len(stats))
	for name := range stats {
		if hasMembers && !memberCollections[name] {
			continue
		}
		if hasIDs && !wanted[boxsetID(name)] {
			continue
		}
		if term == "" || strings.Contains(strings.ToLower(name), term) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	if strings.EqualFold(c.Query("SortOrder"), "Descending") {
		slices.Reverse(names)
	}
	if start > len(names) {
		start = len(names)
	}
	end := min(start+limit, len(names))
	items := make([]gin.H, 0, end-start)
	for _, name := range names[start:end] {
		items = append(items, a.boxsetItemFrom(name, stats[name]))
	}
	respondItemJSON(c, gin.H{"Items": items, "TotalRecordCount": len(names), "StartIndex": start})
}

func splitQueryTypes(v string) []string {
	var out []string
	for t := range strings.SplitSeq(v, ",") {
		if t = strings.TrimSpace(t); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// joinEntityNames 合并「名字参数」与「实体 Id 参数」为逗号分隔的实体名，
// 供 store 按名过滤。实体 Id 是 entityId 生成的 kind:<base64(name)>。
func joinEntityNames(c *gin.Context, nameParam, kind string, idParams ...string) string {
	parts := splitQueryTypes(c.Query(nameParam))
	for _, param := range idParams {
		for _, id := range splitQueryTypes(c.Query(param)) {
			if gotKind, name, ok := entityKind(id); ok && gotKind == kind {
				parts = append(parts, name)
			}
		}
	}
	return strings.Join(parts, ",")
}

func (a *App) emptyItems(c *gin.Context) {
	start, _ := strconv.Atoi(c.DefaultQuery("StartIndex", "0"))
	if start < 0 {
		start = 0
	}
	respondItemJSON(c, gin.H{"Items": []gin.H{}, "TotalRecordCount": 0, "StartIndex": start})
}

var specialVersionTagOrder = []string{"中文字幕", "中文无码", "无码破解"}

func mergedMovieTags(m store.Movie) []string {
	if len(m.VersionTags) == 0 {
		return m.Tags
	}
	tags := make([]string, 0, len(m.Tags)+len(m.VersionTags))
	seen := make(map[string]bool, len(m.Tags)+len(m.VersionTags))
	for _, name := range m.Tags {
		if !seen[name] {
			seen[name] = true
			tags = append(tags, name)
		}
	}
	for _, name := range m.VersionTags {
		if !seen[name] {
			seen[name] = true
			tags = append(tags, name)
		}
	}
	return tags
}

// entityId 把实体（Genre/Tag/Studio/Person）映射成 URL 安全的稳定字符串 Id。
func entityId(kind, name string) string {
	return strings.ToLower(kind) + ":" + base64.RawURLEncoding.EncodeToString([]byte(name))
}

// entityBrowse 对库内影片去重聚合出某类实体列表（Type=kind），按名排序后分页。
// collection 用于合集上下文限定（""/"*"/具体合集名），保证只返回该上下文内数量≥1 的实体。
func (a *App) entityBrowse(c *gin.Context, kind string, libraryID int64, collection string) {
	start, _ := strconv.Atoi(c.DefaultQuery("StartIndex", "0"))
	limit, _ := strconv.Atoi(c.DefaultQuery("Limit", "100"))
	if start < 0 {
		start = 0
	}
	if limit < 1 || limit > 1000 {
		limit = 100
	}
	visible, admin, ok := a.viewerLibraries(c)
	if !ok {
		itemDataUnavailable(c)
		return
	}
	// Bind the query and cache to one grant snapshot. Scope aggregation before
	// sorting/pagination; filtering a page afterwards would leak counts and gaps.
	term := strings.ToLower(strings.TrimSpace(c.Query("SearchTerm")))
	desc := strings.EqualFold(c.Query("SortOrder"), "Descending")
	cacheKey := "entities:scope-v2:" + a.db.Version("g:version") + ":" + strings.ToLower(kind) + ":" +
		strconv.FormatInt(a.currentUserID(c), 10) + ":" + libraryScopeCacheKey(visible, admin) + ":" +
		strconv.FormatInt(libraryID, 10) + ":" + strconv.Quote(collection) + ":" + strconv.Itoa(start) + ":" + strconv.Itoa(limit) + ":" + strconv.FormatBool(desc) + ":" + strconv.Quote(term)
	if b, ok := a.cachedBody(cacheKey); ok {
		respondMediaJSON(c, b)
		return
	}
	names, err := a.db.EntityNamesVisible(kind, libraryID, visible, collection)
	if err != nil {
		itemDataUnavailable(c)
		return
	}
	if term != "" {
		filtered := names[:0]
		for _, name := range names {
			if strings.Contains(strings.ToLower(name), term) {
				filtered = append(filtered, name)
			}
		}
		names = filtered
	}
	sort.Strings(names)
	if kind == "Tag" {
		specials := make(map[string]bool, len(specialVersionTagOrder))
		var normal []string
		for _, name := range names {
			matched := false
			for _, special := range specialVersionTagOrder {
				if name == special {
					specials[name] = true
					matched = true
					break
				}
			}
			if !matched {
				normal = append(normal, name)
			}
		}
		if desc {
			slices.Reverse(normal)
		}
		ordered := make([]string, 0, len(names))
		for _, special := range specialVersionTagOrder {
			if specials[special] {
				ordered = append(ordered, special)
			}
		}
		names = append(ordered, normal...)
	} else if desc {
		slices.Reverse(names)
	}
	if start > len(names) {
		start = len(names)
	}
	end := min(start+limit, len(names))
	items := make([]gin.H, 0, end-start)
	for _, name := range names[start:end] {
		item := gin.H{
			"Id": entityId(kind, name), "Name": name, "Type": kind,
			"IsFolder": false, "ServerId": a.serverID,
		}
		poster, err := a.db.EntityPosterVisible(kind, name, libraryID, visible, collection)
		if err != nil {
			itemDataUnavailable(c)
			return
		}
		if poster != "" {
			item["ImageTags"] = gin.H{"Primary": a.posterTag(poster)}
		}
		items = append(items, item)
	}
	body, _ := json.Marshal(gin.H{"Items": items, "TotalRecordCount": len(names), "StartIndex": start})
	a.cachePut(cacheKey, body, 30*time.Second)
	respondMediaJSON(c, body)
}

// itemCollections returns only the movie's own collection. Keep this endpoint
// and GET /Items?IncludeItemTypes=BoxSet&Ids=... consistent; the latter must
// never widen an ownership lookup into the complete collection catalogue.
func (a *App) itemCollections(c *gin.Context) {
	if c.Param("uid") != "" && !a.validUser(c) {
		return
	}
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		apiError(c, http.StatusNotFound, "not found")
		return
	}
	m, err := a.db.Movie(id)
	if err != nil || !m.IsVisible() || !a.canViewMovie(c, m) {
		apiError(c, http.StatusNotFound, "not found")
		return
	}
	items := make([]gin.H, 0, 1)
	if m.Collection != "" {
		stats, ok := a.collectionStats(c, 0)
		if !ok {
			return
		}
		if stat, ok := stats[m.Collection]; ok {
			items = append(items, a.boxsetItemFrom(m.Collection, stat))
		}
	}
	respondItemJSON(c, gin.H{"Items": items, "TotalRecordCount": len(items), "StartIndex": 0})
}

func (a *App) item(c *gin.Context) {
	if c.Param("uid") != "" && !a.validUser(c) {
		return
	}
	rawID := c.Param("id")
	// 合集媒体库文件夹本身（Id="boxsets"）。
	if rawID == boxsetViewID {
		collections, ok := a.collectionStats(c, 0)
		if !ok {
			return
		}
		respondItemJSON(c, a.boxsetFolderDTO(collections))
		return
	}
	id, err := strconv.ParseInt(rawID, 10, 64)
	if err != nil {
		// 多分段影片的 AdditionalPart（part-<movieID>-<part>）。
		if movieID, part, ok := parseVirtualPartID(rawID); ok {
			if m, e := a.db.Movie(movieID); e == nil && m.IsVisible() && a.canViewMovie(c, m) && part-2 < len(m.AdditionalParts) {
				respondItemJSON(c, a.partItem(m, part-2))
				return
			}
			apiError(c, 404, "not found")
			return
		}
		// 单个合集（boxset:<b64>）。
		if name, ok := parseBoxsetID(rawID); ok {
			stats, ok := a.collectionStats(c, 0)
			if !ok {
				return
			}
			if stat, exists := stats[name]; exists {
				respondItemJSON(c, a.boxsetItemFrom(name, stat))
				return
			}
			apiError(c, http.StatusNotFound, "not found")
			return
		}
		// 虚拟实体（genre:/tag:/studio:/person:）详情：避免 404，返回最小 BaseItemDto。
		if kind, name, ok := entityKind(rawID); ok {
			poster, exists, ok := a.visibleEntity(c, kind, name)
			if !ok {
				return
			}
			if !exists {
				apiError(c, http.StatusNotFound, "not found")
				return
			}
			item := gin.H{
				"Id": rawID, "Name": name, "Type": kind,
				"IsFolder": false, "ServerId": a.serverID,
			}
			if poster != "" {
				item["ImageTags"] = gin.H{"Primary": a.posterTag(poster)}
			}
			respondItemJSON(c, item)
			return
		}
		apiError(c, 404, "not found")
		return
	}
	// 媒体库外部 id（libraryIDBase+内部库 id）：返回 CollectionFolder DTO。
	if libID, ok := parseLibraryExternal(id); ok {
		lib, e := a.db.Library(libID)
		if e != nil || !a.canViewLibrary(c, libID) {
			apiError(c, http.StatusNotFound, "not found")
			return
		}
		respondItemJSON(c, a.collectionFolderDTO(c, lib))
		return
	}
	// 先做可见性校验，再走缓存：避免未授权账户命中管理员写下的详情缓存。
	m, e := a.db.Movie(id)
	if e != nil || !m.IsVisible() || !a.canViewMovie(c, m) {
		apiError(c, 404, "not found")
		return
	}
	// A STRM may change outside this process, without bumping the DB version.
	d, _ := a.db.DataUser(a.currentUserID(c), id)
	b, _ := json.Marshal(a.embyItemDetail(m, d, nil))
	respondMediaJSON(c, b)
}

// embyItemDetail 在列表 DTO 之上补齐详情接口恒返回的字段。
// 实测真实 Emby 详情（/Users/{uid}/Items/{id}）无需 Fields 即包含：
// DateCreated/DateModified、Path/FileName、MediaSources、顶层 MediaStreams，
// 以及从媒体源复制出来的 Bitrate/Container/Size/Width/Height/PartCount/Chapters。
// 缺了它们客户端详情页会显示不出入库时间、文件路径与媒体参数。
func (a *App) embyItemDetail(m store.Movie, d store.UserData, c *gin.Context) gin.H {
	item := a.embyItem(m, d)
	item["Path"] = m.SourcePath
	if name := itemFileName(m); name != "" && name != "." {
		item["FileName"] = name
	}
	if created := embyTime(m.CreatedAt); created != "" {
		item["DateCreated"] = created
		// 未单独记录修改时间时回退入库时间，与 Emby 对未改动条目的取值一致。
		modified := embyTime(m.UpdatedAt)
		if modified == "" {
			modified = created
		}
		item["DateModified"] = modified
	}
	if _, ok := item["PartCount"]; !ok {
		item["PartCount"] = 1
	}

	sources := a.mediaSources(m, c)
	source := sources[0]
	setItemRuntime(item, source["RunTimeTicks"].(int64))
	item["MediaSources"] = sources
	// 顶层 MediaStreams 与首个媒体的 MediaStreams 同源（实测两者相等）。
	streams, _ := source["MediaStreams"].([]gin.H)
	item["MediaStreams"] = streams
	for _, name := range []string{"Bitrate", "Container", "Size"} {
		if value, ok := source[name]; ok {
			item[name] = value
		}
	}
	if width, height, ok := videoDimensions(streams); ok {
		item["Width"] = width
		item["Height"] = height
	}
	return item
}

// videoDimensions 取首个视频轨的像素尺寸，供条目顶层 Width/Height 使用。
func videoDimensions(streams []gin.H) (int, int, bool) {
	for _, stream := range streams {
		if stream["Type"] != "Video" {
			continue
		}
		width, okW := stream["Width"].(int)
		height, okH := stream["Height"].(int)
		if okW && okH && width > 0 && height > 0 {
			return width, height, true
		}
	}
	return 0, 0, false
}
