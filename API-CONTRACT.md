# 对外 API 契约（v2 起）

> 范围：本服务对 Emby 客户端与脚本暴露的 HTTP 接口。同一主版本内**只增不改**：
> 已发布的路径、状态码、JSON 字段语义不破坏；新增字段/端点/可选参数不视为破坏性变更。
> 架构、实现定位与验证入口见 [项目速读](<PROJECT-GUIDE.md>)。
> 本文件由契约测试 `internal/server/api_contract_test.go` 守门；改路由/错误信封必须同批更新本文件。

## 1. 基路径

- Emby 兼容端点同时注册在两处：根路径（`/Users/...`）与 `/emby` 前缀（`/emby/Users/...`）。
- 管理端点固定在 `/api/admin/*`；初始化/健康检查/登录状态在 `/api/*` 与 `/healthz`。
- 未注册路径统一 404 `{"error":"not found","code":"NOT_FOUND"}`，且带 `Cache-Control: no-store`。

## 1.1 数据库版本边界（v3.0.0）

- v3.0.0 直接打开 v2.4.0 基线数据库（SQLite schema 29）；新数据库用同一结构一次性初始化，不执行历史迁移。
- 缺少 `schema_migrations`、账本不完整或不匹配、结构漂移的现有数据库会被拒绝，不会尝试修改或修复；更早的库请先用 v2.4.0 在备份副本上完成迁移。
- 该数据边界只针对本项目自己的 SQLite 数据；Emby 兼容路由、根路径与 `/emby` 前缀、小写变体、字段和鉴权契约继续保留。
- 初始化管理员只写 `users`，不再双写 `administrators`，旧表和旧行不删除。外部写入且 `stable_id` 为 NULL 或空串的 API 密钥不再认证（401）、列出或回填；管理员按该密钥删除或带有效前置条件轮转时返回 404。已有稳定 ID 的密钥仍可按 Emby 约定定位、轮转或撤销。

## 2. 认证


| 载体 | 用途 |
|---|---|
| `X-Emby-Token` / `X-MediaBrowser-Token` 请求头 | Emby 客户端会话 token |
| `X-Emby-Authorization` / `Authorization` 中的 `Token=` | 兼容部分客户端的鉴权头 |
| `api_key` / `ApiKey` / `X-Emby-Token` 查询参数 | 脚本/播放 URL 携带 |
| Emby API 密钥 | 只用于已注册的 Emby 兼容接口（根路径、`/emby` 前缀及已注册的小写变体；不是任意 `/emby/*`）；访问已注册的 `/api/*`、`/admin`、`/healthz` 一律 `403 API_KEY_SCOPE`；未实现路径仍为 `404` + `no-store` |

- 图片端点（`/Items/:id/Images/*`、刮削图片代理）保持匿名，以兼容浏览器 `<img>` 与客户端图片缓存。
- 流端点（`/Videos/:id/stream`）必须鉴权：302 直拉真实地址，未鉴权可凭据外泄。
- WebSocket 握手（`GET /embywebsocket`、`GET /emby/embywebsocket`）沿用同一认证：凭据可走 `api_key` / `ApiKey` 查询参数、`X-Emby-Token` 等请求头；`deviceId` 为协议兼容参数，不参与会话绑定。API 密钥 scope 同样允许这两个路径。

## 3. 错误信封

所有错误响应为 JSON：

```json
{"error": "human readable", "code": "STABLE_CODE", "retryable": true}
```

- `error` 是人类可读文本，措辞可随版本微调；**`code` 是稳定契约字段**，客户端应按 `code` 分支。
- `retryable` 仅在可重试错误（503/429）出现。
- 错误响应不带缓存（`Cache-Control: no-store`）。

| HTTP | code | 语义 |
|---|---|---|
| 400 | `INVALID_REQUEST` | 通用参数/请求体不合法（批次 74 覆盖 `/api/*`，批次 76 覆盖 Emby 兼容端点） |
| 400 | `IDEMPOTENCY_KEY_TOO_LONG` | 幂等键超过 128 字符 |
| 428 | `SCHEDULED_PRECONDITION_REQUIRED` | 条件更新缺前置 |
| 412 | `SCHEDULED_CONFIG_CHANGED` | 计划任务并发修改 |
| 401 | `AUTH_INVALID` | 凭据缺失/无效/过期 |
| 403 | `ADMIN_REQUIRED` | 非管理员访问管理端点 |
| 403 | `SETUP_CODE_INVALID` | 初始化验证码错误 |
| 403 | `INIT_SOURCE_DENIED` | 初始化来源不在白名单 |
| 404 | `NOT_FOUND` / `TASK_NOT_FOUND` | 资源或任务不存在 |
| 409 | `CONFLICT` | 通用状态冲突（资源被占用/重复操作） |
| 409 | `SCAN_BUSY` | 扫描进行中 |
| 409 | `PLAYBACK_SESSION_MOVIE_CONFLICT` | 同一用户的 PlaySessionId 已绑定其他影片；start/progress/stopped 均拒绝且零写入，不重绑会话 |
| 409 | `NFO_CHANGED` | 手工编辑与磁盘 NFO 冲突 |
| 413 | `BODY_TOO_LARGE` | 请求体超过端点预算 |
| 429 | `AUTH_RATE_LIMITED` | 登录/初始化失败过多 |
| 429 | `TASK_CAPACITY` | 异步任务表已满 |
| 503 | `AUTH_UNAVAILABLE` | 凭据存储不可用（可重试） |
| 503 | `UNAVAILABLE` | 通用服务不可用（可重试） |
| 502 | `UPSTREAM_UNAVAILABLE` | 播放源/上游不可用 |
| 428 | `PRECONDITION_REQUIRED` | 实例尚未初始化 |
| 415 | `UNSUPPORTED_MEDIA_TYPE` | 上传/请求类型不支持 |
| 500 | `INTERNAL` | 未归类内部错误（不回显内部细节） |
| 500 | `ITEM_DATA_UNAVAILABLE` | 列表/详情读取用户数据或演员失败，宁可整体失败也不回填空数据（`internal/server/item_associations.go`） |

自批次 74 起，`/api/*` 的 400/404/409/428/500/502/503 都由统一 helper 补通用 `code`（`INVALID_REQUEST` / `NOT_FOUND` / `CONFLICT` / `PRECONDITION_REQUIRED` / `INTERNAL` / `UPSTREAM_UNAVAILABLE` / `UNAVAILABLE`），端点有更精确语义时保留专用 `code`（如 `SCAN_BUSY`）。

自批次 76 起 Emby 兼容端点的错误也统一带 `code`（详情/列表读失败 500、播放上报 400、各类 404 均由 `apiError` 输出）。
唯一例外：图片端点的未知 kind 返回 `404` **空 body**（浏览器 `<img>` 不需要 JSON），契约测试 `TestEmbyCompat` 固定该行为。

## 4. 稳定字段（Emby 浏览主链路）

| 端点组 | 方法/路径 | 契约要点 |
|---|---|---|
| 认证 | `POST /Users/AuthenticateByName` | 返回 `AccessToken`、`User.Id/Name`；失败 401 `AUTH_INVALID` |
| 系统 | `GET /System/Info/Public`、`GET|HEAD /System/Ping` | 无需鉴权；严格按文档 `PublicSystemInfo` 七字段（`LocalAddress`/`LocalAddresses`/`WanAddress`/`RemoteAddresses`/`ServerName`/`Version`/`Id`），不再输出私有的 `ProductName` |
| 用户 | `GET /Users/Me`、`GET /Users/Public` | `/Users/Me` 返回当前认证用户；`/Users/Public` 恒返回空数组（不公开用户列表） |
| 视图 | `GET /Users/:uid/Views` | 库 `Id/Name/CollectionType` |
| 列表 | `GET /Users/:uid/Items`、`GET /Items` | `Items`、`TotalRecordCount`；排序/筛选参数为可选增量 |
| 详情 | `GET /Items/:id`、`GET /Users/:uid/Items/:id` | `Id/Name/Type/ImageTags/UserData/MediaSources` |
| 所属合集 | `GET /Items/:id/Collections`、`GET /Users/:uid/Items/:id/Collections` | 返回包含该影片的 `BoxSet` 列表（`Items`/`TotalRecordCount`）；无合集为空数组 |
| 图片 | `GET|HEAD /Items/:id/Images/:kind[/:index]` | 匿名；ETag/缓存头有效；`CacheTag` 变化即换图；带 `maxWidth`/`maxHeight` 时按档位**向下**对齐（响应永不超过请求上限），同一输入只编码一次；缺省画质 90（对齐文档 ImageService）；查询参数 `tag` 等于当前 ImageTag 时返回 `public, max-age=31536000, immutable`（强缓存），否则按天过期 + `must-revalidate` |
| 播放信息 | `GET|POST /Items/:id/PlaybackInfo` | `MediaSources` 默认主源在前（同目录多版本见 §4.23），`DirectPlay/DirectStream=true`、`Transcoding=false`；响应按文档 `PlaybackInfoResponse` 出 `MediaSources`/`PlaySessionId`/`ErrorCode`（成功路径 `ErrorCode` 为空串）；可选 `MediaSourceId` 选中单个源 |
| 播放上报 | `POST /Sessions/Playing`、`/Progress`、`/Stopped`、`/Playing/Ping` | **200**（无响应体）；文档 PlaystateService 对这组端点写 200；计数由会话+序号保证幂等 |
| 续播 | `GET /Users/:uid/Items/Resume` | `UserData.PlaybackPositionTicks` 有效 |
| 用户数据 | `POST|DELETE /Users/:uid/PlayedItems/:id`、`FavoriteItems/:id`、`Items/:id/Rating` | 返回 200 及更新后的 `UserData`；评分用查询参数 `Likes=true|false`（与文档 UserLibraryService 一致）；`UserData` 按文档 `UserItemDataDto` 输出 `Rating`（赞=10/踩=1/未评=0）、`UnplayedItemCount`（单部影片恒 0）、`Key`（等于 `ItemId`）与 `ItemId`/`ServerId`；`Likes` 作为 3.x 兼容字段保留（赞/踩输出 true/false，未评分时不出现） |
| 流 | `GET|HEAD /Videos/:id/stream`（含 `.ext`） | 302 直拉真实地址；可选 `MediaSourceId` 选择同目录版本（§4.23），显式非法/跨影片/已删除 ID 404 不回退；失败 404 `NOT_FOUND` / 415 `UNSUPPORTED_MEDIA_TYPE` |

自批次 91 起，影片/列表项在 `Collection` 非空时输出 `CollectionIds: ["boxset:<base64url(name)>"]`（Emby 客户端据此渲染“所属合集”）。

`GET /Users/:uid/Items` 与 `GET /Items` 的纯文件夹查询（`IncludeItemTypes=Folder`）：

- 根上下文（省略 `ParentId` 或为 `0`）返回当前用户可见的媒体库文件夹，与 `/Users/:uid/Views` 共用 DTO：保持外部 `Id`、`Type=CollectionFolder`、`IsFolder=true`、`CollectionType` 和用户数据；有可见且达到合集最低影片数的合集时包含 `Id=boxsets` 的合集媒体库视图。不改成 `Type=Folder`，不暴露磁盘路径。
- 现有目录模型为扁平媒体库视图，不索引物理子目录；`Recursive=true/false` 均返回上述视图。指定某个媒体库、合集或其它非根 `ParentId` 时返回空列表，不回退为全库查询。
- 响应为 `{Items:[],TotalRecordCount,StartIndex}`；`Items` 恒为数组，计数为筛选后、分页前总数。沿用列表的 `StartIndex` / `Limit` 归一化规则；按名称排序（`SortBy=SortName` / `Name`），`SortOrder=Descending` 反序。支持大小写不敏感的 `SearchTerm`、精确外部 `Ids`（逗号分隔或重复参数）；`ExcludeItemTypes=Folder` 或 `CollectionFolder` 排除这些视图。
- `Filters` 的逗号分隔项含 `IsFavorite`（大小写不敏感）时按文件夹自身 `UserData.IsFavorite` 筛选后再分页。当前媒体库及合集入口没有收藏存储、DTO 均为未收藏，因此结果为空数组、总数为 0；不以库内影片的收藏状态替代文件夹收藏。
- 混合 `Folder,Movie` / `Folder,BoxSet` / `Folder,Genre` 等查询保持现有影片、合集或实体分支优先，不增加混合类型并集。单独不支持的类型（如 `Series` / `Episode`）仍为空列表。认证、用户路径校验和媒体库授权不变，根路径与 `/emby` 前缀等价。

合集父级查询（批次 111）：`ParentId=boxsets` 表示「合集」文件夹本身，客户端按影片类型递归请求（首页合集栏即 `IncludeItemTypes=Movie,Series...&Recursive=true`）时返回当前用户可见的成功/手动成员的合集列表（真实 `BoxSet`，`IsFolder=true`、稳定合集 ID、可见成员 `ChildCount`），不把合集伪装成影片、也不退化成单部影片，并应用合集最低影片数。沿用合集列表的 `SearchTerm`、`Ids`（合集 ID）、`ExcludeItemTypes=BoxSet`、标题排序与分页；`ListItemIds` 仍按成员归属解析合集。省略 `Recursive` 的纯 Movie/Video 查询返回空列表；纯不支持类型（如 `Series`）同样为空。钻取具体合集（`ParentId=boxset:<名>`）仍返回成员影片并沿用影片筛选、排序、`Fields` 和用户数据。`Latest?ParentId=boxsets&GroupItems=true` 的聚合语义见下文，保持不变。上述规则适用于两种列表路径及 `/emby` 前缀。

列表参数兼容边界（批次 107）：

- 影片列表（根、媒体库、合集成员）的 `Filters` 支持大小写不敏感的 `IsFavorite`、`IsUnplayed`、`IsPlayed`，多个条件取交集。已看要求当前用户 `userdata.played=1`；未看包含尚无该用户记录的影片。过滤在 SQL 计数与分页前执行，`TotalRecordCount` 为筛选后总数；同时指定已看和未看得到空列表。不将影片个人状态规则套用于文件夹收藏或跨用户查询。
- 影片列表（含合集成员）支持逗号分隔的多键 `SortBy`，依次用于同值时的次级排序；单个 `SortOrder=Descending` 应用于所有请求键，最后恒以影片 `id ASC` 稳定分页。`SortName` 使用非空 `sortname`，为空回退 `title`；`DateCreated` 使用 `created_at`，不以自增 ID 近似时间。扁平 Movie 没有子内容新增时间，`DateLastContentAdded` 明确按 `created_at` 处理。`Year` / `ProductionYear`、`Date`、`CommunityRating` 保留对应年/首映日期/评分排序；未知键仅按标题排序，绝不插入原始 SQL。合集、Folder、流派/标签/制片商/演员实体列表仍只按名称排序，但支持 `SortOrder=Descending`，且先排序再分页；实体缓存区分排序方向。
- `Items` 影片列表及 `Resume` 共用可选 `Fields`：`MediaSources`、`DateCreated`（同时含 `DateModified`）、`Path`、`Size`、顶层 `MediaStreams`、`PrimaryImageAspectRatio`（有海报时）。`Size` 来自 NFO 探测数据，无来源不伪造；`Size` / `MediaStreams` 可独立请求，无需同时请求 `MediaSources`。`MediaSources` 仍附带已知的 `Bitrate/Container/Size`；同目录多版本时 `Fields=MediaSources` 返回默认源在前加各备用源，顶层 `MediaStreams`/`Size`/`Container`/`Bitrate` 仍取默认源（§4.23）。不请求可选字段时不新增它们；影片详情既有的默认字段不受影响。列表缓存包含完整 Fields 身份，流地址凭据只在发送当前会话响应时附加，不进入共享 DTO 缓存。
- 条目列表/详情（含 `Resume`、Views、Folder、合集及实体列表）支持 `EnableImageTypes` 与 `ImageTypeLimit` 的 JSON 图片元数据筛选。`EnableImageTypes` 为大小写不敏感的逗号列表，未给或空值保留全部类型；只保留所选类型的 `ImageTags`，不选 `Backdrop` 时背景图数组为空。`ImageTypeLimit` 缺省不限制，非负整数按每种类型限制数量（单值标签至多一张，背景图按原索引顺序截断），0 清空图片标签/背景数组；空值、负数、非法数字或溢出返回 400。背景首图标签与数组首项保持一致。筛选仅作用于解码后的响应副本，不污染共享缓存、不改变图片字节端点或重新编号图片。

查询用户、父级与实体搜索（批次 108）：

- `GET /Items`、`GET /Genres`、`GET /Shows/NextUp`、`GET /Items/Counts` 的可选 `UserId` 省略时使用当前认证用户；给出时必须为其本人数字 ID，不再硬编码为 1。其它用户或非法 ID 返回 404；管理员也不通过这些查询参数代查其它用户，媒体库授权与个人数据隔离不变。
- `Items`、`Genres`、`Users/:uid/Items/Latest` 共用父级范围解析：省略/`0` 表示根，正数媒体库外部 ID（兼容旧内部 ID）表示指定库，`boxsets` 表示所有非空合集成员，`boxset:<base64url(name)>`（兼容旧明文 ID）表示具体合集。未知字符串、负数、外部 ID 恰为基数（映射为内部 0）及空合集 ID 不得退回全库，而是返回空结果。
- `Latest` 在授权和父级范围内按原有入库 ID 倒序取页，合集范围在 SQL 分页前生效，包含单片合集成员，不受 BoxSet 展示阈值影响。成功响应恒为裸数组（包括未知父级、无授权库及无匹配成员时的 `[]`），不改成 `Items` 包装。既有可选 Fields/图片参数行为保留。
- 流派/标签/制片商/演员实体列表（含 `/Genres`）支持首尾去空白、大小写不敏感的 `SearchTerm` 名称包含匹配：先限定可见库及父级，再过滤、排序、分页和计数。缓存包含规范化搜索词、排序方向及既有用户/授权/父级/分页维度，不让不同搜索结果串缓存。
- 新媒体类型能力尚未扩展；未实现参数不能视为完整 Emby 语义承诺。
- `GET /Items/Counts` 的 `ItemCount` 按当前可见已索引 Movie 与可展示 BoxSet 之和统计，不把未支持的虚构类型计数混入；可见库和用户隔离与 `MovieCount` / `BoxSetCount` 口径一致。

续播父级范围（批次 109）：

- `GET /Users/:uid/Items/Resume`（含 `/emby`）采用上述相同的 `ParentId` 解析规则。根、省略与 `0` 保留原有全可见库行为；指定库、具体合集或 `boxsets` 时在 SQL 计数/分页前限定范围，并与当前用户的可见库相交；未知/非法父级、未授权库及无匹配内容均返回空 QueryResult，保持请求的 `StartIndex`，不退回全库。
- 仍仅包含本人有正播放进度且未隐藏的可见已索引影片；不混入其它用户的进度。合集成员不受 BoxSet 展示阈值限制。保持原有 `title,id` 排序、`Fields`/图片参数、用户数据及包装响应形状，`TotalRecordCount` 为父级和授权筛选后、分页前总数。

影片精确 ID 与类型排除（批次 110）：

- `GET /Items`、`GET /Users/:uid/Items` 的影片分支支持 `Ids`：逗号分隔或重复参数均可，空白、重复及非法值不阻止合法正数匹配；显式出现但无合法 ID 时返回空结果，省略时不增加该过滤。过滤在计数和分页前与父级、可见库、状态及既有影片条件相交；响应顺序继续遵循现有排序与分页。
- 影片分支支持大小写不敏感的 `ExcludeItemTypes=Movie` 或 `Video` 排除存储的影片。BoxSet、Folder 和实体分支的既有类型排除行为不变，不把未支持类型伪装为影片。

首页合集及请求日志兼容补齐（2026-11-11）：

- `Users/:uid/Items/Latest?ParentId=boxsets&GroupItems=true` 返回真实去重的 `BoxSet` 裸数组（`IsFolder=true`、稳定合集 ID、可见成员 `ChildCount`）。先按当前用户可见的成功/手动成员聚合并应用合集最低影片数，再按最新成员入库 ID 倒序排序，最后应用 `Limit`；新成员无海报不影响排序。省略或关闭 `GroupItems` 时仍返回包含单片合集成员的 Movie 裸数组；不改变递归影片查询。`GroupItems` 在此范围内必须为单个合法布尔值，非法/空值返回 400。
- `Items` 影片分支（含具体合集和递归合集成员）增加 `PremiereDate` 首映日期排序别名，以及在计数/分页之前执行的 `ImageTypes` 过滤：类型间 OR；`Primary` 对应已索引海报路径，`Thumb` 对应宽图并回退海报，`Backdrop` 对应主背景或额外背景路径。只检查索引元数据，不检查磁盘；`Banner` 和未知类型不匹配。不与只裁剪响应元数据的 `EnableImageTypes` 混淆。
- `HasTmdbId` 是单个可选布尔值，非法/空值返回 400。目前没有真实 TMDB ID 存储来源，因此 `true` 无匹配、`false` 不增加过滤；绝不把 MetaTube ID 当成 TMDB ID。这不等于已实现 TMDB 元数据导入。
- 条目响应支持单个布尔参数 `EnableUserData`、`EnableTotalRecordCount`：省略/true 保留既有字段，false 分别省略条目 `UserData` / QueryResult `TotalRecordCount`，不改变数组包装、`StartIndex` 或筛选结果。非法/空值返回 400。仅修改响应副本，不污染缓存；省略计数字段不承诺跳过底层计数查询。
- `Similar` 支持与影片列表相同的可选 `Fields`，缓存区分 Fields，流 URL 凭据在发送响应时附加；无真实探测数据时不伪造 `Size`。`Similar` / `PlaybackInfo` 的可选查询 `UserId`、POST PlaybackInfo JSON 的可选字符串 `UserId` 必须是当前认证用户本人，否则 404。POST 允许空 body；畸形 JSON、错误字段类型及多段 JSON 返回 400。仍仅支持直放/直流，不承诺按 `DeviceProfile`、码率或转码请求协商媒体源。
- BIF 按 NFO 同目录、同基名保存，例如 `abc-123.nfo` 对应 `abc-123.bif`；雪碧图 JPEG 与清单仍在数据库旁的 `video-previews`，该目录不再作为 BIF 的最终保存位置。HTTP 的 `index.bif` 路径保持不变，不代表磁盘文件名。v3.0.0 不再读取或自动迁移 `video-previews/<movie>/<generation>/index.bif`；发现旧布局时要求显式覆盖重建。
- PlaybackInfo 成功响应保持 `MediaSources` / `PlaySessionId` / `ErrorCode`，不虚构 BIF URL 或 `Has...` 标记。预览由独立鉴权的 `GET /Items/:id/ThumbnailSet?Width=320` 和 `GET|HEAD /Videos/:id/index.bif?Width=320` 提供；无产物时预览 404 不妨碍 PlaybackInfo 成功。回归测试验证有产物时 ThumbnailSet 非空后可获取有效 BIF，但不代表所有客户端平台/版本都会发起该发现序列。

影片搜索的 FTS 与实体索引（批次 114）：

- `SearchTerm` 在长度 ≥3 时使用 FTS5 trigram 索引（`movies_fts`，列 `title/original_title/number`）做子串短语匹配；短于 3 个符（0–2）回落到 `LIKE '%t%'`，保持既有短词行为。引号按 FTS 短语转义，查询不注入 SQL。`movies` 的插入/标题/原标题/番号更新/删除由触发器保持 FTS 同步；基线已包含该索引；`validateSchema` 跳过 FTS 影子表的自带索引以免误报漂移。
- `genres/tags/studios` 过滤改走既有规范化表 `movie_features` 的 `EXISTS (kind=?, value=?)` 等值匹配（`idx_movie_features_lookup`），不再对 `movies` 的 JSON 文本做 `LIKE '%"value"%'`。多值逗号/竖线 OR 语义与既有 `splitTerms` 一致；未知类型仍走原 JSON 兜底。

管理端点（`/api/admin/*`）是后台契约，供本仓库 Web 前端与脚本使用；清单见 `internal/server/server.go` 的 `routes()`，不在 Emby 兼容承诺内。

### 4.1 多用户管理面（批次 86 起）

- `GET /api/admin/users` → `{"users":[{id,name,is_admin,created_at,last_login_at,library_ids}],"total":n}`；不返回密码哈希。
- 扫描结果新增可选 `auto_scrape:{status,candidate_count,task_id?,error?}`：按库开关默认关闭；状态 `disabled|no_candidates|not_configured|busy|running|unavailable`。这是扫描响应的不可变交接快照；`status="running"` 与 `task_id` 表示独立的 `scan_discovery` 子任务已登记，不代表其最终结果。用 `GET /api/admin/tasks/:id` 查询该 `task_id` 的终态，刮削任务细项仍见 `/api/admin/scrape/progress` / SSE；进度 `kind="scan_discovery"` 且 `scan_task_id` 指回发起扫描。子任务失败由其任务状态及既有刮削进度 `failures/error/index_refresh_failed` 展示。开关出现在 `GET /api/admin/libraries` 每项的 `auto_scrape_new`，默认 `false`，通过认证管理员的 `GET/PUT /api/admin/libraries/:id/auto-scrape` 查询/更新（PUT body `{"enabled":true|false}`）。仅实际入库扫描触发：异步扫描及定时扫描；重建索引与刮削后的索引刷新不触发。候选必须是本轮扫描组事务首次插入且当前仍 `pending`、无已登记 NFO 的精确影片 ID；同轮已成功提交的候选即使后续库扫描失败仍可运行，未提交/失败组不纳入。扫描时发现已有但不可读的 NFO 有独立备注并明确排除；运行前再次检查 sidecar，避免覆盖扫描之后出现的 NFO。只刮削精确 ID，不查询历史积压、不自动重试，配置 `overwrite=false`。
- `POST /api/admin/users` → 201；`PUT /api/admin/users/:id`、`PUT /api/admin/users/:id/libraries`、`DELETE /api/admin/users/:id`（删除当前账户 400）。
- `GET /api/admin/login-events?user_id=&start=&limit=&ip=&result=` → 登录审计分页（批次 1110）：`start` 默认 0，`limit` 默认 20、范围 1–100；`user_id`/`start` 必须为非负整数，分页参数只允许单值，显式空值、非法格式、溢出或越界返回 400；`ip` 为 IPv4/IPv6 精确匹配（不支持模糊/CIDR，非法 400），`result` 取 `all|success|failed`。响应 `{"events":[…],"total":n}`，`total` 是筛选后的匹配总数，翻页直接使用。失败登录 `user_id=0`，不归因具体账户。
- `GET /api/admin/playback-events?user_id=&start=&limit=` → 播放记录合并视图（批次 1110）：同一 `(user_id, movie_id)` 只保留一行，`play_count` 是不同播放会话数（`COUNT(DISTINCT session_key)`），`last_at/position_ticks/last_kind` 取该组合 id 最大的事件；按最近播放倒序，`start` 默认 0、`limit` 默认 20、范围 1–100；分页参数与登录审计相同，非法、空值、重复或越界返回 400。响应 `{"items":[…],"total":n}`。不提供逐次明细；`position_ticks` 由前端按 10,000,000 ticks/秒显示，没有总时长就不算百分比。`movie_title`/`user_name` 为快照，用户删除后仍保留（`user_name` 为空）。当前可见影片有已索引的主海报时，行内附 `has_poster: true`，否则省略；不返回封面的本地路径。后台可用 `movie_id` 请求既有的 `/emby/Items/{id}/Images/Primary` 缩略图。
- `POST /api/auth/password`（需登录）→ 204，改密后撤销该账户全部会话；改密前已通过密码验证但尚未签发的登录请求也不能再产生有效会话。
- `POST /api/auth/logout`（需登录）→ 204，仅撤销当前登录 token；其他设备的登录会话及 API 密钥不受影响。Emby 兼容入口 `POST /Sessions/Logout` 保留，按文档返回 **200**。
- `POST /Users/AuthenticateByName` 支持 JSON 和表单登录。v3 发布构建使用 `-tags=nomsgpack`，不再专用解码 `application/msgpack` 或 `application/x-msgpack`。成功响应按文档 `AuthenticationResult` 输出 `AccessToken`/`ServerId`/`User`/**`SessionInfo`**。`SessionInfo.Id` 每次登录新签发（本服务不维护设备会话表，客户端只把它当本地标签）；`Client`/`DeviceName`/`DeviceId`/`ApplicationVersion` 回显请求头 `X-Emby-Authorization` 中声明的值，缺失时回落默认值。
- 可见性（批次 87 起强制）：媒体库按用户授权（`user_libraries`，默认无授权）；未授权库的列表为空、详情/PlaybackInfo/流/代理/播放 404；管理员不受限。Suggestions 与实体聚合也必须限定可见库，实体缓存按授权范围隔离；Images JSON 清单、AdditionalParts、Similar 源影片及个人状态写入遵守同样的对象授权。Emby 数据只认本人；仅图片字节端点保持匿名（已批准兼容边界）。

### 4.2 独立翻译（管理面）

- `POST /api/admin/translate/run` → 202，返回进度快照（含 `task_id`、`running`、`kind`、`total/done/success/skipped/failed`）。202 仅表示任务已接收，非翻译或索引刷新已成功。
- 请求：`movie_ids` 为最多 1000 个正数影片 ID（去重）；或用 `library_id` 选择单库，省略/0 表示全库。两种范围互斥；显式空数组/null 不代表全库。`fields` 省略默认 `["title"]`，只允许 `title`、`plot`，显式空/null 或未知字段为 400。`limit` 为 0（不限）或 1–100000。
- `GET /api/admin/translate/status` → 当前/最近一次翻译进度；可用 `?task_id=正整数` 限定任务，不匹配最近任务返回 404，非法 ID 返回 400。`POST /api/admin/translate/cancel` → 200 请求取消，可带 `{"task_id":正整数}`；必须匹配当前运行任务，否则 409 且不取消其他任务。空请求体或 `{}` 兼容取消当前任务。两者均要求管理员，响应不缓存。并发翻译或其他 NFO 写任务占用时启动返回 409，不隐式排队。
- 复用既有翻译服务配置，不需要 MetaTube；不重新刮削或下载图片。标题输入为 NFO `originaltitle`，简介输入为当前 `plot`；保留原始标题，尊重字段锁，只局部提交所选字段，提交前检测相关文本及锁是否变化。无有效源/缺 NFO 的影片跳过，服务失败不写回；NFO 已保存但索引失败单独报告，取消不撤销已完成项。
- 应用内计划任务新增 `type: "translate"`，`params` 支持 `library_id`、`fields`、`limit`，不支持持久化 `movie_ids`。定时及立即运行与手动入口共享执行边界；原有 ETag 条件修改与未知参数保留契约不变。任务定义持久化，执行状态仅在进程内，重启不恢复、不补跑。

### 4.3 安全运维与多目标通知（R1/R3/R4/R5）

以下端点均要求管理员**交互会话**（Emby API 密钥已被限制在兼容接口，不能调用管理面）；错误信封见 §3，凭据入口超限统一 `429 AUTH_RATE_LIMITED` + 正整数 `Retry-After`。

| 端点 | 契约要点 |
|---|---|
| `POST /Users/AuthenticateByName`（及 `/emby` 别名）、`POST /api/auth/initialize`、`POST /api/auth/password` | 共用进程内防爆破 guard：IP/全局令牌桶、bcrypt 槽、IP/账号/组合失败预留；成功仅在凭据提交后清账号与组合历史，不清 IP 历史。凭据请求体上限 8192 字节（超出 `413 AUTH_BODY_TOO_LARGE`）。 |
| `GET /api/admin/security/auth-limits` | 只读快照：`backend:"memory"`、配置上限、计数（`rejected_*`、`overflow` 等）与 IP/账号失败键摘要；不返回密码/token。 |
| `POST /api/admin/security/unlock` | body `{target_type:"account"\|"ip",value,reason,current_password}`；需当前管理员密码再认证。成功 `200 {"unlocked":true}`；再认证失败 `401 AUTH_REVERIFY_FAILED`。 |
| `GET /api/admin/logs/disk?kind=app&limit=200&after=<cursor>` | 历史结构化磁盘 app 日志接口：`kind` 仅 `app`；`after`/`before` 互斥；`limit` 1–500；响应含 `items[{id,time,level,message}]`、`next_after`/`next_before`/`has_more`/`reset`/`gap`，`message` 已脱敏；非法游标 `400`、目录不可用 `503 LOGS_UNAVAILABLE`。旧 ring 接口 `GET /api/admin/logs` 保持不变。 |
| `GET /api/admin/logs/stream?kind=app\|request&after=<cursor>` | 管理员交互会话专用原始日志 SSE（`fetch` 携带 `X-Emby-Token`），`Cache-Control: no-store`。`event: logs` 的 JSON 数据包含 `kind/text/cursor/reset/gap/has_more`，`id` 为续读游标；`text` 保留文件原文，不解析或脱敏。首次读取文件尾部，重连使用 `after` 补读；轮转或清理导致无法连续读取时明确 `reset/gap`，不承诺永久历史。流内错误通过 `event: error` 返回稳定 `code` 并结束；建立流前的错误仍遵守 JSON 错误信封。 |
| `POST /api/admin/apikeys/:key/rotate` | `:key` 为稳定 ID `ak_<32hex>`；必须 `If-Match: "ak-<stable_id>-<version>"`（缺失 428、格式非法 400、过期/并发 412）；body `{reason}`（不再要求当前密码，2026-11-10 起）；成功 200 一次返回新明文 `key`（`Cache-Control: no-store`），旧 key 立即失效；`403`/`404`/`412`/`428`/`503` 分类见实现。 |
| `GET/PUT /api/admin/image-cache/settings`、`POST /api/admin/image-cache/trim` | 缩略图变体目录（`image_cache`）的运行期容量上限：`GET` 返回 `{dir,enabled,max_bytes,used_bytes,files,max_allowed_bytes,config_etag}`（`max_bytes=0` 表示不限制，`used_bytes`/`files` 为变体目录快照，不含临时文件）。`PUT` body `{max_bytes}`（0–64 GiB），必须 `If-Match: "ic1-<max_bytes>"`（缺 428、过期 412 `IMAGE_CACHE_SETTINGS_CHANGED`）；保存立即生效并按新上限清理，配置禁用时返回 `409 IMAGE_CACHE_DISABLED`。`trim` 立即清理过期/超限变体，返回 `{removed,freed_bytes,files,used_bytes,config_etag}`。变体是纯派生数据，清理不影响任何接口语义。 |
| `GET/PUT /api/admin/webhook/targets` | v2 多目标整集合：`GET` 返回 `version:2`、`targets[{id,name,enabled,url,url_configured,events,format,timeout_seconds,allow_private}]`、`config_etag`、`multi_target`。授权管理员可查看目标 URL，GET/PUT 均返回 `Cache-Control: no-store`。`PUT` 必须 `If-Match`（缺 428、过期 412）；body `{targets:[...],confirm_delete,confirm_empty_targets}`，按目标 ID 合并秘密（空白 URL 保留、`clear_url` 清除），新目标由服务端生成 `wh_<16hex>` ID；最多 10 个目标、整体 ≤64 KiB；清空需显式确认。依次读取 v2、v1、YAML；显式关闭或损坏的数据库配置不回退到旧地址。首次成功保存才写 v2。 |

#### 请求 URL 日志（2026-11-09，接口探针已于 2026-11-10 移除）

- **程序日志请求摘要**：普通和 debug 模式均在 `app.log` 为每个进入 Gin 中间件的 HTTP 请求记录一次 `HTTP 请求完成`，含 `method`（未知方法为 `[OTHER]`）、注册路由模板 `route`（未匹配为 `[unmatched]`）、`status` 和 `elapsed`。4xx 为 WARN，5xx 为 ERROR，其余为 INFO。无高频请求过滤；不复制原始路径、参数值、query、头、请求体、响应内容或原始错误。WebSocket 加入在线集合、日志流首批发送成功和刮削进度流首次进入等待时另记连接事件，不逐帧写日志。异步 202 表示受理，不代表任务完成。此摘要不改变 `requests.log`、管理操作审计及监控统计口径。
- 普通与 debug 请求日志均记录原始 `RequestURI`（构造请求缺省时回退 `URL.RequestURI()`），包括未知路径、敏感路由、全部 query、重复值和原始转义；不再将路径替换为模板或将 query 脱敏。日志字符串仍采用可逆引号转义。普通模式继续高频成功请求降噪，不新增头/body/error 内容，panic 详情仍省略；debug 的敏感头遮盖与敏感路由请求体保护保持不变，审计日志政策不变。
- 未匹配路由只返回 `404 NOT_FOUND`、`Cache-Control: no-store`，不再记录未实现端点，`/api/admin/probe` 与历史清空接口已删除。历史 `api_probe` 数据保留在库中但不再写入、不再提供查询入口；需要补接口时直接看请求日志。
- **安全取舍：即使 debug 关闭，URL 内 api_key/token 等凭据仍可能落入 request 日志。** 此项仅取消入站请求 URL 脱敏，不改变历史结构化 app 日志接口、上游错误脱敏、鉴权或响应内容。不恢复历史已遮盖的 URL；关闭 debug 不删除旧记录，也不恢复 URL 脱敏。
- **原始日志流（2026-11-12）：**运行日志页以 `app.log` / `requests.log` 区分两个逻辑来源，磁盘仍沿用 `log/app-YYYY-MM-DD.log` / `log/request-YYYY-MM-DD.log` 的按日轮转命名，不重命名既有文件。新增 `/api/admin/logs/stream` 按管理员明确选择原样展示文件内容，包括 request URL 中可能存在的凭据；不再套用结构化视图的脱敏或隐藏占位符。正文仅作为文本渲染，不能作为 HTML 执行；该例外不扩展到其它接口或日志写入政策。
- **WebSocket 握手例外（2026-12-18）：**`GET /embywebsocket` 与 `GET /emby/embywebsocket`（含已注册的小写变体）的普通/debug 请求日志只记录 URL path，不记录 query；握手 query 中的 `api_key` 与 `deviceId` 不落入请求日志。其它路径仍按上一条记录原始 `RequestURI`；握手被拒（401/403/503）时也按同样规则只记录 path。

### 4.4 全量与增量扫描

- `POST /api/admin/tasks/scan?library_id=1&mode=incremental` 继续返回 202 与任务 ID；202 仅表示已接受。省略 `mode` 兼容为 `incremental`（11000+ 库默认增量，仍完整枚举），只接受 `full` / `incremental`。省略或 `library_id=0` 表示全部库，非法或负数 ID 返回 400。`reindex` 保持强制全量。
- `Idempotency-Key` 在参数合法化后处理：摘要包含操作、库、模式和影响执行的选项。同 key 同摘要返回原任务；同 key 异摘要返回 `409 IDEMPOTENCY_CONFLICT`，包括并发注册时的锁内检查。重放不绕过非法参数检查。
- 手动扫描可显式提供 `allow_empty_removal=true|false|1|0`；其他值返回 400。已有索引的库突然枚举为空时默认阻止清理，只有明确确认才可继续。确认不绕过读取、取消、库配置、根目录或根标识健康检查。
- 可选高级参数 `root_marker_path` / `root_marker_sha256` 必须成对提供：前者为库根下的相对文件路径，后者为预期内容的 64 位十六进制 SHA-256。标识文件只读且不自动创建；必须在解析符号链接后仍位于库根内，内容最多 64 KiB。缺失、越界、不匹配或扫描中变化使清单不完整，禁止清理。未配置标识时，根目录身份和空库检查不能识别所有远程挂载部分掉线。
- 任务失败仍保留已提交组的部分 `result`。结果附加 `mode`、`groups_total/groups_done`、`unchanged_groups`、`added/updated/deleted`、`index_changed`、`incomplete`、`cleanup_performed`、`unreadable_nfo` 等字段；`cleanup_performed=true` 表示完成清理检查，不代表必有删除。后续失败不撤销已提交组；有业务提交仍使缓存失效，无变化扫描不推进内容版本。
- 扫描结果与终态进度附加 `library_results`，依请求次序列出内部 `library_id`、Emby `library_item_id`、名称 `name`、提交后的 `added/added_pending/updated/deleted` 和 `cleanup_performed`。未清理时附 `cleanup_reason`：`empty_inventory`（空库保护）、`incomplete_inventory`（清单不完整）、`scan_error`（扫描出错）、`not_attempted`（此前的库失败，本库未尝试）。新增待处理计数只统计本次新建的 pending 影片，不含更新或无变化的条目。
- `updated` 仍指已有影片所属分组的索引刷新，不等同于换源。扫描结果与逐库摘要按已提交分组归因：`source_updated`（实际读取的 STRM 链接或分段构成变化，优先于资料变化）、`materials_updated`（播放源签名相同，NFO 或被选中的图片发生变化）、`unknown_updated`（没有可比较的基线或没有明确变更原因）；三项合计为 `updated`。旧基线不会因此强制重建，其首个实际变化可能归入未判定。跳过判定和探测失效仍使用 STRM 完整内容哈希；同值扫描不重写影片行或未变的演员／特征，仍提交所需基线并使同路径图片更新可见。
- `unreadable_nfo` 统计「NFO 文件存在但解析失败」的条目数（非 `.strm` 读失败）。这类条目**不是**删除指令：已索引的行保留原元数据、演员与可见状态，只跟随文件刷新文件派生列，失败原因写入该影片的 `last_scrape_error`（前缀 `[NFO 不可读]`）；从未索引过的源仍按 pending 入库并带同样原因。NFO 修好后下一次扫描自动恢复并清除该备注。
- 应用内 `scan` 计划支持 `params.mode` 及上述成对根标识参数；旧计划缺省为 incremental（11000+ 库默认增量）。未知参数与 ETag 条件修改继续保留；计划中的 `allow_empty_removal` 不隐式授权空库删除。媒体库页的「全部扫描」提交不带库 ID 的增量任务，「设置定时扫描」仅打开预选表单，不自动创建或启用计划。定时扫描的任务摘要也保留逐库结果（§4.12）；执行状态只在进程内，重启不恢复、不补跑。
- 计划任务 `cover_library` 支持 `params.library_id`（缺省或 0 为全部库），`cover_collection` 不接受参数（处理所有符合阈值的合集）。两类都只应用拼贴，不覆盖自定义封面；和手动及扫描后的自动生成共用同一任务槽，忙时跳过，结束后才记录执行结果。

### 4.5 MetaTube 手动识别（刮削预览）

`GET /api/admin/items/:id/scrape/preview` 保留原自动识别行为，新增可选查询参数：

| 参数组合 | 行为 |
|---|---|
| 不传 `q` 和 `metatube_id` | 按影片现有元数据自动识别，兼容旧调用 |
| `q=ABP-123` | 按用户输入搜索，不回退到现有影片番号 |
| `q=ABP-123&metatube_id=Provider1` | 限定 MetaTube 数据源搜索 |
| `metatube_id=Provider1:movie-id` | 以数据源网页 ID 直接查询详情，不将 ID 当作番号搜索 |
| `q=https://provider.example/movie/...` | 将完整 URL 交给 MetaTube 解析，支持范围取决于 MetaTube 数据源 |

- 参数值两端空白会被去除；可选空字段应省略。显式空值、重复参数、非法数据源/ID 或非法 URL 返回 `400 INVALID_REQUEST`，不会静默改用自动识别。
- 响应结构保持不变：`query`、`expected_number`、`recommended`、`candidates`；未找到时返回空候选，不视为写入成功。
- 预览和候选详情检查不修改数据库/NFO、不下载图片、不触发翻译；仍须通过原确认接口显式确认后才写入。
- 自动预览/批量刮削优先复用影片已有的 MetaTube 身份；兼容官方 `Provider:escaped-ID[:Position[:Update]]` 与旧版 `metatube:Provider:ID`。有效身份定位失败不会回退其他影片；显式手动输入不受已有身份影响。
- 新刮削身份使用官方 `Provider:escaped-ID` 格式保存到 NFO `uniqueid type="metatube"`。读取兼容顶层 `metatubeid`，非空 uniqueid 优先；已有身份受只补缺失/覆盖及 ProviderIds 字段锁约束。
- Emby 影片 DTO 在保留原 `ProviderIds.metatube` 值的同时，新增官方大小写 `ProviderIds.MetaTube`（有效旧版身份转换为官方格式；已有官方格式保留可选后缀）。
- 后缀语义：`Position` 只影响图片裁切，`Update` 只影响精准查询是否强制刷新上游（`Update=true` 对应 `lazy=false`）；两者都不进入影片身份，也不参与番号匹配。省略或 `false` 保持缓存优先。`query` 与 `ProviderIds.MetaTube` 原样保留后缀文本，不做二次解码或重新格式化。
- 预览候选新增可选字段 `update`（布尔）：只有「精准复用已存标记」的候选可能为 `true`，表示后续 `inspect`/`confirm` 应带回同一选项；省略即缓存优先，调用方不得为普通搜索候选补该字段。
- `POST /api/admin/items/:id/scrape/inspect` 与 `POST /api/admin/items/:id/scrape` 的请求体新增可选 `update`（布尔）与 `position`（数字）：`update` 语义同上；`position` 是主海报裁切位置，取值 `[0,1]`，越界、非数字或非有限值返回 `400 INVALID_REQUEST`，省略则沿用上游默认（由上游按番号决定位置并做人脸检测）。
- 预览候选新增可选 `position`（数字）：同样只有「精准复用已存标记」的候选可能携带，调用方须在 `inspect` 与确认请求里带回同一值，预览主海报与确认后落盘的才是同一张图；普通搜索候选不得补该字段。
- `inspect` 响应里 `poster` 与 `images[].preview` 中的主海报地址会带上 `&pos=`，与确认写入时使用的裁切位置一致。
- 单条确认 `POST /api/admin/items/:id/scrape` 的元数据写入成功后仍返回 `200`、`status="success"` 及既有 `provider/number/title/images/warnings`。图片下载尽力而为，`warnings` 非空表示部分图片未保存；新增可选 `refresh_error` 字符串，仅在 **NFO 已保存但索引刷新失败**时出现，内容为脱敏恢复提示（重新扫描影片或媒体库），不暴露底层 SQL/路径。这些提示不代表 NFO 未写入，调用方不得自动重试确认写入；管理端须持续展示图片警告与索引恢复提示，不能仅用成功 toast 掩盖部分成功。正常结果省略 `refresh_error`，其余失败状态保持原契约。
- 图片代理 `GET /api/admin/scrape/image` 新增可选 `ratio`、`pos`：只对 `kind=primary` 生效，`ratio∈[0.01,100]`、`pos∈[0,1]`；越界、非数字、非有限值，或 `kind` 为 `thumb`/`backdrop` 却携带这两个参数时返回 `400`。两参数进入服务端缓存 key（换位置不会命中旧图），缺省时不下发任何裁切参数、保持旧行为。裁切在上游完成，本服务只转发；`thumb`/`backdrop` 的上游裁切比例固定，故不接受这两个参数。
- 图片代理下载准入（D-4/A）：沿用匿名图片边界，字节缓存命中直接返回；缓存未命中时最多 4 路活动请求，名额满立即返回 `503`，不排队、不自动重试、不设置成功缓存头。该准入同时包围剧照列表解析和图片下载；已获名额的上游失败或取消仍返回 `502`，退出时释放名额。饱和时已取消的缓存未命中请求同样返回 `503`，不保证优先报告取消。单张下载仍为 8MB 上限；4 路不代表进程总内存或所有请求数有界。
- `inspect` 响应新增可选字段 `stills`：`[{"index":0,"preview":"/api/admin/scrape/image?kind=still&provider=..&id=..&index=0&version=<64hex>"}]`。`index` 是服务端对上游剧照列表归一化（去空白、去重、最多 24 条）后的下标；新 `preview` URL 携带有序列表的 SHA-256 `version`，两者共同绑定本次只读候选。调用方应原样使用 `preview`，不能去掉版本再拼接链接；不回显上游图片地址。无剧照时字段省略或为空数组。
- 图片代理新增 `kind=still`：必须携带非负整数 `index`，缺省/负数/非数字返回 `400`；下标越界返回 `404`。可选 `version` 非空时必须为 64 位小写十六进制且仅支持 still，否则 `400`。服务端按 `(provider,id,version)` 保存有界进程内列表快照、按 `(kind,provider,id,index,version)` 隔离图片字节，浏览器 URL 同步隔离；列表快照过期/被淘汰时仅在重新解析出的列表版本相同才重建，不同则 `404`，绝不把旧下标套用到新列表；上游查询失败仍为 `502`。不带版本的历史链接维持原按影片解析及缓存行为，不承诺跨次 inspect 稳定。版本只绑定地址列表，不保证同一远端 URL 的字节永不变化。服务端不接受调用方传任意图片地址，固定 16:9 居中裁切，携带 `ratio`/`pos` 返回 `400`；图片代理仍为只读预览，不写 NFO/数据库/图片文件；另行显式确认写入见 §4.7。

### 4.5.1 批量刮削的定向索引刷新

- `POST /api/admin/scrape/run` 和 `POST /api/admin/scrape/avatars` 在取得 NFO 通道后确定候选。无候选返回 200、`total: 0`；非空返回 202，`total` 是应用正数 `limit` 后本轮计划处理的数量，与初始进度一致，不是成功数。取消、熔断可能使最终 `done` 小于 `total`。
- 手动批量 `POST /api/admin/scrape/run` 与计划刮削使用同一收尾逻辑：只刷新本批实际保存过 NFO 或图片的既有影片，按媒体库和影片组提交，不再自动全库扫描。不为了刷新而导入新影片、吸纳新分段、删除缺失影片或重读本批未写入的其他元数据；保留既有影片 ID、分段和用户数据。批量收尾不触发扫库后的自动补封面；普通扫描及其进度、封面计划任务、单条确认均不变。
- 刮削与定向刷新全程占用同一 NFO 通道。取消不回滚任何已保存文件；即使该条刮削失败或取消，收尾仍尝试同步它已落盘的 NFO 或图片。只保存了图片时，刷新图片索引而不导入外部编辑的 NFO；文件与索引不构成联合事务。
- 一组刷新失败不回滚已成功的组，也不跳过其余待刷新组。批量任务报告失败，`GET /api/admin/scrape/progress` 及其 SSE 快照返回 `index_refresh_failed: true` 和脱敏 `error`；取消与刷新失败可以同时报告。`success` 等条数仍反映刮削本身，不是索引全部成功的证明。该错误不表示文件未保存；检查存储后可显式扫库恢复，不自动重试刮削。

### 4.6 管理端单条详情（只读派生字段）

`GET /api/admin/items/:id/detail` 保持原有字段，新增只读派生字段 `metatube_id`：

```json
{"saved": "metatube:FANZA:abc00123", "canonical": "FANZA:abc00123", "valid": true}
```

- `saved` 是已扫描索引里的 `provider_id` 原值（可能带历史 `metatube:` 前缀）；无值为 `""`。
- `canonical` 是可直接回填搜索的官方格式 `Provider:escaped-ID[:Position[:Update]]`；无法解析时为 `""`。
- `valid=false` 表示已存内容不是合法身份：调用方只能作文本展示并提示无法精准复用，不得回填搜索或据此发起精准查询。
- 新增只读派生字段 `backdrops`：`[{"index":0,"tag":"<filetag>"}]`，按 `movieBackdropPaths` 的连续下标
  列出主背景与 extrafanart 全部图片；`tag` 取自文件本身，换图后自然变化。调用方据此拼
  `/emby/Items/{id}/Images/Backdrop/{index}`，不要自行猜测数量或下标。无背景图时为空数组。
- 派生自索引，不读盘、不写入；外部修改 NFO 后须重读/重扫才会反映。

### 4.7 多背景图磁盘索引（MT-03 分阶段施工）

- 已批准布局为片目录直接子目录 `extrafanart/`，新下载剧照自动压缩编码为真实 WebP，文件名为 `fanartN.webp`（十进制正整数、无前导零）。扫描继续兼容已有 `fanartN.jpg`，同一编号同时存在时优先 WebP，每个编号只收录一张；不自动转换或删除旧 JPEG。扫描只收集该目录直接包含的普通文件，按数字序（1、2、10）保存绝对路径；不跟随目录或文件符号链接。原有 poster/fanart/landscape 图片选择保持不变。
- `movies.extra_backdrops TEXT NOT NULL DEFAULT '[]'` 的内容是有序 JSON 路径数组；空集合写 `[]`。索引可由整库/增量扫描及单片重扫/重建恢复，删除全部图片清空数组；这是磁盘派生索引，不是 NFO 影片身份或客户端提交的远端 URL。
- 管理端详情 `movie` 增量增加 `ExtraBackdrops`（当前索引的路径集合，与既有 `PosterPath` 等内部字段同口径）；缺图或损坏 JSON 按空集合展示，坏 JSON 可通过现有数据库诊断定位。路径不是客户端取图 URL。客户端多图访问按下列顺序契约提供。
- 客户端背景序列为非空 `BackdropPath` 在首、随后按 `ExtraBackdrops` 顺序追加；没有主背景路径时额外图从 0 开始。影片 DTO 的 `BackdropImageTags` 按此序列生成，`ImageTags.Backdrop` 为首项；没有图片时仍返回空数组/对象。图片清单 `GET /Items/:id/Images`（原鉴权和对象范围控制不变）按此序列返回 `Backdrop` 条目及连续 `ImageIndex`。
- 匿名 `GET /Items/:id/Images/Backdrop/:index`（以及既有 `Fanart` 别名与路由大小写/`/emby` 兼容）按该序列取图；不带下标等价 0。显式下标非整数、负数或整数溢出返回 400，合法但越界返回 404。序列不按磁盘存在性过滤，缺失文件保持原下标，普通原图请求返回 404，不回退别图；后续扫描重建才更新序列。其它图片类型与库/合集/实体封面仍沿用既有语义，本轮不改变其下标行为。
- 每项复用既有 `serveImage` 的 ETag、公开缓存、304 与缩略图路径；不同文件的变体按真实路径隔离。已有路径 tag 缓存（正缓存 5 分钟、负缓存 30 秒、tag 取 mtime）并不因扫描统一失效，同路径图片替换/删除可能短期沿用旧 tag、304 或变体；不承诺扫描后立即刷新该类字节。未新增列表快照或跨扫描永久下标保证。
- 手工片缺失 NFO、已索引片 NFO 不可读时，刷新上述磁盘索引必须保留已有元数据、演员与用户数据。有效 NFO 仍按原规则刷新元数据并保留 manual 分类，不能误解为手工片永不接受 NFO 更新。
- 额外背景图只由扫描维护为磁盘派生索引，本服务不导出、不打包、不提供恢复端点；需要留存时按媒体目录原样复制。
- 手工恢复即把 `extrafanart/` 连同影片目录一起复制回媒体库后重新扫描；扫描会按磁盘重建绝对路径，不做跨介质事务，也不能仅恢复数据库就声称恢复图片。
- 确认写图增量输入：`POST /api/admin/items/:id/scrape` 可带 `stills: {"version":"<64位小写hex>","indices":[2,0]}`，版本从本次 inspect 的剧照 preview URL 获取；下标 1–24 个、互异、每项在 `[0,23]` 内。不提供/为 null 时默认下载本次上游详情中的全部剧照（去空白、去空项、去重，保留原顺序，不受预览 24 条上限限制）；显式提供有效选择时仅下载所选子集。空数组、非法版本/下标返回 400，不能用空选择删除旧图。客户端不提供图片 URL。
- 服务端在既有 NFO 写入门内重新取详情，按相同归一化列表核对摘要；版本不符返回 409，超出当前列表下标返回 400，上游查询失败 502。这些前置失败不下载任何图片、不写 NFO/影片/文件，也不更改 scrape_error。Update 仍决定重新查询时的 lazy，并非保证远端源站最新；版本绑定 URL 列表，不绑定远端字节。
- 自动、批量、计划刮削及未显式提交剧照选择的手动确认，在 DownloadImages 开启时默认下载上游详情的全部剧照，按去空白/空项/重复地址后的原顺序对应 `extrafanart/fanart1.webp…`；没有剧照时不写额外图。显式选择通过校验后，改按提交下标顺序只下载该子集。下载经 MetaTube backdrop 16:9 居中路径并以现有默认质量 82 编码为真实 WebP，沿用既有解码限制；不写入 Position/角标。DownloadImages 关闭时不下载额外图，显式选择仍校验版本，沿用元数据成功语义。overwrite=false 跳过已有非空目标，true 可替换；不会删除未涉及的旧尾图，不承诺最终集合恰等于本次选择。
- 各图使用同目录唯一临时文件与既有目标提交锁，成功编码才 rename；单张下载/编码/提交失败保留该目标旧文件，继续其它图与 NFO，沿用 200+warnings/refresh_error。images 计入本次真正写入的额外图，重扫重建后客户端按磁盘数字序列举；不会自动重试确认。取消沿用既有不回滚已提交文件的边界，非跨图片/NFO/数据库原子事务。浏览器验收与实际上游/客户端验收单列，不能把 API 写入等同于全部端到端验收。
- 管理端默认模式为“下载全部剧照”：无需勾选，确认请求省略 stills。原生复选框用于自定义子集，按勾选先后组成上述 indices，取消后顺序压紧、重选排末，并标出目标 fanartN.webp；取消最后一项或“恢复默认全部下载”会清除自定义选择，回到全部下载，不删除旧图。预览和自定义选择仍最多 24 张，默认全部下载不受该限制。版本缺失/非法的旧预览只读展示，可重新读取详情获取当前版本；此时未选择的默认模式仍为全部下载。新搜索或成功读取候选/详情后恢复默认全部模式，读取失败保留上一份可见候选及选项并显示失败提示，不静默换片。
- 确认在途冻结本次搜索、候选、覆盖与剧照选择，阻止重复提交；关闭仍可用但不代表取消服务端写入，迟到回包不污染新会话。409 尚无专用 code 区分版本冲突与 NFO 门忙，界面只提示未完成并提供重新读取详情、重新选择后显式确认，不猜错误原因、不自动重试。200 的图片 warnings/索引 refresh_error 继续使用持久的已保存结果面板，移除写入入口，仅“完成”关闭。

### 4.8 自动字幕/版本标签归属（MT-04，D-2/A）

- `movies.auto_marks TEXT NOT NULL DEFAULT '[]'` 记录本服务上次实际拥有的生成标签。空集合保存为 `[]`；现有行不根据 NFO 标签追认历史归属。管理端原始 `movie` 对象增量包含只读 `auto_marks`（Go字段名 `AutoMarks`），不是允许调用方提交归属的请求字段。
- 普通扫描、单片重扫、索引重建与普通影片 upsert 保留已有归属，不从字幕文件或 NFO 的同名文字推断归属；新建数据库重扫只能恢复 NFO 元数据，不能恢复此记录。整库文件复制可以保留记录，单独 NFO 副本不能。
- 自动刮削在既有 NFO 路径锁内合并标签：覆盖模式仅撤销上次记录的生成标签，保留其它原标签，再合并当前上游标签及生成标签。当前生成文字若已是未归属旧标签或本次上游标签，不将其认领为程序标签；已记录的同名文字按归属记录处理，无法识别外部工具是否后来赋予相同文字人工含义。
- 补缺失模式已有标签时、Tags 字段锁或全局锁生效时，标签保持不变，不扩张归属；只保留原归属与当前实际标签的交集。手工 NFO 编辑仍走原编辑契约，不自动认领或猜测生成标签。文件名显式 `-C/-U/-UC` 仍优先于同主名外挂中文字幕推断，不新增字幕内容探测。
- 同目录版本组（至少存在一个 C/UC/U/label 版本成员）的共享 NFO/海报不再按单个成员生成自动版本标签或角标；已有 `AutoMarks` 与手工标签保留，派生标签由版本清单计算。仅剩无标锚点的组仍按普通单影片处理。
- 独立影片刮削（批量任务或单条确认）之间同样独占既有 NFO 通道；已占用时单条确认返回 409，不排队、不自动重试。单条确认取得通道后重新读取影片归属快照，持有到 NFO、归属记录与索引刷新结束；保留探测等既有同 kind 引用计数，不把此变更扩展为所有任务的新并发政策。
- NFO 提交成功后、索引刷新前记录新的归属；NFO 写入失败不更新归属。两者不是联合事务：若 NFO 已保存而归属记录失败，且未触发后述取消错误，单条确认仍为 `200/status="success"`，新增可选脱敏 `auto_marks_error`，与图片 `warnings`、索引 `refresh_error` 独立出现。提示必须说明已保存及需人工核对，不能用自动重试或“仅重扫即可恢复归属”掩盖不一致；正常成功省略该字段，不暴露 SQL 或本地路径。
- 管理端对上述任一部分成功保留持久的已保存结果面板，仅“完成”关闭，不自动再次确认写入。归属失败单独展示并转义动态文案，不合并成图片失败或索引失败；关闭界面不撤销已经提交的 NFO/图片/数据库变更。
- 取消边界维持原行为：NFO 提交后仍先尝试记录归属，再检查取消；已取消时单条确认走 502，不触发后续重扫；批量该条记失败、不更新成功状态，但其已落盘文件仍纳入 §4.5.1 的定向刷新。若归属持久化失败与取消同时发生，取消错误会优先于上述成功响应/批量人工核对提示，归属失败仍记录服务日志；不能把错误响应当作零写入或自动重新刮削的依据。底层 Apply/RunMovies 不自行提供跨文件和数据库互斥，独占保证限于上述服务端生产入口。

### 4.8.1 独立本地字幕标记整理入口（MT-04）

- 已批准首批：管理员显式选择单个十进制DB影片ID；服务端解析现有主片STRM/登记NFO/库，不接收路径、标签、归属、provider或其它影片ID。没有MetaTube配置也可使用；不联网查资料、探测媒体、下载图片、重命名文件、全库清理或新建缺失NFO，不更新人工分类或最近刮削状态。只检查主片，不汇总AdditionalParts字幕。
- `POST /api/admin/items/:id/subtitle-marks/preview`：单一JSON对象，允许 `overwrite` 布尔值（省略为false）。`POST /api/admin/items/:id/subtitle-marks`：同模式及必填 `version`（预览返回的64位SHA-256 hex）。请求上限4096字节，拒绝null/类型错误/额外字段/多个对象；无参数绑定到其它旧入口。确认不接受客户端提交预览标签。
- 预览200：`movie_id,title,library_name,main_file,version,overwrite,evidence:{code,tag,source,matches},before,after,previous_owned,owned,protected,changed,image_note`；数组为空时返回 `[]`，不返回null。`source` 为filename/subtitle/none，matches只给匹配字幕basename，显式C/U/UC优先。before/after为去除首尾空白的逻辑标签，previous_owned为当前实际归属，owned为拟提交归属；changed包括标签字节或归属变更。protected表示标签受字段锁/全局锁/补缺失已有标签保护；始终展示“未重下载海报，旧图角标可能未同步”。预览只读，不保存票据或改变索引/版本。
- version绑定影片/库/主片/分段路径、播放地址、登记NFO原文摘要、实际归属、字幕证据及模式。确认复用关停登记和管理员代际准入，在既有独占subtitle_marks通道内重读影片/归属并重新预览，变化409要求重新预览且显式确认，不排队/自动重试。最终NFO原文摘要比较、锁判断、标签合并和写入在同一既有路径锁内；目录与文件不能成为跨文件系统事务，不承诺外部工具绝无观察后变化。
- 认证/管理员策略沿用现有路由组；非法请求400，影片不存在404，含版本成员的版本组（派生标签由版本清单维护）409，比较冲突/通道占用409，主片/NFO/字幕目录不可判定或NFO写入失败422，关停/索引库不可用503。确认写入前取消503且不写；缺失/损坏NFO或目录不可读不是可撤销标签的依据。没有显式后缀时目录枚举错误失败，不修改旧附加刮削启发式的错误语义。
- 已完成NFO提交（包括确认原文无需重写）后先尝试持久化实际归属，再检查取消，最后用既有非破坏性单片执行器刷新索引；不调用人工编辑后处理、不清理其它缺失片。200返回 `status:success|partial_success|unchanged,saved,indexed,ownership_saved,warnings`。saved表示当前NFO已确认保存，不保证本次一定改写；unchanged不改写NFO或更新数据库版本，已有标签索引不一致时仍刷新。indexed及无变化快捷判断仅核对本批标签（按同一首尾空白规范化语义），不是NFO全部元数据同步证明；仅外部标题等变化仍须显式重扫，不用此入口代替通用元数据同步。
- 归属失败为200/partial_success、ownership_saved=false及独立脱敏auto_marks_error，须人工核对，不声称重扫恢复归属；索引失败为indexed=false及refresh_error，提示显式重扫。NFO已提交后取消仍200/partial_success，canceled=true与refresh_error表明后续索引未执行，保留已提交文件/归属，不回滚、不重复确认；不同于旧刮削取消502，此项不修改旧契约。返回文案不包含底层SQL/本地路径。
- 界面覆盖模式改变必须重新预览；确认在途冻结重复入口。已保存结果独立展示归属/索引问题，仅完成关闭；409清除旧预览而非盲重试。确认网络错误不能解释为未写入，显示结果未知并清除旧预览，先人工核对；关闭界面不取消或回滚。所有动态文案转义。此为仓库实现契约，不等于真实媒体操作或M1正式发布授权。

### 4.9 NFO / STRM 文件读取边界（N-01 子项）

- 按 D-5 推荐值采用二进制字节单位：NFO 全文最多 `8 << 20`（8MiB），STRM 全文最多 `1 << 20`（1MiB），精确等于上限可读；不是只限制 STRM 首个 URL 行。实际读取最多探测上限加 1 字节，不依赖预先 Stat，超限不将截断内容送入 XML/URL 解析或摘要。此为单次输入读取边界，不是总内存、总文件数或耗时保证。
- 扫描超限按 WARN + 跳过处理，不中断其它健康分组；整库 full/incremental 保留该组原影片、演员、用户数据、归属与旧扫描基线，不提交新基线、不运行本库缺失清理。结果 `skipped` 增加跳过组的 STRM 成员数（不把 NFO 另算一条），`incomplete=true`、`cleanup_performed=false`，单纯超限不增加 `failed`、不返回整库读取失败；真实 I/O 错误、取消、库身份变化仍沿用既有错误行为。下一次显式扫描在文件恢复合规后正常更新并清理，无自动重试。
- RescanOne/ReindexOne 对超限同样不覆盖原记录、不将该项列入已刷新源；有 CD1 的栈必须包含所有从属 STRM 以及所读共享 NFO 的边界检查。没有 CD1 时原有独立条目仍逐项处理；不将已完成的其它条目当作回滚。扫描为跳过，不代表文件已成功索引或已通过发布验收。
- NFO 修改、演员头像更新、翻译读/提交、预览以及编辑恢复摘要均通过同一有界原文读取入口。超限时该 NFO 不写入、不留下临时文件，保留原文件锁与原子写政策；不另外扩大纯写入 API 的输出限制。已读取字节的内部 XML 解析不重复校验文件大小。各 HTTP 调用沿用原错误映射，未新增状态码；拒绝某个 NFO 不保证其它先前提交的图片/文件没有写入，既有部分提交与取消边界保持。
- NFO/STRM 文件入口只交付普通文件句柄：预先 Stat 跟随文件链接并拒绝稳定的 FIFO/设备/目录，实际打开后再检查句柄类型；Unix 以非阻塞方式打开，避免 Stat 后路径被换成无 writer FIFO 时等待。非 Unix 保留静态与句柄检查，但不承诺同等的替换竞态防阻塞。非普通对象通过明确类型错误返回，不将流内容送入 XML/URL 解析；扫描按上述超限相同的跳过/保留/不清理政策处理，原有真实 I/O 错误政策不变。
- 保留普通目标文件 symlink（含库外）读取兼容；NFO 改写仍在原路径 rename，替换链接而非写穿目标。不新增根目录沙箱、链接解析、inode 锁或全局文件类型政策。该边界不是一致性快照，也不是恶意目录替换、设备 driver 副作用或挂载/NFS/FUSE I/O 的硬超时保证；根标记、图片与其它读取入口未在本次一并改写。
- 该入口只覆盖 NFO/STRM；本子项不限制媒体信息 JSON、配置 YAML 或任意其它格式。ffprobe 独立执行边界见 §4.10，不能与文件读取的剩余限制互相替代。

### 4.10 ffprobe 执行边界（N-01 本地已验收子项）

- `probe.Run` 每次调用的执行预算最多 60 秒，名额等待也计入；调用者更短的正预算保留，非正值采用 60 秒。父 context 的更短期限/取消优先。`Verify` 仍用最多 15 秒预算（调用者可更短），与 Run 共享**单进程内**两个子进程名额；等待可取消，不新增 HTTP 503 或自动重试。不是跨进程/跨实例限额，也不改变 NFO 门闩政策。
- stdout 最多 `4 << 20`（4MiB）、stderr 最多 `64 << 10`（64KiB），精确等于可读；任一超限使该次调用失败，不解析截断结果、不返回成功的 Raw。超限、启动失败、退出错误、取消等退出路径都释放进程名额，超限输出不会写入 NFO/mediainfo 缓存。
- Unix 为新进程组，取消、超时或输出超限终止同组子进程，直接子进程正常退出后也清理仍留在同组的后代；非 Unix 只保证直接子进程终止。继承管道有最多额外 1 秒的 WaitDelay 收尾预算，不把该收尾伪称已包含于 60/15 秒，也不保证 OS 不可中断 I/O、主动脱离进程组的后代或远端服务硬实时停止。
- YAML 保留历史兼容语义（不因旧配置新增启动拒绝）：`probe_timeout_seconds <= 0` 默认 60，正值上限 60；`probe_concurrency <= 0` 默认 2，正值上限 2，1 仍为单 worker。共享子进程名额覆盖批量与单条/校验，不只约束批量 worker 数。更高旧值仍加载、按有效上限执行。
- HTTP/批量保留现有失败与取消映射：单条所有目标失败仍 502，有其它成功目标仍 200 并列 failures；批量失败仍用 `FFPROBE_FAILED` 计数/诊断，取消不假称成功。单次执行失败不写本目标的输出，但不撤销其它已成功目标；不承诺整个请求零写入。该执行边界不保证进程总内存或输入流量；媒体信息 JSON 的独立读取规则见下文。实现、验证证据及运行/交叉编译覆盖限制见台账 §39。
- 媒体探测结果绑定探测开始时对应 STRM **完整原始内容的 SHA-256**：JSON 记录 `source_hash`，主文件 NFO 的探测块记录 `<probehash>`。读取媒体技术参数时重新验证，不以 mtime 或已编码 DTO 缓存代替校验。指纹不符时不返回旧轨道、媒体体积和探测片长；独立的 NFO `<runtime>`、已保存的播放位置不受影响，观看百分比按仍有效的片长计算。分段不借用主文件的探测结果。既有无指纹记录仅在记录的直链仍匹配时可用；无探测标记的外部 NFO 仍照常读取。失效不会删除文件、自动联网探测或阻断 302 播放；下次手动探测或批量补缺可更新结果。管理详情的 `files[].source_changed` 只在当前 STRM 可读且与已有探测绑定不匹配时返回 `true`，按主文件和分段独立判断；旁文件缺失或无可验证绑定不标为换源。
- `mediainfo.json` 仅从普通文件读取，读取上限 8 MiB（满上限允许，超过即视为缓存不可用）。新生成的哈希版旁文件不保存完整源 URL 或 ffprobe 回显的 `format.filename`；旧文件仍兼容读取，不做后台清理，也不改写原 NFO 格式。
- 单条探测的执行错误在进入全失败响应或部分成功 `failures` 前复用既有日志脱敏，去除源URL的userinfo和query凭据，保留可用错误诊断。不把错误脱敏扩展为对合法播放地址的改写：缺失ffprobe或媒体探测失败不阻断既有浏览和302播放，302仍携带客户端取源所需的原始URL。默认信任STRM、ffprobe直接访问URL，不构成出站隔离；真实执行及普通门禁回归见[台账§63](<PLAN-STATUS.md#63-n-01-可信strm探测错误脱敏与播放契约2026-11-0506>)。

### 4.11 平铺部署与 Web 自升级（U-01）

四个管理端点，落在既有 `requireAuth + requireAdmin + auditAdminAction` 组内；页面打开时的检查与升级进度轮询都是普通管理请求，不单独发凭据：

- `GET /api/admin/update`：返回最近一次检查结果，进程内缓存 10 分钟；页面打开自动检查走这里。
- `POST /api/admin/update/check`：强制重新查询，绕过缓存（仍受上游超时约束）。
- `POST /api/admin/update/apply`：body `{"version":"vX.Y.Z-abcdef0"}`。服务端强制重新检查，`version` 必须等于当前 Release 标签，否则 409；客户端不能指定下载源或安装路径。成功返回 202 `{"version":...}`，后台下载、校验并原子替换 `/opt/emby-go/emby-go`，随后发出正常关闭信号。
- `GET /api/admin/update/status`：`{"phase":"idle|downloading|verifying|installing|restarting|failed","target":"...","message":"...","updated_at":"...","downloaded_bytes":N,"total_bytes":N}`。`failed` 是终态直到下一次 apply；`message` 为失败原因。`downloaded_bytes`/`total_bytes` 只在 `downloading` 阶段出现，`total_bytes` 来自 Release 资产大小；页面据此显示进度条，缺失时不推算百分比。

检查结果字段 `{"current","latest","available","notes","published_at","checked_at"}`。检查失败（网络、上游 JSON、无匹配资产）返回 502 `{"error":"检查更新失败：..."}`，不会伪装成「已是最新」。Release 必须同时提供 `emby-go-<goos>-<goarch>` 与 `SHA256SUMS`，缺失时检查即失败并在错误里列出缺少的资产，不降级为无校验安装。`available` 只比较 `vX.Y.Z` 三元组，构建后缀 `-commit` 不参与比较：同一 Release 不会重复提示，而无法解析成本地版本（如 `dev`）会按「落后于 Release」提示更新。

版本核对：进程执行新程序的 `-version` 并与目标标签比较；页面在服务恢复后读取公开 `GET /api/version`，仅当实际版本等于目标或等于「目标 + `-commit` 后缀」才显示成功。没有回滚端点或备份目录：替换前失败时旧程序仍在运行，替换后启动失败由运维按部署文档处置。升级复用既有有界关闭与 `Restart=always`，不新增独立守护进程、sudo 代理、通用任务队列或自动回退。

部署可选设置环境变量 `EMBY_GO_RELEASE_MIRROR`（例如 `https://mirror.example.com/github.com`），把资产下载改写到镜像；它只替换下载地址，资产名、`SHA256SUMS` 校验、`-version` 核对与原子替换都不变。镜像必须是 `https://`，否则检查阶段返回 502 并在错误中说明镜像地址无效；未设置时直接使用 GitHub Release 资产地址。

### 4.12 扫描任务中心（N-02）

任务摘要持久化在 `task_records`。不是新队列：提交仍复用既有异步扫描执行器，首版不可取消、进程重启不恢复、不补跑；重启时未完成任务只标记中断。

- `POST /api/admin/tasks/scan`：202 仅表示已接受，返回前必须成功写入 `queued` 摘要。执行时进入 `running`，成功时 `succeeded` 与 `result` 一起写入；失败时 `failed` 保留已提交分组的部分结果，互斥冲突未执行时记 `skipped`。实时任务列表仍以 `success` 表示成功，查询本次扫描终态以任务详情为准。
- `GET /api/admin/tasks`：`{"items":[{"id","type","status","started_at","ended_at?","error?","result?","progress?"}],"running":bool,"history_error":bool}`。items 是进程内实时任务与最近 100 条持久摘要按 `id` 降序合并，同一 id 以内存状态为准；`result` 是执行结果摘要，`result_json` 永不暴露；`history_error=true` 表示摘要读取失败但实时列表仍返回。
- `progress` 只在运行中的任务与执行器进度按任务 ID 匹配时返回：`{done,total,library_index?,libraries?}`。扫库/重建只统计当前媒体库，`library_index` 从 1 开始；其它任务按本轮目标计数。`total=0` 时不显示比例。媒体信息探测以 `.strm` 文件为单位，`done` 含成功、跳过与失败，不含未处理即中止的文件。探测完成后的持久 `result` 保留 `done/total/success/skipped/failed/cancelled/aborted`；旧记录不补造进度。
- `GET /api/admin/tasks/{id}`：内存命中返回异步扫描 DTO（`task_id` 等既有字段）；内存已丢失时回落摘要，返回同一 DTO 形状的只读视图（含 `library_id`、`created_at`、`finished_at`、`error`，有结果时含 `result`）。都不存在返回 404。
- 留存：摘要最多 500 条，超出按 id 淘汰最旧；启动时 `queued`/`running` 标为 `interrupted`（`error` 说明进程重启），任务 id 从摘要最大 id 继续递增，避免重启后 id 重叠。
- 幂等：`Idempotency-Key` 的窗口与重放行为不变；重放仍返回原任务 id，不新建执行。

### 4.12.1 计划任务等待队列

- `probe`、`scrape`、`scrape_avatars` 创建与修改共用范围校验：`params.library_id`、`limit` 允许非负整数或十进制整数字符串，省略或 0 分别表示全部库、不限数量。显式 null、负数、小数、溢出或非法类型返回 400，不保存。`probe` 和 `scrape` 的 `only_missing` 以及 `scrape` 的 `overwrite` 只接受布尔值。调度读取到损坏参数时不执行媒体操作。
- 定时触发和 `POST /api/admin/scheduled/:id/run` 共用执行路径。`scan`、`reindex`、`probe`、`scrape`、`scrape_avatars`、`translate`、`sprites` 在 NFO 通道繁忙时按入队顺序等待，轮到后再读取处理范围。扫库直接交接给自动刮削时，等刮削释放后才继续。每个计划 ID 同时最多有一轮等待或执行；独立封面任务和各业务的手动入口不加入此队列。
- `GET /api/admin/scheduled` 的等待项返回 `waiting: true`、从 1 开始的 `queue_position` 和 `waiting_for`（当前占用者，有进度时如 `扫库（12 / 45）`），不返回 `running`、`started_at`。获得执行权后显示运行状态，运行时长不含排队时间。这些字段不参与 `config_etag`，不是新的持久化结果状态。
- `/run` 的 202 只表示接受请求。已经排队的计划再次执行、修改、切换启用或删除返回 409。等待项不支持通过业务取消接口停止，关停时退出等待，重启不恢复、不补跑。

### 4.13 诊断证据（N-03）

- `GET /api/admin/diagnostics`：只读聚合，不触发 ffprobe、不访问外部服务、不修改任何状态。字段：
  - `app`：`version`/`commit`/`build_time`/`started_at`/`uptime_seconds`/`go_version`/`os`/`arch`。
  - `store`：`path`/`size_bytes`/`schema_version`/`movies{success,pending,manual}`/`libraries`/`task_records`/`scheduled_tasks{total,enabled}`。
  - `runtime`：`scan_running`，`probe{running,total,done,failed,started_at,finished_at,error}`，`scrape{running,kind,total,done,failed,started_at}`。
  - `scheduler`：数组，条目为 `id`/`name`/`type`/`cron`/`enabled`/`last_run_at`/`last_status`/`last_message`，启用任务附 `next_run`（服务器本地时区计算后的 RFC3339）。
  - `webhook{targets,enabled_targets,multi_target}`、`image_cache{enabled,dir,files,bytes,max_bytes}`、`ffprobe{path,error}`。
- 读取数据库结构版本/文件信息失败时返回 500，不返回部分推测值；单个运行中任务的状态是读取瞬间快照，不做一致性等待。
- 展示位置只有总览「服务状态」单块面板（2026-11-10 起诊断页与侧边栏入口已移除）：面板合并本接口证据与 `GET /api/admin/settings` 的启动配置（监听地址/数据库路径/缓存与 Redis/会话期限/ffprobe 路径与错误/特征回填），只读刷新，不提供「一键修复」、远程探测或自动变更范围。`GET /api/admin/settings` 接口本身保留。

### 4.14 Webhook 投递历史（N-04）

- 记录点：业务事件在 `send` 返回后按目标逐行写入；管理员测试消息（任意 draft 地址）不记录。写入 best-effort，失败只记日志，不回滚业务结果、不触发重发。删除影片联动事件（`item.deleted`）与其它事件同一路径记录（2026-11-10 修复：此前只发 webhook 不写历史）；未订阅（`disabled`）或源路径不是绝对 `.strm`（`skipped`）仍不写行。
- 字段白名单：`event`/`item_id`/`target_id`/`status`/`error_code`/`created_at`。不存接收地址、请求体、响应体或响应头。
- `status`：`sent`（接收端已确认）/`failed`/`skipped_budget`；`error_code` 为稳定分类。
- `GET /api/admin/webhook/deliveries?limit=`：`limit` 为 1–500 的整数，默认 100；返回 `{"items":[{"id","event","item_id","target_id","status","error_code","created_at"}],"retention":{"max_rows":1000,"days":7}}`，按 `id` 倒序。
- `DELETE /api/admin/webhook/deliveries`：清空历史，返回 `{"cleared":n}`；只删除历史记录，不重发、不回滚业务、不影响目标配置。
- 留存：最多 1000 条且 7 天，任一超限即淘汰；不建 outbox、不自动重试。非管理员访问返回 403。

### 4.16 Web 管理界面仅管理员登录

- `/admin` 管理台与 `/` 登录页只接受 `Policy.IsAdministrator=true` 的账户；密码正确的普通用户不会获得管理台入口，登录页提示“该账户不是管理员，Web 管理界面仅对管理员开放”，且不写入 `emby_token`。
- 已有普通用户 token 直接访问 `/admin` 时，前端清除本机凭据并回到登录页；后端管理端点继续由 `requireAdmin` 返回 403，不依赖前端拦截。
- `POST /Users/AuthenticateByName` 的响应结构不变（仍返回 Emby 兼容的 `User.Policy`），普通用户 token 仍可用于 Emby 客户端播放；本限制只作用于 Web 管理界面。
- 登录页与管理台的判定都取同一份 `/Users/Me` 策略，不新增端点、不新增字段。

### 4.17 Web 媒体墙的 Emby 浏览链路

- Web 媒体墙正常浏览直接使用 `/emby` 前缀的兼容端点及原生 DTO：`Users/Me`、用户 `Views` / `Items`、单条详情 / `Collections` 和 `Items/{id}/Images/*`。搜索、分类、排序与分页使用 Emby 查询参数，不再由 `/api/admin/items` 适配浏览结果。
- 收藏、已看和喜好通过当前用户的 `FavoriteItems` / `PlayedItems` / `Items/{id}/Rating` 写入；播放通过 `PlaybackInfo` 协商，使用返回的直流地址，并按顺序发送 `Sessions/Playing`、`Progress`、`Stopped`。视频预览使用现有 `ThumbnailSet` / `Images/Thumbnail` 兼容端点。
- 管理字段（未刮削、需处理、NFO 锁、索引维护等）不冒充 Emby 字段。「待处理」改走管理列表 `/api/admin/items`，保留库和搜索范围。`status=pending` 兼容旧书签（所有待刮削影片），`unscraped` 取从未刮削，`needs_attention` 取有刮削历史或错误的待刮削影片，`index_recovery` 取有索引失败记录的条目。`library_id` 接受内部 ID 或 Emby 媒体库 ID。点卡片进入原有编辑、刮削确认或恢复入口；`GET /api/admin/items/{id}/detail?recovery=1` 在可读时附上当前 NFO 的摘要供既有恢复 POST 做冲突校验。普通 Emby 浏览的可见性不变。
- 日志 SSE 仍只更新文本。批量刮削与头像补全共用 `GET /api/admin/scrape/progress/stream`：管理员会话经 `X-Emby-Token` 读取 `event: progress`（与 `/scrape/progress` 相同的完整快照），首发当前状态、随后状态变化时推送，可合并中间更新，空闲或任务结束后关闭，不提供游标或重放。运行中发送心跳并复核会话和管理员权限；非鉴权断流回退原进度轮询。管理写操作仍为普通 HTTP，断线不自动重放；总览与防火墙保留低频轮询，总览的会话、任务和最近活动卡片在后台标签暂停刷新。

### 4.18 Web 媒体墙合集浏览（2026-11-12）

- 媒体墙新增“影片 / 合集”视图切换，纯前端状态：`?view=collections` 为合集列表，`?view=collections&collection=boxset:<base64url(name)>` 为合集成员列表；切换视图只改查询参数，不新增端点。
- 合集列表直接查 `Users/{uid}/Items?IncludeItemTypes=BoxSet&Recursive=true`，不带影片库 `ParentId`、影片 `Filters` 或 `MediaSources` 字段；`views` 中 `CollectionType=boxsets`（`Id=boxsets`）的虚拟合集库不参与影片库筛选，`library_id=boxsets` 的旧书签会归一化为合集视图。
- 合集成员列表按 `ParentId=<合集 ID>` + `IncludeItemTypes=Movie` 查询，保留全部 / 收藏 / 已看 / 未看筛选与搜索，成员属于全局可见范围而非单一媒体库，因此不展示媒体库选择。
- 合集后端仅支持标题排序，故合集视图的排序固定为“标题 A–Z / Z–A”（`SortBy=SortName`），非法或影片排序参数在进入时被清洗，不回退 `DateCreated`。
- 合集卡片为原生 `button`（可 Tab 聚焦、回车/空格打开），带合集角标与成员数，不显示快捷播放、探测、重读或批量维护入口；影片索引的批量维护与翻译仅在影片视图出现。
- 返回合集按历史回退恢复进入前的筛选；直接打开合集链接而无历史时只清除 `collection` 参数，不影响影片视图。

### 4.19 合集自动拼接封面（管理面，2026-11-12）

- 管理端点全部走 `/api/admin` 组的 `requireAuth` + `requireAdmin` + 审计：`POST /api/admin/collection-cover/run`、`GET /api/admin/collection-cover/status`、`POST /api/admin/collection-cover/cancel`、`GET /api/admin/collection-cover/preview`、`POST /api/admin/collection-cover/revert`、`GET /api/admin/collection-cover/settings`、`PUT /api/admin/collection-cover/settings`。这些是后台契约，不属于 Emby 兼容承诺。
- `run` 请求体只接受 `collections`（数组）或 `all`（布尔）二选一，另可选 `apply`、`overwrite`、`quality`（1..100）、`width` / `height`（64..4096）、`reflection`。未知字段、同时给 `collections` 与 `all`、两者都不给、空合集名、越界数值一律 400 `INVALID_REQUEST`，不做静默兜底。
- `run` 返回 202 与任务快照；同一时刻只允许一个合集封面任务，占用时 409 `CONFLICT`。`status` 需 `task_id` 与 `instance_id` 双匹配，否则 404 `NOT_FOUND`。`cancel` 对已结束任务返回 409。
- `GET /api/admin/collection-cover/info?collection=<名称>` 只读返回封面来源 `source`（`collage`、`custom`、`representative`、`none`）和是否有受保护记录 `protected`，不返回文件路径。
- `preview` 用 `?collection=<名称>` 直接返回生成的 WebP（`Cache-Control: no-store`），不写库、不发布；合集不存在 404，无可解码海报 404 且错误消息说明原因。
- `apply` 默认不覆盖既有自定义封面：只有当库中已有记录的 `algorithm` 不是 `emby-strip-4col-v1` 时才跳过，必须显式 `overwrite=true` 才替换。`revert` 删除生效记录，合集 Primary 回退到代表海报。
- 生效后 `ImageTags.Primary` 指向生成的封面文件，`PrimaryImageAspectRatio` 取该文件真实比例（≈1.7778）；`boxsets` 虚拟库封面取第一个有生效封面的合集。
- 生成文件写在数据库同级的 `collection-covers/` 目录，使用临时文件 + 原子改名；源海报文件只读，不会被修改。
- `settings` 读写自动触发开关：`GET` 返回 `{"auto":bool}`，`PUT` 只接受 `{"auto":bool}`（`auto` 必填，未知字段或非布尔值 400 `INVALID_REQUEST`）。开关落 DB 设置项 `collection.cover_auto`，**默认 `true`**（读不到设置时按关闭处理，不主动改数据）。为 `true` 时，扫描无错且索引确有变更（`IndexChanged`）后自动排一个 `apply` 任务（不记任务历史行，`GET .../status` 返回的 `task_id` 为 0；手动 `run` 才记）；内容未变的合集按 `SourceHash` 判 `up to date` 直接跳过，已有自定义封面照旧保留，手动任务在跑时自动触发让位。

### 4.19.1 媒体库自动拼接封面（管理面，2026-11-13）

与 §4.19 同一套拼贴，输出改为 Emby/Jellyfin 给媒体库文件夹用的 **960×540**。端点同样在 `/api/admin` 组下（`requireAuth` + `requireAdmin` + 审计）：`POST /api/admin/library-cover/run`、`GET /api/admin/library-cover/status`、`POST /api/admin/library-cover/cancel`、`GET /api/admin/library-cover/preview`、`POST /api/admin/library-cover/revert`、`GET /api/admin/library-cover/settings`、`PUT /api/admin/library-cover/settings`。

- `run` 请求体用 `libraries`（内部库 id 数组，元素须 > 0）或 `all` 二选一，其余可选字段与 `collection-cover/run` 相同（`apply`、`overwrite`、`quality`、`width`、`height`、`reflection`）。未知字段、两者同给或都不给、id ≤ 0、越界数值一律 400 `INVALID_REQUEST`。
- `status` / `cancel` **与合集封面共用同一个任务槽**（`coverTaskStatus` 用 `kind` 区分 `collection` / `library` / `mixed`），因此任意时刻最多一个封面任务；占用时 `run` 返回 409 `CONFLICT`。
- `GET /api/admin/library-cover/info?library=<内部 id>` 只读返回 `source`（`upload`、`directory`、`collage`、`representative`、`none`），不返回文件路径。
- `preview` 用 `?library=<内部 id>` 返回 WebP（`Cache-Control: no-store`）；库不存在或无可解码海报 404。
- `apply` 的保护条件是「库根目录已有自定义封面」：`library-cover.webp`（管理端上传）或 `poster/folder/cover/default` 任一存在即跳过，记 `skipped` + `custom cover kept`，不写生效记录。
- 生效后媒体库封面解析优先级为：管理端上传 → 库根目录自带海报 → **生成的 960×540 拼贴** → 库内代表图。`Library/MediaFolders` 与 `Views` 的 `CollectionFolder` DTO 暴露 `ImageTags.Primary` 与 `PrimaryImageAspectRatio`（≈1.7778）。
- `settings` 落 DB 设置项 `library.cover_auto`，**默认 `true`**，与 `collection.cover_auto` 相互独立。扫描后若两个开关都开，两类目标合并进**同一个**后台任务（单任务槽决定的实现约束）。
- 生效记录落 `library_covers` 表；生成文件写在数据库同级 `library-covers/`，同样走临时文件 + 原子改名，源海报只读。

### 4.20 与官方 RestAPI 文档对齐（2026-11-13）

依据 `/root/src/EmbyRestApiDocs`（`index.json`：70 services / 548 endpoints）逐条核对后，按用户要求「严格按文档」修正以下既有偏差。审计明细见 `EMBY-COMPAT-AUDIT.md`。

以文档为准的修正：

| 项 | 修正前 | 修正后（= 文档） |
|---|---|---|
| 图片 HEAD | 未注册，客户端 `HEAD /Items/:id/Images/:kind` 得 404 | GET 图片路由（含 `Images/Thumbnail`）与 `/System/Ping` 自动挂同 handler 的 HEAD 变体 |
| `PublicSystemInfo` | 出 `ProductName`，缺 `LocalAddress`/`WanAddress` | 严格七字段，不含 `ProductName` |
| `SystemInfo` | 21 字段 | 按文档 36 字段补齐（`PackageName`/`WebSocketPortNumber`/各 `*Path`/`WakeOnLanInfo` 等；无实现的用零值） |
| `AuthenticationResult` | 缺 `SessionInfo` | 出 `SessionInfo`（`Id` 每登录新签发；`Client`/`DeviceName`/`DeviceId`/`ApplicationVersion` 回显请求头） |
| `PlaybackInfoResponse` | 缺 `ErrorCode` | 出 `ErrorCode`（成功路径空串） |
| `UserItemDataDto` | 缺 `Rating`/`UnplayedItemCount`/`Key` | 三项补齐；`Rating` 由赞/踩派生（10/1/0），`Key` 等于 `ItemId` |
| 播放上报与 Capabilities、Logout | 204 | **200**（文档 SessionsService / PlaystateService 写「200（无返回内容）」） |
| 图片画质默认值 | `imageutil` 通用默认 82 | 图片端点缺省 90（文档 ImageService「0–100，默认 90」）；预热档位同步改 90 以保证变体命中 |
| 图片 `?tag=` | 忽略 | 等于当前 `ImageTag` 时返回 `public, max-age=31536000, immutable` |

两点明确边界：

- 自有 `/api/auth/*` 契约**不受影响**：`POST /api/auth/logout` 仍是 204（`/Sessions/Logout` 走独立 handler 返回 200），`POST /api/auth/initialize` 仍是 204。Emby 兼容端点与自有管理端点各用各的状态码。
- 未按文档改的部分：`?tag=` 只改缓存头不改 304 语义（强缓存不等于 304，首个请求必须拿到字节）；`UserData` 的 `Likes`（3.x 语义）与 `Rating`（4.x 数值）并存，因为自有前端读 `Likes`。

本次修正使 §5「不改变状态码」的约束在 Emby 兼容面上做了一次**明确登记的例外**：只把文档写 200 的端点从 204 改为 200，其它状态码不变。

### 4.21 补齐的 Emby 兼容端点（2026-11-13）

4.20 只修正了「已实现端点」的形状。本节登记**新增**的 30 条端点——它们此前一律 404，导致第三方客户端在对应页面报错或空白。全部按 `/root/src/EmbyRestApiDocs` 的路径与响应形状实现，实现集中在 `internal/server/emby_extra.go`、`internal/server/library.go`、`internal/server/userdata.go`、`internal/server/media.go`。

**一、结构上无数据，返回空集合（9 条）**

本项目是电影库，没有主题曲、预告片、剧集、主题媒体等概念，这些端点返回空集合而不是 404——客户端拿到空列表会显示「无内容」，拿到 404 会报错。

| 端点 | 响应 |
|---|---|
| `GET /Items/:id/ThemeMedia` | `AllThemeMediaResult`：`ThemeVideosResult`/`ThemeSongsResult`/`SoundtrackSongsResult` 三段，各 `{OwnerId:0, Items:[], TotalRecordCount:0}` |
| `GET /Items/:id/ThemeSongs`、`/ThemeVideos` | 单个 `ThemeMediaResult`，空 |
| `GET /Users/:uid/Items/:id/Intros`、`/LocalTrailers`、`/SpecialFeatures` | 空 `QueryResult` |
| `GET /Shows/:id/Seasons`、`/Shows/:id/Episodes`、`/Shows/Upcoming` | 空 `QueryResult` |

`GET /Movies/:id/Similar` 也在此组新增，但它**有真实数据**：复用既有的 `similar` 逻辑（按流派/标签/制片商交集排序），与 `/Items/:id/Similar` 同源。

**二、复用既有聚合的真实数据（7 条）**

| 端点 | 数据来源 |
|---|---|
| `GET /Users/:uid/Items/Root` | 固定根 `{Id:"0", Name:<serverName>, Type:"AggregateFolder", IsFolder:true}` |
| `GET /Library/MediaFolders` | `db.Libraries()` → `QueryResult`；与 `/Users/:uid/Views` 同源但形状是 `QueryResult`，且不含「合集」虚拟视图 |
| `GET /Tags`、`/Studios`、`/Persons` | `EntityNamesVisible` 聚合；`/Persons` 走 `movie_actors` 特例；`/Tags` 将当前实际存在的 `中文字幕`、`中文无码`、`无码破解` 固定置前（§4.23）。响应 `{Id, Name, Type, IsFolder:false, ServerId}` |
| `GET /Genres/:name` | 单个 `BaseItemDto`；名称大小写不敏感匹配，未命中 **404** |
| `GET /Items/:id/Ancestors` | 影片 → 所属合集（若有）→ 所属媒体库；影片不存在或不可见 **404** |

**三、用户数据与旧式上报（6 条）**

| 端点 | 行为 |
|---|---|
| `GET /Users/:uid/Items/:id/UserData` | 返回 `UserItemDataDto`（文档只登记了 POST，GET 是客户端实际会调的补充） |
| `POST /Users/:uid/Items/:id/UserData` | body 可含 `Played`/`IsFavorite`/`Rating`/`Likes` 任意子集，逐字段应用后返回 **200 空 body**；`Likes`(bool) 优先于 `Rating`(数值) |
| `POST /Users/:uid/PlayingItems/:id`、`/Progress`、`/Delete`、`DELETE /Users/:uid/PlayingItems/:id` | 旧式上报族，与 `/Sessions/Playing*` 共用同一条落库路径（`applyPlaybackEvent`），全部 200 |

`Rating` 与内部赞/踩的映射：`>5 → 赞 → 回读 10`，`0<r<=5 → 踩 → 回读 1`，`0 → 未评 → 回读 0`。

**四、需要新查询的会话与密钥（7 条）**

| 端点 | 行为 |
|---|---|
| `GET /Sessions` | 仅列出未停止且最近 5 分钟内收到开始或进度上报的会话；超时只影响列表，不写入停止事件或更改播放记录；非管理员只看到自己的会话；每条带 `NowPlayingItem`（不可见影片整条跳过）；无会话返回 `[]` 而非 `null` |
| `GET /Auth/Keys` | 管理员；返回 `{Id, AppName, CreatedDate, DeviceId, DeviceName, AppVersion}` 数组 |
| `POST /Auth/Keys?App=` | 管理员；`App` 为空 **400**；成功 200 空 body |
| `DELETE /Auth/Keys/:key`、`POST /Auth/Keys/:key/Delete` | 管理员；不存在 **404**，成功 200 |
| `GET /Years`、`/OfficialRatings` | 从 `movies.year` / `movies.official_rating` 去重聚合；`/Years` 按数值倒序 |

`/Auth/Keys` 三条的管理员限制在 handler 内判定（`embyRoute.auth` 只有「要认证/不要认证」两态），非管理员返回 **403** `{"error":"administrator required","code":"ADMIN_REQUIRED"}`——与文档「administrator」标注一致。

**仍不实现的（有意）**：字幕 `GET /Videos/{Id}/{MediaSourceId}/Subtitles/{Index}/Stream.{Format}`——探测器只记录「是否内嵌」，不保存外挂字幕文件路径，物理上无法对外提供；Live TV / DLNA / 音乐 / 插件 / Sync / 播放列表不在本项目范围；管理面走自有 `/api/admin/*`，不重复实现 Emby 管理端点。

回归测试见 `internal/server/emby_doc_endpoints_test.go`（7 个用例，逐条断言文档形状）。

### 4.22 Emby WebSocket（2026-12-18）

实现为真实 WebSocket 升级端点（成熟库 `github.com/coder/websocket`，不手写 RFC 6455），复用 Emby 认证与 API 密钥 scope：

- 端点：`GET /embywebsocket` 与 `GET /emby/embywebsocket`（Gin 路由大小写敏感，混合大小写返回 404）。根路径 `/` 仍是 Web 管理首页，不承载 WebSocket。
- 握手：需有效的 Emby 登录会话（受过期/撤销约束）或已注册的 Emby API 密钥；匿名、过期、撤销、无效 token 返回 `401 AUTH_INVALID`；API 密钥访问管理面仍为 `403 API_KEY_SCOPE`，但可升级这两个路径；服务已开始关停后升级返回 `503 UNAVAILABLE`。协议查询参数 `api_key`、`deviceId` 均接受，`deviceId` 仅作为协议兼容参数接收，不参与校验或会话绑定。
- 线协议：服务端发送 UTF-8 JSON **Text** 帧，信封固定为 `{"MessageType":"...","Data":...}`；客户端入站消息（包括 SDK 的二进制 JSON 动作帧）会被读取但忽略，不改变服务端状态。服务不主动发应用层 ping/heartbeat；协议级 ping/pong 由库处理。默认校验浏览器 Origin 同源；无 Origin 的原生客户端允许。单条入站消息上限 32 KiB，超限由库以 `1009` 关闭连接。
- 已实现的服务端事件：
  - `UserDataChanged`：仅在已提交的已看/未看、收藏、评分（赞/踩）或播放进度/开始/停止发生变化后发送；`Data` 为 `{"UserId":"<十进制用户ID>","UserDataList":[<UserItemDataDto>]}`，每个事件固定一条更新，元素形状与 `GET /Users/{uid}/Items/:id/UserData` 相同。只发给同一 `UserId` 的连接，从不跨用户广播。写失败、对象不存在或当前用户不可见、值未变化、重复 `Stopped` 或停止后的迟到进度都不会发送；`UserData` 批量接口按实际提交的字段逐个发送已提交快照，部分成功只报告已提交字段。每条连接发送前重新验证会话/密钥，过期或撤销后断开而不是投递。`HideFromResume` 不产生该事件。
  - `ServerShuttingDown`：仅在 `BeginShutdown` 真实关停生命周期发送一次，`Data` 为空字符串；对所有在线连接尽力投递（总预算 3 秒）后关闭，随后拒绝新升级并等待连接退出。普通请求错误、重启探测或进程退出不伪造此事件。
- 明确不支持/未发送：`RestartRequired`、`ServerRestarting`、`UserUpdated`、`UserDeleted`、`NotificationAdded`、`NotificationUpdated`、`NotificationsMarkedRead`、`Play`、`Playstate`、`GeneralCommand`、`Sessions`、`SessionEnded`、`LibraryChanged`、`ScheduledTaskEnded`、`PackageInstallCompleted`、`PluginUninstalled`、`SyncJob*` 等没有当前业务事件源或没有安全绑定依据的消息；不实现客户端动作帧的副作用。
- **远控（Play/Playstate/GeneralCommand）明确缺口：**握手只有用户凭据与可选 `deviceId`，没有可校验的 session/PlaySessionId；`GET /Sessions` 的 `Id` 是客户端播放上报的 `PlaySessionId`，`AuthenticationResult.SessionInfo.Id` 每次登录随机生成且不落库；同一用户/设备可同时存在多个 WS 连接；`SupportsRemoteControl` 恒为 `false`、`SupportedCommands` 恒为 `[]`，`POST /Sessions/Capabilities` 与 `/Sessions/Capabilities/Full` 仍是 no-op。因此无法把 WS 连接精确绑定到某个可控会话，本服务不发送 `Play`/`Playstate`/`GeneralCommand`，不按用户广播伪装远控，也未新增带 `{Id}` 的远控 REST 端点（`POST /Sessions/{Id}/Command*`、`POST /Sessions/{Id}/Playing`、`POST /Sessions/{Id}/Playing/{Command}`、`POST /Sessions/{Id}/System/{Command}`）；既有 `POST /Sessions/Playing*` 仍只是客户端播放上报。后续若实现远控，需要先有可持久化的设备会话表并在握手/能力上报中携带可验证的 session 标识。
- 生命周期：连接登记进入现有后台 worker 准入与等待；停机发送 `ServerShuttingDown` 并关闭，`WaitBackground` 可等待处理 handler 退出。客户端断开后由 hub 清理，不泄漏连接。
- 回归测试：`internal/server/websocket_test.go`（真实 HTTP 升级、帧、鉴权、事件隔离、无写入不通知、凭据重验证、关停/断开清理、超限入站、URL 日志脱敏）；路由与 scope 冻结在 `api_contract_test.go`、`api_key_scope_test.go`。

### 4.23 同目录 STRM 多版本（2026-12-22）

- **目录约定（仅同目录、白名单成员）**：版本组由同一目录内的 `<folder>.strm`（可选锚点）、`<folder>-C.strm`、`<folder>-UC.strm`、`<folder>-U.strm`（大小写不敏感）及 `<folder> - <label>.strm`（非空 label）组成；成员 basename 必须精确匹配目录名及白名单后缀。没有无后缀锚点时，C/UC/U/label 成员仍归为一部影片（仅一个成员也保持该组身份）；不会猜测同名不同目录或并列目录。其它文件（包括 `-CD<n>`、不在白名单的后缀和同目录其它影片）不并入。新组或默认成员路径缺失时，按无标锚点、C、UC、U、其它标签的固定顺序选择第一个有效 HTTP(S) 成员；已有默认成员文件存在且地址有效时保持不变，后来新增无标文件不会夺走默认；已有默认文件存在但地址无效时整组跳过并保留旧索引/基线（`incomplete`），不自动改默认。
- **V 特典版**：目录名匹配 `<字母数字前缀>-<ASCII 数字>`（前缀至少含一个英文字母）时，文件名精确等于 `<folder>V.strm` 的同目录文件也进入版本组，允许没有无标锚点。大写 `V` 必须紧跟数字；`<folder>-V.strm`、`<folder>v.strm`、番号不匹配及跨目录文件不因本规则合并。V 与普通标签同级，不参与 C/UC/U 影片级派生标签；其播放源 `Name` 为 `特典版`，沿用非锚点的路径稳定 `MediaSourceId` 及逐源媒体参数语义。
- **与 CD 分段互不混排**：带 `-CD<数字>` 的 `.strm` 永不进入版本组，原有 CD 分组/主分段/`AdditionalParts`/`RescanOne` 单独扫描语义不变，本版本不做版本与 multipart 混排；同一目录同时存在 CD 文件与版本文件时按各自规则独立分组。
- **数据归属与身份**：版本组只保留一个 `movies` 影片行，`version_group_key` 是目录级稳定键；默认源切换、锚点删除或成员替换不改变影片 ID、收藏、播放进度、播放历史和人工元数据。仅剩无标锚点、没有其它版本成员的组仍保留组身份（后续加入成员继续沿用影片 ID），但派生标签为空、按普通单影片标记/刮削语义处理。备用版本持久化在 `alternate_versions`，C/UC/U 的影片级派生标签持久化在 `version_tags`，不写入共享 NFO 的手工标签或 AutoMarks。共享 NFO 固定为 `<folder>.nfo` 且是刮削/编辑写入目标；若共享 NFO 缺失且只有一个旧版本 NFO，只读其元数据且不把它作为写入目标；多个旧版本 NFO 冲突时报告 incomplete/conflict 并保留旧索引。
- **扫描与标签语义**：全量、增量与 `RescanOne`/`ReindexOne` 采用同口径版本组构建；`RefreshScrapeWrites` 只做定向索引更新，不重新枚举成员。组成员作为依赖原子提交；无效协议成员不公布为可播放版本但仍留在基线。共享 NFO/成员读失败或冲突不会静默清空既有索引；含版本成员的组刮削写入共享 NFO，不按单个成员新写自动版本标签或角标，既有 `AutoMarks` 与手工标签保留。有效 HTTP(S) 的 `-C`、`-UC`、`-U` 成员分别贡献影片级 `中文字幕`、`中文无码`、`无码破解`（表示电影至少有一个对应后缀版本，不是默认播放源属性）；详情/列表 `Tags`/`TagItems`、`Tags`/`TagIds` 过滤、`IncludeItemTypes=Tag` 与 `GET /Tags` 均使用手工标签和派生标签的并集。`GET /Tags` 只展示当前可见影片实际存在的标签；`SearchTerm` 过滤后，将实际存在的三个特殊标签按 `中文字幕`、`中文无码`、`无码破解` 固定置前，再对普通标签排序（`Descending` 仅反转普通标签部分）并分页；手工同名标签按名称照常展示和去重，不按来源区分，不制造不存在的空标签，未授权用户不可见。
- **旧同目录重复条目保护**：若此前同目录文件曾各自登记为独立电影，在形成/重建版本组时，若旧行位于候选成员路径且存在实际 `userdata`、`playback_sessions` 播放历史或 `status=manual`（人工录入元数据），该旧行不会被其它影片 ID 覆盖或删除：首次识别若命中的默认路径就是该旧行，则沿用其 ID 与用户数据作为组影片；其余受保护候选不并入版本列表，在本次提交 `conflicts` 报告（`用户数据或播放历史` / `人工录入元数据`）；已存在组的默认成员失效而按顺序重选时，若唯一候选会占用另一受保护旧行，则整组跳过并报告冲突，不偷换 ID。无使用痕迹的旧重复行在已证实组事务内淘汰。保护范围仅冲突路径，不表示整组旧数据不变；未冲突成员照常合并；冲突旧行仍保持独立影片可见/可播放；仅在组重建提交时报告冲突，未变化组按 unchanged 跳过不重复报告，人工处理前旧行一直保留。
- **MediaSource 表示**：详情、列表 `Fields=MediaSources`、`Resume`、`Latest` 和 `PlaybackInfo` 返回默认源在前、备用版本随后。无标 `<folder>.strm` 保留 `mediasource_<movieID>`（仅绑定该路径）；非锚点版本源使用 `mediasource_alt_<sha256(path) 前 8 字节 hex>`，包括被提升为默认的源，ID 不随排序或默认切换改变。无后缀单源和组内无标锚点的 `Name` 为 `原版`（锚点即使是备用源也相同）；带后缀的组内源保留 `中文字幕`/`中文无码`/`无码破解`/`特典版` 或原 label，CD 分段的基础名称不变。若该源有通过 STRM 绑定校验的探测结果且含有效视频宽高，`Name` 附加 ` · <画质>`（如 `原版 · 4K`、`特典版 · 1080p`），与整个基础名称相同则不重复添加。仅当该源 STRM 文件名或已探测媒体文件名含独立的 `BluRay` / `Blu-ray` 标记时，再附加 ` · 蓝光`；不从 URL 查询、分辨率、码率或容器推断蓝光。没有匹配探测结果时保留基础名称。`ItemId` 是数字影片 ID；`DirectStreamUrl` 按当前请求附加凭据。版本无自身 `mediainfo.json` 时只返回通用视频轨和零时长，不借用其它版本技术参数；共享 NFO 探测信息只有在 ProbeURL/ProbeHash 与该源匹配时才可复用，无标锚点保留旧 NFO 技术兼容。
- **媒体探测**：批量（含计划任务）和单条探测都逐个处理已索引的可播放版本，`total` 按 STRM 文件计数。仅默认源更新共享 NFO，其余版本各写自己的 `mediainfo.json`；单条成功列表用 `files[].kind=version` 区分备用版本与 CD 分段。补缺模式独立核对各源绑定，既有默认源已探测时，只补缺失或失效的版本。有效旁文件包含容器总码率时，播放源 `Bitrate` 优先使用该值；没有可用值则按该源可用的轨道码率汇总，仍未知则省略，不继承默认源码率。分段和备用版本写不出自己的旁文件时，按该文件失败计数，不撤销其它文件的成功。
- **播放选择**：`GET|HEAD /Videos/:id/stream[.ext]` 不传 `MediaSourceId` 播当前默认源；显式 `MediaSourceId` 必须精确匹配组内某个当前源（无标锚点为 `mediasource_<movieID>`，C/UC/U/label 为 `mediasource_alt_<hash>`）并 302 到该版本真实地址；未知、跨影片、已删除或格式非法的 ID 一律 404 `NOT_FOUND` 且不设置 `Location`，不回退默认源。删除默认源后未指定 `MediaSourceId` 跟随新默认源；被删除源的原 ID 与原地址 404。虚拟 CD 分段 ID（`part-<movieID>-<part>`）保持既有行为，仅接受其自身 `mediasource_<partID>`。未授权媒体库仍 404，匿名仍 401。
- **PlaybackInfo**：`GET|POST /Items/:id/PlaybackInfo`（及 `/Users/:uid/Items/:id/PlaybackInfo`）支持 `MediaSourceId`：GET 可在 query 传入，POST 可在 query 或 JSON 字符串字段 `MediaSourceId` 中传入；同时给出且非空时两者必须一致，冲突返回 400，一致时按该 ID 选择。给出有效选择时仅返回选中源的 `MediaSources`（仍为数组）及 `PlaySessionId`/`ErrorCode` 三字段；不传或为空时返回完整列表（主源在前）。选择无效/跨影片/已删除返回 404，不回退主列表或主源。响应仍不按 `DeviceProfile` 转码协商，`DirectPlay/DirectStream=true`、`Transcoding=false` 不变。
- **用户状态与预览**：用户状态（收藏、已看、播放进度、播放历史）本轮仍按影片共享，不做版本级进度，也不提供后台版本管理 UI/编辑接口。预览（`ThumbnailSet`、`index.bif`/sprite）仍只针对当前默认源；sprite 端点 `MediaSourceId` 仅接受当前默认源的 ID（或省略），非默认源、已删除源或不存在的 ID 返回 404，不会把主预览当作备用版本预览或反之。

### 4.24 媒体库多文件夹与路径编辑（2026-12-23）

- **存储与兼容**：`library_paths(library_id, path UNIQUE, position)` 持久化一个媒体库的完整根目录列表。`libraries.path` 保留并始终等于首个根目录；库对象新增 `Paths` 数组（按优先级顺序），旧 `Path` 字段与语义不变。`GET /api/admin/libraries` 的每项同时返回 `Path`、`Paths`。
- **创建**：`POST /api/admin/libraries` 请求体支持 `{Name, Paths:[...]}`，并兼容旧的 `{Name, Path}`（`Paths` 缺失时把 `Path` 当作唯一根目录；两者同给时以 `Paths` 为准）。成功返回含 `Id`、`Name`、`Path`、`Paths` 的库对象。
- **更新**：`PUT /api/admin/libraries/:id` 请求体 `{Name, Paths:[...]}`，同样兼容单个 `Path`。一次事务内替换名称与完整根目录列表并返回库对象；不触发扫描。未知/禁用的库返回 404；非法输入返回 400；与其它库冲突返回 409。
- **边界校验（只校验一次）**：名称去空白后必须非空；至少一个根目录；每个路径去空白、解析为绝对且干净的路径，必须存在且为目录；同一库内不允许重复、互为父子或经符号链接解析后相同的根目录。不同库之间不允许根目录相同、互为父子或经真实路径重叠；候选根目录（含其真实路径）也不能包含另一媒体库已索引的 `movies.source_path`，否则返回 409。失败不修改现有库。
- **扫描语义**：一个媒体库的全部当前根目录在单次扫描中合并为同一份完整 inventory，统一提交组与清理，绝不逐根扫描后互相清理。添加新根不会删除旧根影片。保存更新不扫描：被移除旧根的影片保留在索引中，直到后续对当前根目录的**完整扫描**（含根切换后的扫描）才按既有 reconciliation 删除；任何当前根不存在/不可枚举/不是目录，或扫描期间根目录列表/身份发生变化，都按 incomplete 处理且不执行清理。扫描使用更新后的当前根目录列表，修改路径并完成扫描后新目录可入库。
- **封面与派生文件**：上传封面仍落在首个根目录；自动封面解析按根目录顺序查找上传图与目录海报，任一当前根目录存在自定义封面时保留。影片海报/sprite/刮削刷新等按影片 `SourcePath` 所属的当前根目录选择输出位置，旧的“仅首根”归属不再适用；广告/预览等写回仍校验来源属于当前根目录。
- **管理页面**：媒体库卡片展示全部根目录并提供管理员「编辑」弹窗，可修改名称、增删/排序多个文件夹；新增媒体库表单支持添加/移除多个文件夹。媒体库页保留单库扫描、封面、顺序与删除等既有操作。

## 5. 变更规则

- **允许（增量）**：新增端点、新增 JSON 字段、新增可选查询参数/请求头、新增 `code`。
- **禁止（同一主版本内）**：删除/改名已发布字段、改变状态码或 `code` 语义、改变认证载体要求、改变 302/转发的可用前提。
- **弃用**：先登记替代路径和下线日期，运行时对旧端点回 `Deprecation`/`Sunset`/`Link` 头并以契约测试覆盖。实现至少保留到 `Sunset` 日期；破坏性变更须升主版本，提前提供迁移说明和过渡窗口。
- JSON 字段名大小写、时间格式、ticks 单位（100ns）不得变更。

### 5.1 v3.0.0 管理接口下线

以下路径不再注册，返回 404 `NOT_FOUND`，不重定向：

| 移除 | 替代 |
|---|---|
| `POST /api/admin/scan`（提前结束原定至 2027-04-01 的过渡期） | `POST /api/admin/tasks/scan`，202 后按 `task_id` 查询 `GET /api/admin/tasks/:id`；`GET /api/admin/scan/progress` 仍是全局进度。 |
| `GET/PUT /api/admin/webhook/settings` | `GET/PUT /api/admin/webhook/targets`；试发和投递历史接口不变。 |

## 6. 门禁

- 契约测试：`go test ./internal/server -run 'TestAPIContract|TestEmbyCompat' -count=1`。
- 关键路由清单在 `api_contract_test.go` 中硬编码；新增/删除路由必须同批更新测试与本文件。
- 契约测试与 CI（`.github/workflows/ci.yml`）同批跑；未通过不得打 tag。

## 相似作品排序（`GET /Items/{id}/Similar`）

候选先由 `movie_features` 倒排召回（跳过全库 >10% 的高频特征），再按可解释层级排序，数字越小越相关：

| 层级 | 条件 |
|---|---|
| 0 | 同系列：NFO `<set>` 优先，退回 `<series>`（特征标记或字段比对） |
| 1 | 同番号前缀，≥3 个字母（如 `ZOZO-226` / `ZOZO-225`） |
| 2 | 共同演员 ≥ 2 |
| 3 | 共同演员 1，且厂牌/片商/工作室相同 |
| 4 | 共同演员 1 |
| 5 | 仅类型/标签/厂商/导演特征重合，特征分 ≥ 10 |

同层内依次按：共同演员数降序 → 特征分降序 → 年份差升序 → 番号前缀 → 标题。
全库恒定的官方分级不参与打分；年份、番号前缀只作同层细分。结果只含当前账户有权限的媒体库。
