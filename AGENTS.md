# AGENTS.md — 编码红线

首次接手项目先读 [项目速读](<PROJECT-GUIDE.md>)，按任务导航定位实现和测试，不必通读仓库。
本文件作用于所有新增与改写的代码（含 AI 与人类提交者），只管编码方式；对外 HTTP 行为以 [API 契约](<API-CONTRACT.md>) 为准。

## 1. 防过度防御

边界/并发问题几乎不会发生，先讲清**概率与触发路径**，经用户确认后再加防护。
禁止为"理论上更稳"私自膨胀代码。

- 判"不会发生"必须落到证据：唯一写入点、构造器保证、真实调用链。给不出证据就是"可能发生"，按真实问题处理。
- 不写防御性 nil 检查（内部调用点的指针由构造处保证非空）、不写"以防万一"的锁/超时/重试、不写不可达分支的 `else`。
- 只有**不可信输入**（HTTP body/query/header、YAML、DB 行、远端响应、文件内容）才配防线。

## 2. 入口单次校验

外部数据只在**边界**校验一次，内部靠类型系统流转，禁止层层重复判断。

- 边界：handler 收 query/body、解析 YAML、读出 DB 行、读 NFO/远端响应。
- 过边界后即用具体类型（已解析的 int/time.Duration/枚举），内部不再判空、判范围、判枚举。
- 校验失败在边界返回错误；不要把"非法输入"静默兜底成默认值，也不要同一个约束在两层各写一遍。

## 3. 拒绝提前抽象

单次使用逻辑就近内联，不随意提前拆分无意义 helper。

- 出现第二个调用方再抽；一个调用点的 wrapper、只为"对称好看"的别名函数不写。
- 不建 `util`/`helpers` 杂物间；不留"以后可能用"的参数、接口或配置项。
- 抽出的函数必须承担一个可命名的职责，而不是把三行代码换个位置。

## 4. 控制复杂度

非必要不用 try/catch，能单函数清晰搞定的别硬拆。

- Go 等价物：不写 `panic`→`recover` 兜自家代码（只兜不可信输入驱动的解码类环节，且写明边界）；不在包装错误后原样 `return`；不写只做日志搬运的中间层。
- 一个函数能讲清就不拆；反过来，超过三层嵌套或需要滚动两屏才能读完的，拆的是职责而不是行数。
- 宁可一个 60 行、线性可读的函数，也不要五个互相猜测状态的 10 行函数。

## 与既有正确性边界的关系

[项目速读 §3](<PROJECT-GUIDE.md#3-不要破坏的边界>) 汇总的正确性边界是**已批准的既有约束**（NFO 写入互斥、
部分成功语义、缓存维度、单实例假设、出站校验、有界关闭等）。它们不适用第 1 条：无需重新确认，
也不得删除或弱化；本文件约束的是在此之上**新加**的东西。

## 提交前自检

1. `go build ./...`、`go vet ./...`、`go test ./...`；并发关键路径按需补 `-race`。
2. 逐条对照：新增的每个 nil 检查/重试/锁/helper，能否说出它防的那件事**怎么发生**？说不出来就是第 1 条违规。
3. 改动的函数数、新增的抽象层数是否与需求成比例。

## 5. 已批准的领域边界

以下约束已经由项目需求和回归测试确认；修改相关代码时先保持它们，不要为了“统一”而削弱：

- **媒体库多根目录**：`libraries.path` 仍是首根目录兼容字段，完整根目录在 `library_paths`；根目录必须是规范化绝对目录，拒绝重复、父子/符号链接重叠、跨库冲突。更新库路径只改配置，不隐式启动扫描；任一根目录不可用或枚举不完整时不得执行缺失清理。
- **同目录 STRM 多版本**：版本组只认同目录的无标文件、`-C`、`-UC`、`-U` 和 ` - 标签` 白名单形态，以及番号目录内的大写 `V` 紧跟数字形态（如 `ABC-175/ABC-175V.strm`，不含 `-V`），不猜并列目录，也不把 `-CD数字` 混入版本组。影片 ID、用户数据、播放历史和手工元数据必须在默认源切换或源替换后保持；源 ID 必须绑定路径，删除源不能把旧 ID 偷换给另一源。
- **版本派生标签**：C/UC/U 是影片级事实，分别对应 `中文字幕`、`中文无码`、`无码破解`；只从实际存在且可播放的版本派生，不能靠默认源选择或修改共享 NFO/公共海报制造标签。`GET /Tags` 的特殊标签只列实际存在者，并按固定顺序置前。
- **刮削写入与索引发布**：NFO 是磁盘真源。NFO 写入成功后可逐项刷新索引并将 `pending` 转为 `success`；图片失败、刷新失败、取消和部分成功必须分别表达，不能把“文件已写入”伪装成“索引已确认”。NFO gate、任务互斥、脱敏错误和有界关闭不能绕过。
- **兼容接口**：根路径和 `/emby` 都必须保持兼容；`MediaSourceId`、`ParentId`、用户授权、缓存维度、状态枚举和错误码以 `API-CONTRACT.md` 与契约测试为准。

## 6. 外部代码审查交接清单

如果交给另一模型（例如 `gpt-6.3-astra`）做审查，优先按以下顺序给它代码、契约和测试，不要求它先通读全仓库：

1. **P0 扫描与身份**：`internal/scanner/incremental.go`、`internal/scanner/scanner.go`、`internal/store/scan_state.go`、`internal/store/store.go`。重点看多根联合 inventory、版本组稳定身份、默认源选择、受保护旧行、部分成功和不完整扫描时的删除边界。
2. **P0 多根路径与数据库基线**：[库路径](<internal/store/library_paths.go>)、[基线校验](<internal/store/schema.go>)、[schema 29](<internal/store/schema_v29.sql>)、[后台库管理](<internal/server/admin.go>)、[客户端媒体库](<internal/server/library.go>)。重点看路径规范化/重叠校验、事务原子性、拒绝非基线库不改写数据、版本与缓存失效、`libraries.path` 兼容性及库封面首根语义。
3. **P0 刮削发布链路**：`internal/server/scrape.go`、`internal/server/scrape_stream.go`、`internal/scraper/run.go`、`internal/scraper/apply.go`、`internal/scanner/scrape_refresh.go`、`internal/store/scrape_refresh.go`。重点看逐项 `pending→success`、NFO gate、取消、刷新失败继续处理、错误脱敏和任务终态是否一致。
4. **P0 Emby 可见性与播放**：`internal/server/library.go`、`internal/server/media.go`、`internal/store/entity_scope.go` 及相关缓存。重点看授权过滤、`ParentId`、`MediaSources`/`PlaybackInfo`/流选择、稳定源 ID、版本标签筛选和缓存隔离。
5. **P1 文件与后台 UI**：`internal/nfo/path.go`、`internal/server/artwork.go`、`internal/server/sprites.go`、`internal/server/subtitle_marks.go`、`internal/server/web/app.js`。重点看共享 NFO/海报写入目标、根目录归属、SSE 断线回退轮询、重复提交和前端状态误报。

审查报告至少应按 **正确性、数据丢失风险、兼容性、并发/生命周期、性能、测试缺口** 分类，并给出 `file:line`、触发路径和最小复现。不要把“可以更抽象”或“理论上更防御”当成缺陷。
