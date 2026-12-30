package nfo

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	"emby-go/internal/regularfile"
)

// pathLock 是「某个 NFO 路径一把锁」的条目。
// refs 是正在持有或正在等待这把锁的调用数，只在 pathLockGuard 下读写。
type pathLock struct {
	mu   sync.Mutex
	refs int
}

// pathLocks 按 NFO 路径串行化「读全文 → 改局部 → 原子写」这一整段。
//
// 头像任务按演员并发（scraper 起 Workers 个 goroutine），两个演员共演同一部片时
// 会同时改写同一份 NFO；单条探测/手动刮削也可能与批量刮削撞上。没有这把锁，
// 后写的会盖掉先写的（丢更新），而两者共用的 *.nfo.tmp 还会互相截断。
//
// 条目必须能回收：此前 map 只增不删，条目随「见过的路径数」永久驻留（每条约 100B+），
// 长时间运行 + 库不断增删影片会一路涨。这里改为引用计数 + 归零摘除，驻留量只与
// 「此刻在飞行的路径数」成正比，而不是历史路径总数。
//
// 注意不能用有界 LRU 缓存来放锁：淘汰一个仍被持有的锁会让同一路径出现第二把
// mutex，互斥语义当场失效（等于没修），所以只能靠 refs 判活。
var (
	pathLockGuard sync.Mutex
	pathLocks     = make(map[string]*pathLock)
)

// pathLockKey 把同一文件的不同写法归一成同一个 key。
// 同一路径可能以相对路径、含 . 或 .. 的形式传进来（scanner 拼的、配置里写的、
// 手工拼的）；按原始字符串开锁会让同一文件落到多把锁上，互斥形同虚设。
func pathLockKey(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		// cwd 不可用（目录被删等极端情况）：退化为纯词法清理，
		// 至少让 a/../b 与 a/b 归一，别退化成「每串一个锁」。
		return filepath.Clean(path)
	}
	return filepath.Clean(abs)
}

// lockNFOPath 取得某路径的独占权，返回的函数的调用即释放。
// 用法：defer lockNFOPath(path)()
func lockNFOPath(path string) func() {
	key := pathLockKey(path)
	pathLockGuard.Lock()
	entry := pathLocks[key]
	if entry == nil {
		entry = &pathLock{}
		pathLocks[key] = entry
	}
	// 必须在等待锁之前加引用：只有 refs 归零的条目才会被摘除，
	// 于是「有人持有或有人排队」的条目永远不会被后来的调用者当作不存在而
	// 新建第二把锁——这是引用计数方案能保住互斥语义的关键顺序。
	entry.refs++
	pathLockGuard.Unlock()

	entry.mu.Lock() // 不持 pathLockGuard 等待，避免全局互斥
	return func() {
		entry.mu.Unlock()
		pathLockGuard.Lock()
		entry.refs--
		if entry.refs == 0 {
			// 比较指针再删：防御性地避免摘掉别人新建的同名条目。
			if current, ok := pathLocks[key]; ok && current == entry {
				delete(pathLocks, key)
			}
		}
		pathLockGuard.Unlock()
	}
}

// Actor 对应 <actor>：Thumb 是头像的远端地址，头像真源就在这里——
// 删库重建后靠它重新下载本地副本（见需求 A7 #44）。
type Actor struct {
	Name string `xml:"name"`
	// 可选字段带 omitempty：新建 NFO 时不该出现空的 <thumb></thumb>
	//（空 thumb 与「没有 thumb」在读取侧等价，但空标签会让人误以为刮过而失败）。
	Type       string `xml:"type,omitempty"`
	MetaTubeID string `xml:"metatubeid,omitempty"`
	Thumb      string `xml:"thumb,omitempty"`
}

// MovieSet 对应 Kodi/Emby 的 <set><name>：合集（BoxSet）归属。
type MovieSet struct {
	Name string `xml:"name"`
}

// UniqueID 对应 <uniqueid type="metatube|trailerurl">值</uniqueid>。
type UniqueID struct {
	Type  string `xml:"type,attr"`
	Value string `xml:",chardata"`
}

// VideoStream / AudioStream 对应 <fileinfo><streamdetails> 下的音视频轨信息。
// Profile/Level/PixelFormat/BitDepth/RefFrames 等在 Kodi 之外的实现里用于还原
// Emby MediaStream 的技术参数，缺失时留空/为零即可。
type VideoStream struct {
	Codec           string  `xml:"codec"`
	CodecTag        string  `xml:"micodec"`
	Profile         string  `xml:"profile"`
	Level           int     `xml:"level"`
	PixelFormat     string  `xml:"pixelformat"`
	BitDepth        int     `xml:"bitdepth"`
	RefFrames       int     `xml:"reframes"`
	ColorTransfer   string  `xml:"colortransfer"`
	ColorPrimaries  string  `xml:"colorprimaries"`
	ColorSpace      string  `xml:"colorspace"`
	ColorRange      string  `xml:"colorrange"`
	Bitrate         int64   `xml:"bitrate"`
	Width           int     `xml:"width"`
	Height          int     `xml:"height"`
	AspectRatio     string  `xml:"aspectratio"`
	Framerate       float64 `xml:"framerate"`
	Language        string  `xml:"language"`
	DurationMinutes int     `xml:"duration"`
	DurationSeconds int64   `xml:"durationinseconds"`
	ScanType        string  `xml:"scantype"`
	Default         string  `xml:"default"`
	Forced          string  `xml:"forced"`
}

// AudioStream 对应 <audio> 音轨信息。
type AudioStream struct {
	Codec         string `xml:"codec"`
	CodecTag      string `xml:"micodec"`
	Profile       string `xml:"profile"`
	ChannelLayout string `xml:"channellayout"`
	Bitrate       int64  `xml:"bitrate"`
	Language      string `xml:"language"`
	Channels      int    `xml:"channels"`
	SamplingRate  int    `xml:"samplingrate"`
	Default       string `xml:"default"`
	Forced        string `xml:"forced"`
}

// SubtitleStream 对应 <subtitle> 字幕轨。
type SubtitleStream struct {
	Codec           string `xml:"codec"`
	CodecTag        string `xml:"micodec"`
	Language        string `xml:"language"`
	Title           string `xml:"title"`
	Default         string `xml:"default"`
	Forced          string `xml:"forced"`
	HearingImpaired string `xml:"hearingimpaired"`
	External        string `xml:"external"`
}

type StreamDetails struct {
	Video     *VideoStream     `xml:"video,omitempty"`
	Audio     *AudioStream     `xml:"audio,omitempty"`
	Subtitles []SubtitleStream `xml:"subtitle,omitempty"`
}

type FileInfo struct {
	// Size 是媒体文件的字节数，对应 Emby 的 BaseItemDto/MediaSourceInfo.Size。
	// Kodi/Emby 自身的 NFO 都不写这一项（Emby 把体积存在自己的库里），
	// 本服务以 NFO 为真源，故在 <fileinfo> 下用 <size> 承载；对其它工具是未知元素，会被忽略。
	Size int64 `xml:"size,omitempty"`
	// ProbeVersion 记录本服务写入该 <fileinfo> 时的探测版本。
	// 用于在全库探测时精确判定「是否已探测过」——不能只看 <streamdetails> 是否存在，
	// 因为刮削器也会写 streamdetails（且常常不完整），那样会把该补齐的条目永久跳过。
	// 0（缺省）表示未经本服务探测；探测逻辑新增字段时提升版本即可让旧条目自动重探。
	ProbeVersion  int            `xml:"probeversion,omitempty"`
	ProbeURL      string         `xml:"probeurl,omitempty"`  // 旧版仅能按直链验证
	ProbeHash     string         `xml:"probehash,omitempty"` // 探测时 STRM 原始字节的 SHA-256
	StreamDetails *StreamDetails `xml:"streamdetails,omitempty"`
}

// MatchesSource accepts unmarked, external NFO metadata as before. A legacy
// probe without either a digest or a URL cannot be attributed to this source.
func (f FileInfo) MatchesSource(url, hash string) bool {
	if f.ProbeHash != "" {
		return f.ProbeHash == hash
	}
	legacyURL := strings.TrimSpace(f.ProbeURL)
	if f.ProbeVersion == 0 && legacyURL == "" {
		return true
	}
	return legacyURL != "" && legacyURL == url
}

// FileInfoMeta 写入 <fileinfo> 的探测元信息。
type FileInfoMeta struct {
	Size         int64
	ProbeVersion int
	ProbeURL     string
	ProbeHash    string
}

// MovieMeta 既是 NFO 的解析目标，也是整体重写（Save）的输出源。
//
// 可选字段一律带 omitempty：整体重写新文件时不应写出 `<outline></outline>` 这类空标签——
// 空 <lockdata>、空 <outline> 会被其它工具当成「显式写了空值」，也让文件难以人工核对。
// 刮削存量文件走的是 internal/nfo/update.go 的标签级更新器，不受这里影响。
type MovieMeta struct {
	Number        string     `xml:"num,omitempty"`
	Title         string     `xml:"title,omitempty"`
	OriginalTitle string     `xml:"originaltitle,omitempty"`
	Plot          string     `xml:"plot,omitempty"`
	Outline       string     `xml:"outline,omitempty"`
	Year          int        `xml:"year,omitempty"`
	Premiered     string     `xml:"premiered,omitempty"`
	ReleaseDate   string     `xml:"releasedate,omitempty"`
	DateAdded     string     `xml:"dateadded,omitempty"`
	Rating        float64    `xml:"rating,omitempty"`
	Mpaa          string     `xml:"mpaa,omitempty"`
	SortTitle     string     `xml:"sorttitle,omitempty"`
	Director      string     `xml:"director,omitempty"`
	Series        string     `xml:"series,omitempty"`
	Maker         string     `xml:"maker,omitempty"`
	Label         string     `xml:"label,omitempty"`
	LockData      string     `xml:"lockdata,omitempty"`
	LockedFields  string     `xml:"lockedfields,omitempty"`
	MetaTubeID    string     `xml:"metatubeid,omitempty"`
	TrailerURLID  string     `xml:"trailerurlid,omitempty"`
	Set           *MovieSet  `xml:"set,omitempty"`
	Genres        []string   `xml:"genre,omitempty"`
	Tags          []string   `xml:"tag,omitempty"`
	Studios       []string   `xml:"studio,omitempty"`
	Taglines      []string   `xml:"tagline,omitempty"`
	UniqueIDs     []UniqueID `xml:"uniqueid,omitempty"`
	Runtime       int64      `xml:"runtime,omitempty"`
	FileInfo      *FileInfo  `xml:"fileinfo,omitempty"`
	Actors        []Actor    `xml:"actor,omitempty"`
}

// Collection 返回 <set><name> 的合集名（去空白），无 set 时为空串。
func (m MovieMeta) Collection() string {
	if m.Set == nil {
		return ""
	}
	return strings.TrimSpace(m.Set.Name)
}

// uniqueID 按 type 取值（大小写不敏感），找不到返回空串。
func (m MovieMeta) uniqueID(typ string) string {
	for _, id := range m.UniqueIDs {
		if strings.EqualFold(strings.TrimSpace(id.Type), typ) {
			return strings.TrimSpace(id.Value)
		}
	}
	return ""
}

// ProviderID 返回刮削源 ID（uniqueid type=metatube，回退顶层 <metatubeid>）。
func (m MovieMeta) ProviderID() string {
	if v := m.uniqueID("metatube"); v != "" {
		return v
	}
	return strings.TrimSpace(m.MetaTubeID)
}

// TrailerURL 返回预告片地址（uniqueid type=trailerurl，回退顶层 <trailerurlid>）。
func (m MovieMeta) TrailerURL() string {
	if v := m.uniqueID("trailerurl"); v != "" {
		return v
	}
	return strings.TrimSpace(m.TrailerURLID)
}

// TaglineList 返回去空白的标语列表。
func (m MovieMeta) TaglineList() []string {
	var out []string
	for _, t := range m.Taglines {
		if t = strings.TrimSpace(t); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// RuntimeSeconds 返回秒为单位的片长：
// <runtime>（分钟）→ fileinfo 的 durationinseconds → video duration（分钟）。
func (m MovieMeta) RuntimeSeconds() int64 {
	if m.Runtime > 0 {
		return m.Runtime * 60
	}
	if m.FileInfo != nil && m.FileInfo.StreamDetails != nil && m.FileInfo.StreamDetails.Video != nil {
		if v := m.FileInfo.StreamDetails.Video.DurationSeconds; v > 0 {
			return v
		}
		if v := int64(m.FileInfo.StreamDetails.Video.DurationMinutes); v > 0 {
			return v * 60
		}
	}
	return 0
}

// MaxFileSize is the largest accepted NFO document, in bytes (8 MiB).
const MaxFileSize = 8 << 20

// ErrTooLarge identifies an NFO file exceeding MaxFileSize.
var ErrTooLarge = errors.New("nfo: file exceeds 8 MiB limit")

// ReadFile reads an NFO document with a bounded allocation, including when the
// file grows while being read. Callers that modify it retain their path lock.
func ReadFile(path string) ([]byte, error) {
	f, err := regularfile.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, MaxFileSize+1))
	if err != nil {
		return nil, err
	}
	if len(b) > MaxFileSize {
		return nil, ErrTooLarge
	}
	return b, nil
}

func Read(path string) (MovieMeta, error) {
	b, err := ReadFile(path)
	if err != nil {
		return MovieMeta{}, err
	}
	return ReadBytes(b)
}

// ReadBytes parses an already-read NFO document. Scanning reads each NFO once
// so the fingerprint and the indexed metadata describe the same bytes.
func ReadBytes(b []byte) (MovieMeta, error) {
	// encoding/xml matches unqualified struct tags by local name, so a
	// vendor:plot could otherwise resurrect a cleared <plot> in the index.
	// For ordinary unqualified movie documents, exclude namespaced direct
	// extensions from the read view only. Their original bytes stay on disk.
	// Keep legacy reads of namespaced root documents unchanged (the updater
	// already refuses to rewrite those documents).
	text := string(b)
	elements, _, root, err := directElements(text, nil)
	if err != nil {
		return MovieMeta{}, err
	}
	if root.Space == "" && root.Local == "movie" {
		for _, element := range slices.Backward(elements) {
			if element.name.Space != "" {
				text = text[:element.start] + text[element.end:]
			}
		}
		b = []byte(text)
	}
	var m MovieMeta
	if err := xml.Unmarshal(b, &m); err != nil {
		return MovieMeta{}, err
	}
	return m, nil
}
func Save(path string, m MovieMeta) error {
	b, err := xml.MarshalIndent(struct {
		XMLName xml.Name `xml:"movie"`
		MovieMeta
	}{MovieMeta: m}, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append([]byte(xml.Header), b...), 0644)
}

func saveAtomicLockedCreateOnly(path string, m MovieMeta) (bool, error) {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".nfo-create-*")
	if err != nil {
		return false, err
	}
	tmpPath := tmp.Name()
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return false, err
	}
	defer os.Remove(tmpPath)
	if err := Save(tmpPath, m); err != nil {
		return false, err
	}
	if err := os.Link(tmpPath, path); err != nil {
		if errors.Is(err, os.ErrExist) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// saveAtomicLocked 是不持锁的原子写内核，供已持锁的调用方复用
// （UpdateScraped 新建 NFO 时会走到这里，重复加锁会死锁）。
func saveAtomicLocked(path string, m MovieMeta) error {
	tmp := path + ".tmp"
	if err := Save(tmp, m); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// SaveFileInfo 写入 NFO 的 <fileinfo> 块（含媒体体积、探测版本与 <streamdetails>）；
// 已存在 <fileinfo> 则整块替换，不存在则插到 </movie> 之前。
//
// 这里刻意不做「读成 MovieMeta → 整体重写」：NFO 是元数据真源，整文件重写会把
// 结构体未建模的元素（刮削器写入的扩展标签、属性等）静默丢掉。
// 因此只做块级替换，其余内容字节级保留（含文件头 BOM 与原有缩进风格）。
func SaveFileInfo(path string, meta FileInfoMeta, details *StreamDetails) error {
	// 读-改-写整体持锁：探测写 <fileinfo> 与刮削改写标签可能并发命中同一文件。
	defer lockNFOPath(path)()
	if details == nil {
		return errors.New("nfo: 流信息为空")
	}
	raw, err := ReadFile(path)
	if err != nil {
		return err
	}
	text := string(raw)
	elements, closing, root, err := directElements(text, nil)
	if err != nil {
		return err
	}
	if root.Space != "" || root.Local != "movie" || !strings.HasPrefix(text[closing:], "</movie") {
		return errors.New("nfo: 未找到 </movie>，无法写入流信息")
	}
	if err := rejectFileInfoOutsideText(text); err != nil {
		return err
	}
	block := renderFileInfo(meta, details)
	for _, element := range elements {
		if element.name.Space != "" || element.name.Local != "fileinfo" {
			continue
		}
		// XML offsets select only the direct node, including self-closing nodes;
		// comments, CDATA and nested/namespace extensions remain byte-identical.
		lineStart := element.start
		for lineStart > 0 && (text[lineStart-1] == ' ' || text[lineStart-1] == '\t') {
			lineStart--
		}
		return writeFileAtomic(path, text[:lineStart]+block+text[element.end:])
	}
	return writeFileAtomic(path, text[:closing]+block+"\n"+text[closing:])
}

// rejectFileInfoOutsideText narrows this writer's validation without changing
// directElements' other callers. XML decoder permits root-external CharData;
// accept only XML whitespace there, plus a single leading UTF-8 BOM. Parsing
// does not reserialize or alter the original byte offsets used for replacement.
func rejectFileInfoOutsideText(text string) error {
	text = strings.TrimPrefix(text, "\ufeff")
	decoder := xml.NewDecoder(strings.NewReader(text))
	depth := 0
	for {
		start := int(decoder.InputOffset())
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		switch token := token.(type) {
		case xml.StartElement:
			depth++
		case xml.EndElement:
			depth--
		case xml.CharData:
			if depth == 0 && (strings.Trim(string(token), " \t\r\n") != "" ||
				strings.HasPrefix(text[start:int(decoder.InputOffset())], "<![CDATA[")) {
				return errors.New("nfo: 根元素外存在无效文本，拒绝改写")
			}
		}
	}
}

// renderFileInfo 按 Metatube/Kodi 的既有缩进风格（2 空格逐层）渲染 <fileinfo> 块。
func renderFileInfo(meta FileInfoMeta, details *StreamDetails) string {
	var builder strings.Builder
	builder.WriteString("  <fileinfo>\n")
	writeNumber(&builder, 4, "size", meta.Size)
	writeNumber(&builder, 4, "probeversion", int64(meta.ProbeVersion))
	writeValue(&builder, 4, "probeurl", meta.ProbeURL)
	writeValue(&builder, 4, "probehash", meta.ProbeHash)
	builder.WriteString("    <streamdetails>\n")
	if video := details.Video; video != nil {
		builder.WriteString("      <video>\n")
		writeValue(&builder, 8, "codec", video.Codec)
		writeValue(&builder, 8, "micodec", video.CodecTag)
		writeValue(&builder, 8, "profile", video.Profile)
		writeNumber(&builder, 8, "level", int64(video.Level))
		writeValue(&builder, 8, "pixelformat", video.PixelFormat)
		writeNumber(&builder, 8, "bitdepth", int64(video.BitDepth))
		writeNumber(&builder, 8, "reframes", int64(video.RefFrames))
		writeValue(&builder, 8, "colortransfer", video.ColorTransfer)
		writeValue(&builder, 8, "colorprimaries", video.ColorPrimaries)
		writeValue(&builder, 8, "colorspace", video.ColorSpace)
		writeValue(&builder, 8, "colorrange", video.ColorRange)
		writeNumber(&builder, 8, "bitrate", video.Bitrate)
		writeNumber(&builder, 8, "width", int64(video.Width))
		writeNumber(&builder, 8, "height", int64(video.Height))
		writeValue(&builder, 8, "aspectratio", video.AspectRatio)
		writeValue(&builder, 8, "aspect", video.AspectRatio)
		writeDecimal(&builder, 8, "framerate", video.Framerate)
		writeValue(&builder, 8, "language", video.Language)
		writeValue(&builder, 8, "scantype", video.ScanType)
		writeValue(&builder, 8, "default", video.Default)
		writeValue(&builder, 8, "forced", video.Forced)
		writeNumber(&builder, 8, "duration", int64(video.DurationMinutes))
		writeNumber(&builder, 8, "durationinseconds", video.DurationSeconds)
		builder.WriteString("      </video>\n")
	}
	if audio := details.Audio; audio != nil {
		builder.WriteString("      <audio>\n")
		writeValue(&builder, 8, "codec", audio.Codec)
		writeValue(&builder, 8, "micodec", audio.CodecTag)
		writeValue(&builder, 8, "profile", audio.Profile)
		writeNumber(&builder, 8, "bitrate", audio.Bitrate)
		writeValue(&builder, 8, "language", audio.Language)
		writeValue(&builder, 8, "channellayout", audio.ChannelLayout)
		writeNumber(&builder, 8, "channels", int64(audio.Channels))
		writeNumber(&builder, 8, "samplingrate", int64(audio.SamplingRate))
		writeValue(&builder, 8, "default", audio.Default)
		writeValue(&builder, 8, "forced", audio.Forced)
		builder.WriteString("      </audio>\n")
	}
	for _, subtitle := range details.Subtitles {
		builder.WriteString("      <subtitle>\n")
		writeValue(&builder, 8, "codec", subtitle.Codec)
		writeValue(&builder, 8, "micodec", subtitle.CodecTag)
		writeValue(&builder, 8, "language", subtitle.Language)
		writeValue(&builder, 8, "title", subtitle.Title)
		writeValue(&builder, 8, "default", subtitle.Default)
		writeValue(&builder, 8, "forced", subtitle.Forced)
		writeValue(&builder, 8, "hearingimpaired", subtitle.HearingImpaired)
		writeValue(&builder, 8, "external", subtitle.External)
		builder.WriteString("      </subtitle>\n")
	}
	builder.WriteString("    </streamdetails>\n  </fileinfo>")
	return builder.String()
}

// writeValue 写入字符串元素；空值跳过（不写空标签，保持与刮削器输出一致）。
func writeValue(builder *strings.Builder, indent int, name, value string) {
	if strings.TrimSpace(value) == "" {
		return
	}
	var escaped bytes.Buffer
	_ = xml.EscapeText(&escaped, []byte(value))
	builder.WriteString(strings.Repeat(" ", indent))
	builder.WriteString("<" + name + ">" + escaped.String() + "</" + name + ">\n")
}

// writeNumber 写入整数元素；非正值跳过（0 会被误读为真实取值）。
func writeNumber(builder *strings.Builder, indent int, name string, value int64) {
	if value <= 0 {
		return
	}
	builder.WriteString(strings.Repeat(" ", indent))
	builder.WriteString("<" + name + ">" + strconv.FormatInt(value, 10) + "</" + name + ">\n")
}

// writeDecimal 写入小数元素（帧率保留 5 位，与 Metatube 的 29.97003 风格一致）。
func writeDecimal(builder *strings.Builder, indent int, name string, value float64) {
	if value <= 0 {
		return
	}
	builder.WriteString(strings.Repeat(" ", indent))
	builder.WriteString("<" + name + ">" + strconv.FormatFloat(value, 'f', 5, 64) + "</" + name + ">\n")
}

// writeFileAtomic 先写临时文件再改名，避免中途失败留下半截 NFO。
// rename 失败时要把临时文件删掉：媒体盘跨设备/权限异常会走到这条路径，
// 不清就会在媒体目录里持续堆积 *.nfo.tmp。
func writeFileAtomic(path string, content string) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(content), 0644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
