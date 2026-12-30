# Emby-go 用户手册

Emby-go 是给 **AV / FC2 类 NFO + `.strm` 媒体库** 用的轻量媒体库服务端：你把整理好的影片目录挂进来，用 Emby 客户端（或浏览器）观看海报墙；播放时服务端只做 **302 跳转**到网盘/远端真实链接，零带宽、不转码。

## 快速上手

1. **准备媒体目录**：每部影片一个文件夹，内含同名 `.strm`（内容为一行 `http(s)://` 链接；多版本见下）+ 共享 `.nfo` 元数据（多版本组为 `<目录名>.nfo`），海报可放 `poster.jpg` / `landscape.jpg` / `fanart.jpg`（也认 `folder.jpg`/`cover.jpg`）。只有 `.strm` 没有 NFO 的条目会进「待补录」，不会出现在影视列表里。
2. **启动服务**：下载 Release 二进制或 `go build -tags=nomsgpack -o metatube ./cmd/metatube`，复制 `config.example.yaml` 为私人 `config.yaml`，填好 `setup_code`（随机字符串，首次初始化必填）和端口后运行 `./metatube -c ./config.yaml`。同机浏览器打开 `http://127.0.0.1:18080/` 创建管理员（账号 ≥3 字符、密码 ≥9 字符）。
3. **建媒体库**：后台「媒体库」登记服务器上的一个或多个绝对目录（同一媒体库可包含多个文件夹），点扫描等进度完成，在「媒体墙」确认影片已入库；之后可在媒体库卡片点「编辑」修改名称或增删文件夹，保存后重新扫描。
4. **用客户端看**：Emby 客户端连接同一地址（或 `http://<host>:18080/emby`），用管理员账号登录即可浏览、续播、收藏。浏览器也可点海报直接播放，但请注意下面的限制。

## 媒体目录约定

```
ABF-018/
├── ABF-018.strm      # 可选：无标主版本（锚点），一行 http(s):// 链接
├── ABF-018.nfo       # 共享元数据：标题/流派/演员/合集/手工标签等
├── ABF-018-C.strm    # 可选版本：中文字幕
├── ABF-018-UC.strm   # 可选版本：中文无码
├── ABF-018-U.strm    # 可选版本：无码破解
├── ABF-018 - 导演剪辑.strm  # 可选版本：Emby「目录名 - 标签」
├── ABF-018.bif       # 生成视频预览后保存，与 NFO 同目录、同名
├── poster.jpg        # 可选主海报
├── landscape.jpg     # 可选宽图
└── fanart.jpg        # 可选背景图
```

- 扫描时 `http/https` + NFO → 可播放；`http(s)` 无 NFO → 待补录；`ed2k` 等其它 scheme → 不兼容，不进 Emby。
- 图片直接引用已有文件，不做格式转换（`webp/jpg/jpeg/png` 皆可）。库封面取库根 `poster`→`folder`→`cover`→`default`，没有就借库内最近入库影片的图。
- **多分段**：同目录同名基名带 `-CD<数字>` 的 `.strm` 算一部片（如 `Split-CD1/CD2/CD3`），CD1 为主，CD2+ 作分段，列表里只占一位。
- **同目录多版本（可不含无标主文件）**：同一目录的 `<目录名>.strm`（可选无标锚点）、`<目录名>-C.strm`、`<目录名>-UC.strm`、`<目录名>-U.strm`（后缀大小写不敏感）与 `<目录名> - <标签>.strm` 组成一部影片；只有 C/UC/U/标签、没有无标主文件时也照样是一部影片。新组或默认文件消失时按 无标锚点→C→UC→U→其它标签 顺序选默认源；已有可播放默认不会因后来加入无标文件而改变；默认文件仍在但地址无效时整组跳过并保留旧索引（`incomplete`）。不猜并列目录或同名不同目录，其它后缀仍是独立文件。版本组与 CD 分段独立，`-CD<数字>` 文件永不进入版本组。影片 ID、收藏、进度、播放历史在默认版本切换或文件替换后保持不变。
- **V 特典版**：目录名为 `<字母数字前缀>-<数字>`（前缀至少含一个英文字母）时，同目录且同名的 `<目录名>V.strm` 也并入版本组，例如 `START-175/START-175V.strm` 和 `ABC-175/ABC-175V.strm`。只允许大写 `V` 紧跟数字；`<目录名>-V.strm` 不并入。播放源显示「特典版」，不新增影片标签；默认源选择仍沿用上述规则，V 与普通标签同级。
- **版本标签与共享 NFO/海报**：C/UC/U 是影片级事实，分别显示为 `中文字幕`、`中文无码`、`无码破解`（表示至少有一个对应后缀版本），与 NFO 手工标签合并用于详情/列表 `Tags`、`TagItems` 和筛选；`GET /Tags` 仅列实际存在的标签，把当前实际存在的三个特殊标签按 `中文字幕`、`中文无码`、`无码破解` 固定置前，其余标签照常排序、搜索、分页；手工同名标签照常显示，不制造空标签。共享 NFO 固定为 `<目录名>.nfo`：刮削照常更新共享 NFO 元数据，但不会把某个成员的自动版本标签写进 NFO，也不会给公共海报贴单成员角标；手工标签与既有自动归属保留。共享 NFO 缺失且只有一个旧版本 NFO 时，只读其元数据、不把它当作写入目标（后续刮削创建标准共享 NFO）；存在多份旧版本 NFO 时报告冲突并保留旧索引，不自动覆盖。
- **备用版本探测与播放**：带后缀/标签的版本源没有自己的 `mediainfo.json` 时只给通用视频轨、时长为 0，不借用其它版本的音轨、时长或容器；共享 NFO 的探测信息只有记录的 ProbeURL/ProbeHash 与该源匹配时才为该版本复用；无标锚点可沿用旧共享 NFO 技术参数。客户端通过 `MediaSources` 看到当前默认源在前和各备用源；无标锚点使用 `mediasource_<movieID>` 且只绑定该文件，C/UC/U/标签源使用按路径稳定的 `mediasource_alt_*`（即使被提升为默认也不变），删除默认源不会把旧 ID 改指其它文件。版本播放进度/收藏仍按影片共享，不做版本级进度。
- **合集**：NFO `<set><name>` 自动聚合，Views 里会出现「合集」。
- **视频预览**：BIF 与对应 NFO 同目录、同基名，如 `ABF-018.nfo` / `ABF-018.bif`；媒体目录需允许服务写入。雪碧图 JPEG 和清单仍保存在数据库旁的 `video-previews`。NFO 目录内的隐藏代际备份供发布校验及失败恢复使用，勿单独删除；客户端的 `index.bif` 接口地址不变。v3.0.0 只读取当前旁车格式，发现旧版 `video-previews/<movie>/<generation>/index.bif` 时不会自动迁移或删除，需显式覆盖重建。手动移动或重命名 NFO 后需显式覆盖重建；原位置的隐藏备份不会自动跨路径删除。

## 扫描

后台可跑**增量扫描**（万级库默认、推荐）或**全量重建**；两者都会完整枚举目录，区别只在工作量：

- 增量：核对 `.strm`/NFO 摘要与持久指纹，没变化的影片组跳过，不解析 NFO、不重写、不推版本，万级库日常定时扫很快。
- 全量：重建全部索引；图片被同大小同时间原地替换时增量可能识别不到，这时改改文件时间或跑一次全量。
- 扫描中失败会保留已成功部分的结果；空库删除需手动确认，不会自动清。重扫失败不要重复整理同一批。
- **扫描和刮削是两个阶段**：扫描先建立 `.strm` 索引；没有可读 NFO 的条目会保持 `pending`，默认 Emby 列表不会显示。后台点击「开始刮削」（`scrape-start`）后，MetaTube 每成功写入一部影片的 NFO，服务端就立即定向刷新该组索引并把它转为 `success`，无需等待整批任务结束。刮削跳过、失败、NFO 未写入或索引刷新失败的条目不会冒充成功；刷新失败会保留已写入文件，并在进度中报告 `index_refresh_failed`，可之后显式重新扫描恢复。
- 刮削进度优先通过 `GET /api/admin/scrape/progress/stream`（SSE）实时推送；不支持或中途断线时，后台自动回退到 `GET /api/admin/scrape/progress` JSON 轮询。两个接口都只读，启动/取消仍使用普通 HTTP 请求。`/scrape/progress` 保留是为了脚本、旧客户端和降级路径兼容。
- 同目录多版本按组原子更新：全量/增量/单条重扫/重建在同一版本组事务内刷新版本；批量刮削定向刷新保留已有版本并失效该路径基线，之后由扫描按当前文件重建。未变化的组不写库；组指纹变化也不保证推进索引版本（只有实际新增/更新/删除才推进）。此前同目录文件曾各自登记为独立影片时，形成/重建版本组会并入无使用痕迹的旧重复行；带收藏/播放进度/播放历史或人工元数据的旧行不删除、不偷换 ID：首次识别若它就是选中的默认则沿用其 ID 与用户数据，其余受保护候选保留为独立影片并在本次扫描 `conflicts` 报告（未变化组不重复报告）；已有组默认文件消失而需重选时，若只能占用另一受保护旧行则整组跳过并报告冲突。冲突保留仅针对该冲突路径，不代表整组旧数据不变。

## 升级到 v3.0.0

- **已在 v2.4.0（SQLite schema 29）运行**：停服备份后，v3.0.0 可直接打开同一数据库，不用导入或重扫。
- **更早的数据库**：用 v2.4.0 在数据库备份的工作副本上完成迁移，核对登录、库授权和播放记录后再交给 v3.0.0。v3.0.0 不内置历史迁移，不会改写被拒绝的数据库。不要手改 `schema_migrations`。
- **全新安装**：直接用当前基线建库。Emby 客户端地址、`/emby` 前缀、大小写别名及鉴权用法不变。

升级前先停服并自行复制数据库文件及配置、人工 NFO 和图片；正常退出后再复制，回退必须恢复升级前的整套匹配副本，不能仅更换旧二进制。数据库位置以配置里的 `db_path` 为准：相对路径按进程启动目录解析，默认 `emby-go.db`；用 `deploy/install.sh` 装好后就是 `/opt/emby-go/emby-go.db`（service 的 WorkingDirectory），不是 `data/emby.db`。恢复验收至少核对四项：能正常登录、媒体库授权还在、续播位置与收藏还在、扫描后索引正常。数据库含密码与 API 密钥摘要，副本应私密存放。`reindex` 始终全量。

### 升级前检查脚本和计划任务

- **扫描**：将 `POST /api/admin/scan` 换成 `POST /api/admin/tasks/scan`，沿用原查询参数。收到 202 后，用返回的 `task_id` 轮询 `GET /api/admin/tasks/:id`，以 `succeeded` 和 `result` 判断完成情况。全局进度不代表本次任务结果。
- **Webhook**：单目标管理接口 `/api/admin/webhook/settings` 已移除。改用 `GET /api/admin/webhook/targets` 读取目标和 `config_etag`，保存整组时用 `PUT` 并带 `If-Match`。已有单目标数据库配置和 YAML 仍可读取，无需重新保存。管理员响应可能含敏感 URL，不要原样写入日志。
- **账号和密钥**：初始化只写 `users`，旧管理员表保留但不再同步。外部直写且没有 `stable_id` 的密钥不再可用，也不会自动补齐。升级前请在管理后台创建新密钥并替换脚本中的旧值。正常签发的密钥无需重建。
- **登录**：发布包和项目构建脚本不再启用 MessagePack 解码。依赖这种格式的客户端请改用 JSON 或表单。
- **计划任务**：核对媒体探测、批量刮削和头像补全，尤其是允许覆盖的全库任务。旧版可能已把无效库 ID 保存成 `0`（全部库），无法自动还原。若原意是限定媒体库，请先停用并重新选择库，再启用。

## 播放

- 媒体墙点海报用内置 ArtPlayer 播放，Emby 客户端同样走 `/Videos/{id}/stream` **302 直拉**，服务端零带宽。同目录多版本可在 `PlaybackInfo` 后带 `MediaSourceId` 选择版本；不传 `MediaSourceId` 播放当前默认源；显式传入未知/跨影片/已删除/不属于当前组的版本 ID 返回 404 且不回退默认源，被删除源的原 ID 与原地址失效。
- **浏览器无法代理**：HTTPS 后台 + HTTP 源站会被浏览器混合内容/跨域拦截；H.265/MKV 等浏览器不支持的编码也播不了。这两类情况请用 Emby 客户端。
- Emby 客户端能直连源站、支持对应编码即可播放；服务端不转码。
- 「在線播放」只在媒体墙内有效；外部客户端请走 Emby 协议入口。

## Emby 客户端接入

```
服务器地址：http://<host>:18080          # 或 http://<host>:18080/emby
账号/密码：  初始化时创建的管理员
```

已对齐的主链路：登录 → Views（库 + 合集）→ 最新/续播/推荐 → 影片列表（排序/过滤/分页/搜索）→ 详情/图片 → 相似推荐 → 播放信息 → 302 播放 → 进度/收藏/评分上报。

普通用户默认没有媒体库授权，看不到内容；请管理员在后台给账号授权。图片端点匿名公开（兼容浏览器 `<img>`），私密性不等于影片详情，敏感海报请别放。

第三方程序可用后台生成的 **Emby API 密钥**接入 Emby 兼容接口；密钥不等同管理员，访问 `/api/admin/*` 等管理面一律 403。

## 管理后台

`http://127.0.0.1:18080/admin`（**仅管理员**能登录）提供：

- 总览统计与「服务状态」面板（版本、监听地址、数据库、缓存、任务与计划任务、图片缓存等只读证据）、媒体库管理（封面卡片网格，可编辑名称与多个文件夹）、扫描/重建进度
- 媒体墙（海报墙 + 无限滚动 + 播放；筛选/搜索/排序/重读/删索引）
- 刮削（批量/单条预览确认/头像）与影片编辑（待补录也可入编辑链）
- 仅翻译（见下）、Emby API 密钥、任务/运行日志、防火墙、设置
- 防火墙把 IP 黑名单、登录记录（分页 + 按 IP/结果筛选 + 一键拉黑）和播放记录（同用户同影片合并、分页）放在一页。
- 设置分账户与安全、用户与授权、通知、日志与保留、图片缓存、索引恢复；计划任务、刮削连接与策略默认收起，按需展开即可。

窄屏（手机/平板）用抽屉菜单，触控目标至少 44px。**改了源码要重新构建并重启二进制，再刷新后台**才生效。

### 刮削（MetaTube）

在影片详情打开单条刮削预览，可改搜索条件，不用先改 NFO：

| 方式 | 标题/番号/URL | MetaTubeId |
| --- | --- | --- |
| 常规搜索 | 番号或搜索词 | 留空 |
| 指定源 | 番号或搜索词 | 源名称 |
| 精准 ID | 可留空 | `Provider1:movie-id`（源站固定 ID，不是番号） |
| 精准 URL | 完整影片源链接 | 留空 |

搜到候选看详情与差异，点「确认写入」才落盘；搜索和预览不写文件、不翻译、不下图。命中后 NFO 会存 `<uniqueid type="metatube">` 标记，后续自动预览复用它；标记或源失败不会静默换搜，可手动改条件重搜。写入遵守「只补缺失/覆盖」与字段锁。

**背景图与剧照下载：**开启刮削图片下载后，自动、批量、计划任务和手动确认默认下载上游全部剧照，去除空白、空项和重复地址，按原顺序以质量 82 自动压缩为真实 WebP，保存到 `extrafanart/fanart1.webp`、`fanart2.webp`…，不受 24 张预览上限限制。已有 JPEG 不会自动转换或删除，扫描仍兼容；同编号同时存在时优先 WebP。手动界面只预览前 24 张；勾选后仅下载所选子集，按勾选顺序编号；清除自定义选择会恢复默认全部下载。关闭图片下载时，背景图和剧照都不下载；只补缺失跳过已有目标，强制覆盖可替换，不会删除未涉及的旧尾图。下载失败会保留警告，不能仅凭“刮削成功”认定所有图片都已保存。

### 仅翻译

可独立于刮削执行：选单片或批量翻译，或建「独立翻译」计划任务。默认只翻标题（读 `<originaltitle>`）；简介翻译要显式勾选（当前 `<plot>` 可能已是译文）。只改选中非空字段，不重抓元数据/图片；失败不覆盖原文；取消只停后续，不回滚已完成。

### 字幕标记整理

影片详情维护区「字幕标记整理」：先看证据与拟提交，再确认。不需 MetaTube，不翻译/探测/下图，只处理单片现有 STRM/NFO。默认只补缺失，有标签或锁受保护；依据变化要重新预览；部分成功时归属失败需人工核对（重扫救不回归属）。

### 合集自动拼接封面

合集（NFO `<set><name>` 归并出的 BoxSet）默认借用成员里最新的那张海报当封面。合集封面模块把成员海报横向拼成一张横版封面，复刻 Emby 历史 `StripCollageBuilder` 的设计：**640×360、黑底、固定四列、底部渐隐倒影**。

只读成员海报、不改任何源文件；生成的图片落在数据库同级的 `collection-covers/` 目录，写入用临时文件 + 原子改名，中断不会留下半张图。

```bash
# 预览：只生成并返回图片，不写库、不发布（默认行为）
curl -H "X-Emby-Token: $TOKEN" \
  'http://127.0.0.1:18080/api/admin/collection-cover/preview?collection=系列A' -o cover.webp

# 批量预览：全部合集，只落文件
curl -H "X-Emby-Token: $TOKEN" -H 'Content-Type: application/json' \
  -d '{"all":true}' http://127.0.0.1:18080/api/admin/collection-cover/run

# 发布为合集 Primary（不覆盖已有自定义封面）
curl -H "X-Emby-Token: $TOKEN" -H 'Content-Type: application/json' \
  -d '{"all":true,"apply":true}' http://127.0.0.1:18080/api/admin/collection-cover/run

# 回退到代表海报
curl -H "X-Emby-Token: $TOKEN" -H 'Content-Type: application/json' \
  -d '{"all":true}' http://127.0.0.1:18080/api/admin/collection-cover/revert
```

- 参数：`collections`（数组）或 `all` 二选一；`apply`、`overwrite`、`quality`（1..100，默认 90）、`width`/`height`（64..4096，默认 640×360）、`reflection`（默认 `true`）。
- 任务异步执行，`run` 返回 202 与快照，用 `GET /collection-cover/status?task_id=..&instance_id=..` 轮询，`POST /collection-cover/cancel` 取消；同一时刻只跑一个合集封面任务。
- 缓存键含算法标识、尺寸、质量、合集名和每个成员的海报 mtime，成员变化或海报被替换后自动重生成，未变化直接复用。
- 已有自定义封面的合集默认跳过（`skipped` + `custom cover kept`），必须显式 `overwrite=true`。
- 成员顺序当前取**最新入库优先**（`id DESC`），这是本项目的兼容选择，不是已证实的 Emby 上游排序规则；`LatestVisible` 目前也没有年份/标题排序入口。
- 少于 4 张有效海报时按源码语义循环补位：1 张 `AAAA`、2 张 `ABAB`、3 张 `ABCA`、4 张 `ABCD`。

## 配置（config.yaml）

最常用几项，完整示例见 [config.example.yaml](<config.example.yaml>)：

```yaml
port: 18080               # 监听端口（数字）
debug: false              # true 开启原始请求调试日志，仅临时排障，改后重启
db_path: "emby-go.db"     # SQLite 文件
server_name: "Emby-go"    # 对外站名
setup_code: ""            # 首次初始化验证码，公网必填随机值
redis_addr: ""            # 可选 Redis；留空/不可达自动回退进程内缓存（仅单实例）
session_ttl_days: 30      # 会话有效期天，0=不过期
```

`port` 只接受数字、绑定全部网卡，不能绑回环；`server_id` 首次启动自动生成并写回配置保持稳定。改配置后重启服务。

### 调试日志

`app.log`（磁盘 `log/app-YYYY-MM-DD.log`）在普通和调试模式下都记录每个进入路由中间件的 HTTP 请求，包括图片、静态资源、进度轮询、播放和鉴权失败。每次处理结束记录方法、路由模板、HTTP 状态和耗时；未匹配路径显示 `[unmatched]`。WebSocket 与日志、刮削进度流建立时另记一条，不逐帧记录。异步任务的 `202` 仅表示已受理，执行结果另看任务日志。请求摘要不写原始 URL、参数值、头、正文或响应内容。高频访问会增加日志量，建议设置保留期限。

`requests.log`：`debug: false` 时普通请求日志仍原样记录请求 URI（路径、query、转义均保留，**`api_key`/`token` 不再隐藏**），只跳过高频图片/静态/流请求。`debug: true` 额外记录非敏感头、预算内非敏感路由请求体、错误与 panic 堆栈；Authorization/Cookie/X-Emby-Token 等敏感头仍遮盖，认证/改密/密钥等敏感路由请求体不读不记。

> **危险**：日志和探针可能含 URL 内凭据。不要把日志导出到公开 issue/Git/聊天；排障后改回 `debug: false` 并重启，旧日志不会自动删除，若已泄漏请轮换凭据。

### 日志保留

设置 → 日志保存期限 0–3650 天，`0` 默认不清理，建议 7–30 天。非零保存需确认，立即清过期 app/request 日志。

### Webhook（SmartStrm 联动）

默认关闭。后台「设置 → Webhook 多目标」最多配 10 个，每个独立订阅 13 类事件、编码、超时。保存整集合原子生效。缺省只订阅删除：**管理员明确删除单部影片且提交成功**才发 `item.deleted`（`.strm` 绝对路径），扫描清理/重建不发。

> **危险**：SmartStrm 收到 `.strm` 路径会删整个远端文件夹，可能含其它影片。先用独立测试目录核对再上真实收藏，不要盲目重发（超时也可能已删）。

## 部署

### Linux 原生（systemd）

```bash
sudo ./deploy/install.sh              # 下载最新 Release 并注册服务
sudo EMBY_GO_VERSION=v2.2.7 ./deploy/install.sh   # 指定版本
```

程序装到 `/opt/emby-go/emby-go`，配置 `/etc/emby-go/config.yaml`（已有不覆盖），由 [deploy/emby-go.service](<deploy/emby-go.service>) 模板启动，[deploy/install.sh](<deploy/install.sh>) 负责下载验证。Release 只发布二进制和 SHA256SUMS，部署脚本与 Service 模板只在仓库中，不随包发布。管理员在后台左下角点版本号可检查更新，确认后服务端下载、校验 SHA256SUMS、执行 `-version` 核对、原子替换、重启；**无自动回退**，替换后起不来需手工处置。缺 SHA256SUMS 即报错停止。

TLS 由 Nginx/Caddy 终止，本服务不内置 TLS。公网前必设 `setup_code` 或 `initialize_allow_from`；默认不信任 `X-Forwarded-For`，要信任代理须配 `trusted_proxies`。SQLite 单实例，不要多实例共享同一库。

媒体库写权限要在存储侧允许 root 写，并用 `sudo systemctl edit emby-go` 追加 `ReadWritePaths=/srv/media`（替换为真实路径）。`ffprobe` 可选（媒体信息探测用），Debian/Ubuntu `sudo apt-get install ffmpeg`。

## 常见问题

- **扫不到影片**：确认 `.strm` 内是 `http(s)://` 一行且同名 `.nfo` 存在；无 NFO 的只进待补录不进 Emby。
- **浏览器播不了**：多为混合内容或编码不支持，改用 Emby 客户端。
- **客户端搜不到/续播空**：先确认账号已授权媒体库；普通用户默认无授权。
- **图片不显示**：确认目录里有 `poster.jpg`/`landscape.jpg`/`fanart.jpg`（或 `folder/cover`），扫描不转码。
- **日志里看到密钥**：原始请求 URL 不脱敏所致，关 `debug` 只取消请求头/请求体的额外展开，**不会**隐藏 URL 里的 api_key/token；处理方式是轮换凭据、限制日志留存，别外传日志。

## 开发者与链接

- [API 契约](<API-CONTRACT.md>)：对外端点/字段/错误码，Emby 兼容版本 4.9.5.0
- [项目速读（面向 Agent）](<PROJECT-GUIDE.md>)：架构、任务定位、正确性边界与验证命令
- [配置示例](<config.example.yaml>)
- 核心 CI 只跑 Go 格式、构建、静态检查和非浏览器测试；发布由 `v*` tag 触发，同 SHA 过 CI 才构建。Actions `manual-checks` 可按需选 race/web/vuln/coverage，其中 Web 专项只跑纯 Node 测试。Chromium 回归保留为[本地验证](<PROJECT-GUIDE.md#L64-L65>)。
- GC CPU 占比和收集次数只作为按需性能测量，不阻断 CI。可在同一机器上用 `go test ./internal/server -run '^$' -bench '^BenchmarkGCShareWorkload$' -benchmem -count=5` 比较 GOGC 100/200；GC 配置功能测试仍随普通测试运行。
- [基线原生回归](<cmd/metatube/native_upgrade_test.go>)用从 `v2.4.0` 标签构建的真实服务建库，再验证当前程序重启、鉴权、数据保持和整套备份回退。默认跳过，Linux 上可复跑：
  ```bash
  git worktree add --detach /tmp/emby-v240 v2.4.0
  (cd /tmp/emby-v240 && CGO_ENABLED=0 go build -trimpath \
    -ldflags "-X main.version=v2.4.0-local-rehearsal -X main.commit=$(git rev-parse HEAD) -X main.buildTime=local-rehearsal" \
    -o /tmp/emby-v240/emby-go ./cmd/metatube)
  EMBY_GO_V240_BINARY=/tmp/emby-v240/emby-go go test ./cmd/metatube -run '^TestNativeV240BaselineAndMatchingRestore$' -count=1
  ```

## 外部代码审查建议

如果请另一模型审查当前架构，建议不要从全仓库泛读开始，而按风险优先级提供以下模块、契约和测试：

1. **扫描与数据身份（最高优先级）**：`internal/scanner/incremental.go`、`internal/scanner/scanner.go`、`internal/store/scan_state.go`、`internal/store/store.go`。审查多根目录联合枚举、版本组稳定 ID、默认源选择、部分成功/不完整扫描的删除边界，以及旧行收藏、进度、历史和手工元数据的保护。
2. **多根媒体库与数据库基线**：[库路径](<internal/store/library_paths.go>)、[基线检查](<internal/store/schema.go>)、[schema 29](<internal/store/schema_v29.sql>)、[后台库管理](<internal/server/admin.go>)。审查路径规范化、父子/符号链接重叠、跨库冲突、更新事务、缓存失效、基线校验和旧 `libraries.path` 客户端兼容。
3. **刮削与逐项发布**：`internal/server/scrape.go`、`internal/server/scrape_stream.go`、`internal/scraper/run.go`、`internal/scraper/apply.go`、`internal/scanner/scrape_refresh.go`、`internal/store/scrape_refresh.go`。审查“每部 NFO 成功后立即 `pending → success`”是否与 NFO 真源、取消、部分成功、刷新失败、任务终态和错误脱敏一致。
4. **Emby 可见性与播放**：`internal/server/library.go`、`internal/server/media.go`、`internal/store/entity_scope.go`。审查授权过滤、`ParentId`、`MediaSources`/`PlaybackInfo`/流选择、版本源 ID 稳定性、派生标签筛选和缓存隔离。
5. **文件写入与后台交互**：`internal/nfo/path.go`、`internal/server/artwork.go`、`internal/server/sprites.go`、`internal/server/subtitle_marks.go`、`internal/server/web/app.js`。审查共享 NFO/海报写入目标、根目录归属、SSE 断线回退 JSON 轮询、重复提交和进度状态误报。

审查报告请按**正确性、数据丢失风险、兼容性、并发/生命周期、性能、测试缺口**分类，并为每个问题给出 `file:line`、触发路径、影响和最小复现。完整外部契约以 [API-CONTRACT.md](<API-CONTRACT.md>) 为准；项目边界与验证命令见 [AGENTS.md](<AGENTS.md>) 和 [PROJECT-GUIDE.md](<PROJECT-GUIDE.md>)。

仅 `http(s)-strm` 直拉，不做转码/HLS/直播/音乐/通用插件（内置 MetaTube 除外）。源码入口见 [cmd/metatube](<cmd/metatube>)。
