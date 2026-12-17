# GoFile

GoFile 是一个基于浏览器的本地文件与 MySQL 管理工作台。后端使用 Go `net/http` 提供 REST 服务，前端使用原生 HTML、CSS 和 JavaScript，静态资源通过 `go:embed` 内嵌到可执行文件中，无需单独部署前端。

桌面客户端由独立的 [Rust-Gofile](https://github.com/MOCBear/Rust-Gofile) 仓库提供（Rust + Tauri 外壳，内置 Go 核心与 7-Zip）。

## 下载与运行

已构建的程序包见 [GitHub Releases](https://github.com/MOCBear/Gofile/releases/latest)。每个程序包都包含 GoFile 可执行文件、对应平台的官方 7-Zip 26.06 控制台程序、启动脚本和许可证文件；使用预编译包不需要安装 Go，也不需要另外配置 `7zz`。

| 平台 | 架构 | 压缩包 | 启动方式 |
| --- | --- | --- | --- |
| Linux | amd64、arm64 | `.tar.gz` | 解压后运行 `./gofile` |
| macOS | amd64、arm64 | `.tar.gz` | 解压后运行 `./gofile`，或双击 `GoFile.command` |
| Windows | amd64、arm64 | `.zip` | 解压后双击 `GoFile.cmd`，或在命令行运行它 |

- Linux 和 macOS 包中的 `gofile` 是启动脚本，会把随包提供的 `7zz` 传给实际可执行文件 `gofile-bin`，并转发额外参数；Windows 包通过 `GoFile.cmd` 使用内置的 `7z.exe` 和 `7z.dll`。不要单独移动脚本和二进制。
- 默认访问地址为 `http://127.0.0.1:8080`，启动后自动在浏览器中打开；端口被占用时会自动改用相邻端口并打开新地址。默认管理根目录为 `/`。建议限定管理范围，例如 `./gofile -root ~/Files`；Windows 可运行 `GoFile.cmd -root D:\Files`。不希望自动打开浏览器时加 `-open=false`。
- 发布包未进行平台代码签名。macOS 可能被 Gatekeeper 阻止，可右键选择“打开”，或对解压目录执行 `xattr -dr com.apple.quarantine <目录>`；Windows 可能显示 SmartScreen 提示，请在核对来源后选择允许运行。
- 每个发布页附带 `SHA256SUMS`，下载后请先校验文件完整性。Windows 上请通过 `GoFile.cmd` 启动，或自行向 `gofile.exe` 传入 `-sevenzip <7z.exe 路径>`。
- 从源码构建和运行仍需要本机安装 Go 与 7-Zip 控制台，见下文“环境要求”和“构建与运行”。

### 容器镜像

Linux 容器镜像发布到 GitHub Container Registry：`ghcr.io/mocbear/gofile`（`linux/amd64`、`linux/arm64`）。镜像包含 GoFile 与 7-Zip，`/data` 用于管理文件，`/state` 保存配置、下载缓存和外观数据。容器监听非回环地址，必须提供访问令牌：

```bash
docker run --rm -p 8080:8080 \
  -e GOFILE_TOKEN='替换为高强度随机令牌' \
  -v /path/to/files:/data \
  -v gofile-state:/state \
  ghcr.io/mocbear/gofile:latest
```

启动后访问 `http://127.0.0.1:8080` 并在页面输入同一令牌。`v*` 标签的镜像会发布版本标签和 `latest`；具体可用标签以镜像仓库页面为准。

## 授权与开源说明

GoFile 自身代码采用 Business Source License 1.1：非商业使用免费，商业使用需另行付费，并约定 2030-12-15 转为 Apache-2.0。BSL 属于源码可用授权，不是 OSI 认可的开源许可证。详见 `LICENSE`。

第三方组件继续使用各自许可证，不因 GoFile 的授权或商业收费而改变。许可证审查见 `LICENSE_AUDIT.md`，组件列表与出处见 `THIRD_PARTY_NOTICES.md`，许可证原文位于 `licenses/`。

## 功能特性

### 本地文件

- 目录列表、面包屑导航、名称/大小/时间排序、文件类型图标和当前目录及子目录模糊搜索
- 新建文件或文件夹、重命名、复制、移动、冲突保留和二次确认删除
- 拖拽批量上传、单文件下载、多文件打包下载，以及任务进度与取消
- 文本/代码、图片、音频、视频和 PDF 预览；文本预览上限 8 MiB，归档单条预览上限 32 MiB
- Canvas 图片旋转、翻转、裁剪、格式转换、另存为和覆盖保存
- 管理列表与可缩放、平移的 SVG 目录导图；大目录按 500 项分页加载
- 本地管理根目录全局流式模糊查找，支持 `⌘/Ctrl + K`、键盘导航和取消旧查询
- ISO 只读层级浏览、单条内容预览和内容提取

### 归档与远程位置

- 通过 `7zz` 创建 ZIP、7z、TAR，解压 ZIP、7z、TAR、RAR 及界面支持的 GZ/TGZ/BZ2/XZ 等格式
- HTTP/HTTPS 链接和 Magnet BT 内容下载到指定本地目录，支持任务进度、取消及断点续传
- HTTP/HTTPS 最多 8 连接动态分片，BT 提供实验性 peer 并行选项；每个任务可独立选择直连、HTTP/HTTPS/SOCKS5 代理或订阅节点
- WebDAV、SMB、FTP、SFTP 连接、浏览、上传、下载及基础文件操作
- 内置本地/远程 MySQL：连接树、多标签、主键行 CRUD、表结构、SQL 事务和关系展开图
- 数据热力图、分离式爆炸饼图、数值直方图、时间趋势及有界样本分析
- 右上角设置中心：主题、背景（API 单图/轮播与历史）、网站 Logo、应用 G 图标、MySQL 开关、页大小、超时、连接数与分析样本量
- 后台任务使用有界 FIFO 队列，默认单并发，资源释放后自动执行下一项

### MySQL 管理

- 通过 TCP 或 Unix socket 连接 MySQL，浏览可见数据库、表、列元数据和行数据
- 行数据分页、新增、编辑、删除，以及当前页 CSV 导出
- SQL 工作台支持只读查询、写 SQL、原子 DML 事务、执行结果展示和基础 DDL 操作
- 表结构视图、基于外键的表关系展开图
- 基于样本的列概况、NULL/基数统计、数值分布、时间趋势、热力图和分类占比图
- 可分别关闭 MySQL 管理、写操作和数据分析

### 界面与设置

- 右键菜单、快捷键、深浅色主题和包含完整操作入口的移动端菜单
- 通过可配置 HTTPS API 获取背景，支持手动换图确认和轮播；上传、确认和固定的图片可进入最多 10 张的历史背景，历史功能可关闭
- 在外观中自定义浏览器标签页的网站 Logo 和顶栏应用内 G 图标
- 背景遮罩与模糊、减少动态效果
- MySQL 页大小、查询超时、连接数和分析样本量设置
- 非敏感服务端设置持久化保存；主题、遮罩、模糊和减少动效保存在当前浏览器，背景与品牌图片由服务端管理

## 技术架构

| 层次 | 实现 |
| --- | --- |
| HTTP 服务 | Go `net/http`、REST API、Host/Origin/Fetch Metadata 校验 |
| 本地文件 | Go `os.Root`、私有归档快照、暂存提交与失败回滚 |
| 前端 | 原生 HTML/CSS/JavaScript ES Modules，无 Node.js 运行时或前端构建步骤 |
| 静态资源 | `go:embed`，随 Go 可执行文件分发 |
| 归档 | 开源 [ip7z/7zip](https://github.com/ip7z/7zip) 26.06 控制台程序（Linux/macOS 的 `7zz`/`7zzs` 或 Windows 的 `7z.exe`；发布包已内置） |
| BT 下载 | `github.com/anacrolix/torrent` |
| MySQL | `database/sql` 与 `github.com/go-sql-driver/mysql` |
| 远程协议 | WebDAV、SMB、FTP、SFTP 对应 Go 客户端库 |

## 环境要求

- Go 1.26.12 或兼容的更新工具链
- 可用的 `7zz`，启动时默认从 `PATH` 查找；也可用 `-sevenzip` 指定绝对路径
- 支持 ES Modules 和 `<dialog>` 的现代浏览器
- MySQL、WebDAV、SMB、FTP、SFTP 服务均为可选外部服务，GoFile 本身不内置这些服务端

`7zz` 是源码运行依赖，即使只使用文件管理功能，启动时也必须能够找到它；Windows 源码运行时可使用 `-sevenzip` 指向带 `7z.dll` 的 `7z.exe`。Releases 中的预编译包已自带 7-Zip 控制台和启动脚本，不需要安装 Go 或单独配置 7-Zip。MySQL 连接由 Go 驱动直接完成，不依赖本机 `mysql` 命令行客户端。轻量下载代理不需要额外组件；完整核心当前内置 macOS ARM64/AMD64 的固定版本与摘要，其他平台会明确提示暂无经过校验的核心。

## 构建与运行

```bash
go build -o gofile ./cmd/gofile
./gofile
```

默认访问 `http://127.0.0.1:8080`，启动后会在默认浏览器中打开该地址。默认管理根目录为系统根目录 `/`，启动后优先进入当前用户的主目录，可通过面包屑返回系统根目录。建议用 `-root` 将管理范围限制到实际需要操作的目录：

```bash
./gofile -root /path/to/files
```

回环监听的端口被占用时，GoFile 会自动改用相邻端口（`8081`、`8082`……），在日志中提示实际地址，并打开新地址；`-auto-port=false` 可关闭该行为，改为直接报错退出。非回环监听（例如 `-addr 0.0.0.0:8080`）不会自动换端口，也不会自动打开浏览器，可用 `-open` 显式开启。不希望自动打开浏览器时加 `-open=false`。端口变化会改变页面来源，浏览器中保存的主题、视图等本地偏好不会沿用。

GoFile 不会突破操作系统权限。macOS 的完全磁盘访问授权、文件所有权、系统完整性保护和只读系统卷仍然生效。

### 启动参数

| 参数 | 说明 | 默认值 |
| --- | --- | --- |
| `-addr` | HTTP 监听地址 | `127.0.0.1:8080` |
| `-root` | 本地文件管理根目录 | `/` |
| `-open` | 启动后打开浏览器；未显式设置时回环监听默认开启 | 回环 `true`，非回环 `false` |
| `-auto-port` | 回环监听端口被占用时自动改用相邻端口 | `true` |
| `-sevenzip` | `7zz` 可执行文件路径 | `7zz` |
| `-token` | API 访问令牌 | 空 |
| `-token-file` | 仅当前用户可读的令牌文件，建议权限 `600` | 空 |
| `-settings` | 非敏感设置文件路径 | 用户配置目录下的 `GoFile/settings.json` |
| `-max-upload` | 单次上传上限 | 16 GiB |
| `-max-download` | 单个链接或 BT 下载上限 | 32 GiB |
| `-download-cache` | HTTP/HTTPS 断点续传缓存目录 | 用户缓存目录下的 `GoFile/downloads` |
| `-max-running-tasks` | 同时运行的后台任务上限 | 1 |
| `-task-history` | 保留的终态任务数量 | 64 |
| `-max-remotes` | WebDAV/SMB/FTP/SFTP 连接总数上限 | 4 |
| `-archive-entries` | 归档条目上限 | 5000 |
| `-archive-list-size` | 归档列表输出上限 | 8 MiB |
| `-archive-extract-size` | 归档展开上限 | 32 GiB |
| `-archive-ratio` | 归档声明压缩比上限 | 1000 |

也可通过 `GOFILE_TOKEN` 提供令牌，优先级为 `-token`、`GOFILE_TOKEN`、`-token-file`。非回环地址监听必须设置令牌：

```bash
GOFILE_TOKEN='替换为高强度随机令牌' ./gofile -addr 0.0.0.0:8080
```

浏览器收到 `401` 后会提示输入令牌，并仅将其保存在当前标签页会话的 `sessionStorage` 中。生产或跨设备使用仍建议置于 HTTPS 反向代理之后，并使用高强度随机令牌。

## 使用说明

### 链接与 BT 下载

在本地工作区点击标题栏“远程下载”，选择“下载链接文件”或“下载 BT 内容”。HTTP/HTTPS 下载可指定文件名，留空则从响应头或链接识别；保存目录留空表示本地管理根目录。Magnet 下载在获取元数据后显示内容名称，多文件 BT 会以内容根目录保存。

HTTP/HTTPS 下载先写断点续传缓存，BT 下载先写私有临时目录，成功并通过路径、文件类型和大小检查后才提交到目标位置。同名目标不会被覆盖。HTTP/HTTPS 暂停或失败后会保留 `.part` 数据和校验信息，可在任务中心点击“从已下载位置续传”，自动回填原链接、目录和文件名。续传使用 `Range` 与 `If-Range`，通过 ETag 或 Last-Modified 检查远端内容是否变化；服务器不支持续传时会从头下载，校验变化或响应异常时不会混用旧数据。下载成功后自动清理对应缓存。

续传缓存默认位于 `os.UserCacheDir()` 下的 `GoFile/downloads`，可用 `-download-cache` 指定其他目录。缓存按链接、保存目录和文件名隔离；手工删除缓存不会影响已完成的文件，但未完成任务将无法从已下载位置继续。

HTTP/HTTPS 弹窗中的“并行分片”支持自动、1、2、4、8 连接。自动模式按文件大小选择连接数；服务端未提供字段才表示自动，API 显式传入 `0`、负数或大于 8 会返回 400。多连接要求总长度已知、服务器返回合法 Range 响应，并提供强 ETag 或 Last-Modified；缺少这些条件时自动回退单连接。分片按区间动态领取，各自记录确认写入位置，通过 `WriteAt` 写入同一缓存文件，不把文件内容合并到内存。校验器变化或非法区间会安全重置整个分片缓存，避免混入不同版本。

“网络连接”可为每次下载独立选择直连、手动代理或订阅节点，不修改系统代理、VPN、TUN 或路由。手动支持 HTTP、HTTPS、SOCKS5；订阅支持 Base64 URI 列表和 Clash/Mihomo YAML，轻量模式可直接使用其中的 HTTP/SOCKS5 节点。订阅响应限制 4 MiB、256 个节点；原文不超过 1 MiB 时优先保存到系统钥匙串，超出或钥匙串不可用时仅保留在当前进程内存中。代理连接失败不会自动回退直连，直连任务不继承 `HTTP_PROXY` 等环境变量。

设置中的“完整订阅核心”默认关闭并带有右上角“实验性功能”标签。主动启用时会自动下载并保存设置，从固定官方 Release 补充 Mihomo，按内置 SHA256 白名单校验压缩包和可执行文件后原子安装。Go 下载失败时可直接调用系统 `curl`（不经过 shell）回退获取相同资产，回退内容仍须通过相同摘要校验。高级订阅节点为每个任务启动带随机认证的回环 mixed-port，禁用 TUN、局域网访问和外部控制器，任务结束或服务退出时关闭进程并删除临时配置。完整核心可能超过 40 MiB，只有用户明确启用才构成此资源例外。

BT 的分片选项是实验性的 peer 并行度控制，不是 HTTP Range，仍由 BT piece 哈希保证完整性。直连 BT 启用 Tracker、DHT 和传入连接，不主动修改路由器端口映射；代理 BT 仅支持 SOCKS5，并关闭直连、DHT、uTP、传入连接和 UDP Tracker，HTTP Tracker 与 TCP peer 均经同一代理。任务结束后关闭客户端，不做种。下载速度取决于链接服务器或 BT 可用节点，获取元数据超时为 10 分钟，可在任务中心取消。

### MySQL 连接与操作

点击“连接远程”并选择“MySQL”。服务器地址支持 `host:port`、未写端口时默认使用 `3306`，也支持 `unix:///path/to/mysql.sock`。数据库名称可留空，以浏览账号可见的数据库。

TCP 连接默认要求验证 TLS 证书和主机名，可粘贴自定义 PEM CA 证书；只有明确选择“禁用 TLS”才会使用明文连接。Unix socket 用于本机 MySQL。界面会显示当前连接的安全状态。

连接后可执行以下操作：

- 从对象树打开数据库和表，分页查看行数据与表结构。
- 新增行；对具有完整主键的行进行编辑或删除。行更新和删除要求影响行数恰好为 1，否则回滚。
- 在 SQL 工作台执行 `SELECT`、`SHOW`、`DESC`、`DESCRIBE`、`EXPLAIN` 查询；每个结果集最多返回 200 行。
- 经确认执行写 SQL。`DROP`、`TRUNCATE`、权限语句和无 `WHERE` 的 `UPDATE`/`DELETE` 需要额外破坏性操作确认。
- 对不含隐式提交语句的多条 DML 使用原子事务；DDL 应单独执行。
- 查看外键关系图、进行样本分析，或导出当前分页中的 CSV 数据。

SQL 请求最多 16 条语句、总长度 64 KiB，不允许通过 `USE` 切换数据库。文本和二进制单元格最多规范化返回 64 KiB。分析默认最多采样 5000 行、超时 60 秒；热力图最多 25×25 个单元格，外键关系最多 300 条。分析使用 `LIMIT` 采样，不代表全量数据统计结论。

MySQL 密码优先通过 `zalando/go-keyring` 保存到系统钥匙串，CA 只用于当前连接或作为非敏感校验配置保存，均不写入 settings。最终可执行的操作仍由 MySQL 账号权限决定。设置中的“保留本次运行的查询历史”目前仅保存开关值，尚未提供查询历史列表。

### 设置持久化

顶栏“设置”采用两级递进导航：总览显示外观、网络功能、增强功能、凭据与安全和关于，进入类别后才显示对应设置。非敏感设置与外观参数自动保存；API 地址、图片上传、确认 API 候选、历史开关和恢复默认通过相应操作按钮提交。首次使用会显示可跳过的友好引导，之后可从设置总览的“使用引导”重新打开。“关于”页面展示当前版本 `v1.0`、项目官网及主要开源项目主页；项目官网为 https://github.com/MOCBear/Gofile。授权方式仅显示 `BSL-1.1`，悬浮时说明非商业免费、商业授权付费，点击打开项目内完整 `LICENSE`；自 2030-12-15 起自动显示 `Apache-2.0`，悬浮说明和链接同步切换为 Apache 官方许可页。

- 服务端设置通过串行、去抖请求保存到 `os.UserConfigDir()` 下的 `GoFile/settings.json`，可用 `-settings` 改写路径。文件权限为 `0600`，并通过临时文件替换提交。
- macOS 通常为 `~/Library/Application Support/GoFile/settings.json`，Linux 通常为 `~/.config/GoFile/settings.json`，Windows 通常为 `%AppData%\GoFile\settings.json`。
- 主题、遮罩、模糊和减少动态效果立即写入浏览器 `localStorage`；它们不随服务端外观变化。
- 背景模式、API 配置、历史开关与图片、当前背景和两个品牌图标由服务端管理，默认位于设置文件同级的 `GoFile/appearance/`：`state.json`、`backgrounds/current/`（当前图独立副本）、`backgrounds/history/`（历史，最多 10 张）和 `branding/<slot>/`。目录与文件仅对当前用户可读写。`-settings` 改变设置路径时，外观目录随之改变。切换外观模式不会删除当前图片。
- 历史背景开启时，上传、确认 API 单图和固定轮播图会按内容哈希去重入历史，超过 10 张时移除最旧的非当前项；选择历史项会移动到最近。关闭历史会清空历史图片但保留当前图，重新开启时把当前图加入历史。当前图不占历史名额，也可以直接通过背景选择器使用。
- 背景与 API 图片上限 10 MiB、单边 8192 像素、4000 万像素；品牌图上限 2 MiB、单边 4096 像素、1600 万像素，支持 PNG、JPEG、WebP。API 轮播图片、未确认候选不写入服务端磁盘。
- 背景 API 由用户在“外观”中配置，支持直接返回图片，或返回 JSON `{"url":"https://…"}`。请求只由服务端发起：仅允许公共 HTTPS 地址，逐跳校验重定向，并在建立连接时校验实际解析地址；不继承环境代理、不向远端转发 GoFile 凭据，限制超时、响应大小和并发。内网/本机 HTTP 图片服务不可作为 API 来源，可改为上传。地址中的查询密钥随状态保存，但不写日志。
- API 单图候选只保存在当前页面内存（最多 3 张），未确认时不会替换当前背景；确认后图片才提交到服务端。轮播由每个页面独立调度，页面隐藏时暂停计时，可在外观中关闭自动轮播或切换下一张；服务端不保存当前幻灯片。
- 升级时，若服务端外观尚为空且浏览器仍保留旧版 IndexedDB 自定义背景，会在外观初始化成功导入并设为当前背景；已有服务端图片时不覆盖，改由“导入旧版浏览器背景”按钮手动导入。旧版内建背景模式不作为服务端设置迁移。
- 密码、私钥、代理和订阅秘密不写入 settings 或 profiles。默认通过 `zalando/go-keyring v0.2.9` 尝试保存到系统钥匙串，失败时明确标记为仅本次运行。macOS 使用系统 `security`，Linux 使用 Secret Service，Windows 使用 Credential Manager。
- 非敏感远程配置及秘密引用保存到同目录的 `profiles.json`，权限 `0600`。重启后保存的位置显示为待连接，只有主动重连才读取钥匙串；普通断开保留凭据，永久移除才删除 profile 和钥匙串条目。
- 恢复默认需要二次确认：会重置服务端设置和外观参数，移除当前背景、自定义网站 Logo 与 G 图标，但保留历史背景图片及其开关；不会删除保存的位置或钥匙串。默认启用 MySQL、MySQL 写操作、数据分析和尝试钥匙串，可分别关闭。

### 归档格式

所有压缩、解压和 ISO 操作都通过 `7zz` 完成，不使用其他归档后端。

| 格式 | 压缩 | 解压 |
| --- | --- | --- |
| ZIP | 支持 | 支持 |
| 7z | 支持 | 支持 |
| TAR | 支持 | 支持 |
| RAR | 不支持（7-Zip 本身不提供创建能力） | 支持 |
| GZ/TGZ/BZ2/XZ | 界面不提供创建入口 | 支持 |

归档输入先从受控根目录复制到私有快照，输出再通过根目录句柄提交。解压检查路径穿越、链接、特殊文件、条目数、声明大小、压缩比和实际展开量。HTML、SVG、XML 和脚本按纯文本处理。

### 远程位置

- WebDAV 地址支持 `http://` 和 `https://`，未填写协议时默认 HTTPS；界面明确标识明文 HTTP。
- SMB 需要服务器地址和共享名，可填写域；是否加密取决于服务端配置。
- FTP 默认端口 21，属于明文协议。
- SFTP 默认端口 22，支持密码或 OpenSSH 私钥；必须提供服务器主机公钥，或使用 `~/.ssh/known_hosts` 验证主机，不会默认跳过主机密钥检查。
- 密码、私钥和连接凭据优先保存到系统钥匙串，profiles 仅保存非敏感配置与引用。普通断开保留保存的凭据，永久移除需确认并删除凭据；内存回退模式仍在断开后清除。
- 远程管理根目录禁止删除或重命名；上传先写入同级临时文件，成功后再提交。
- SMB 使用 `internal/smb2` 中基于 `github.com/hirochachacha/go-smb2 v1.1.0` 的最小补丁实现，保留上游许可证。补丁拒绝超出响应缓冲区的目录项偏移，并带有恶意响应回归测试；后续应在上游修复发布后回到上游版本。

## 操作确认

删除、移动、覆盖保存、解压、永久移除保存位置和恢复默认始终需要二次确认；多项复制、批量上传和批量压缩也需要确认。移动无论项目数量均需确认。取消确认时不会发出对应 API 请求。普通重命名、新建、下载和只读预览不增加额外确认。

## 快捷键

| 快捷键 | 操作 |
| --- | --- |
| `⌘/Ctrl + K` | 打开本地管理根目录全局模糊查找 |
| `/` | 聚焦当前目录搜索 |
| `⌘/Ctrl + A` | 全选 |
| `⌘/Ctrl + Shift + N` | 新建 |
| `F2` | 重命名单个选中项 |
| `Delete` | 删除选中项并确认 |
| `⌘/Ctrl + C` | 复制到内部剪贴板 |
| `⌘/Ctrl + X` | 剪切到内部剪贴板 |
| `⌘/Ctrl + V` | 粘贴/移动到当前目录 |
| `V` | 切换管理与导图视图 |

## API 访问与写请求

启用令牌时，除 `/api/health` 外的 API 使用：

```text
Authorization: Bearer <令牌>
```

未携带有效 Bearer 的所有非 GET/HEAD API 写请求还必须包含：

```text
X-GoFile-Request: 1
```

JSON 接口同时使用 `Content-Type: application/json`。浏览器 UI 自动处理这些请求头。该校验与 Host、Origin 和 Fetch Metadata 检查共同防止跨站请求及 DNS rebinding。

## 资源控制与已有实测

顶栏搜索图标或 `⌘/Ctrl + K` 打开全局查找。搜索范围为本地 `-root` 内的文件名和相对路径，不搜索文件内容，也不同步扫描远程位置。匹配采用 Unicode 不区分大小写子序列和连续/文件名加权，最多保留 100 条最佳结果；15 秒未遍历完成时明确返回部分结果。目录按批读取，不建立常驻全量内存索引。

后台任务默认单并发，最多等待 32 项，终态历史默认 64 条。大目录每页 500 项；ISO 条目使用流式响应；复制和下载缓冲为 64 KiB；JSON 请求上限 64 KiB；BT 限制 peer、piece、元数据相关分配和未验证缓存；7z 创建使用单线程、64 KiB 字典。

40 MiB 验收统计 GoFile 与应用子进程总 RSS，不含浏览器。已有本机隔离实测高水位如下：

| 场景 | 总 RSS 高水位 |
| --- | --- |
| 空闲 | 19.05 MiB |
| 100 并发 HTTP 请求 | 22.91 MiB |
| 大目录分页 | 25.00 MiB |
| 全局模糊搜索 | 25.17 MiB |
| 排队 HTTP 下载 | 25.58 MiB |
| HTTP 8 连接动态分片 | 28.98 MiB |
| ZIP 压缩 / ISO 流式预览 | 29.62 MiB |
| 低内存 7z 创建（随机数据） | 28.98 MiB |
| 低内存 7z 解压（随机数据） | 24.42 MiB |
| 本地 Magnet 双客户端测试进程 | 28.94 MiB（独立测试高水位） |

这些数据只代表列出的已测场景。Go 堆软限制、任务队列和 RSS 采样不能构成任意输入下的绝对硬上限；高字典归档、超大远程响应、MySQL 大结果和异常 BT 元数据仍需操作系统级隔离才能证明绝不超限。默认轻量代理继续使用上述目标；主动启用的完整 Mihomo 核心需单独测量并可能超过 40 MiB，本轮真实核心任务实测 GoFile 与 Mihomo 合计高水位为 62.70 MiB。当前 macOS 环境未建立可靠的进程树硬 RSS 强制机制，因此不声称已满足“任何时候总 RSS 绝不超过 40 MiB”。

## 安全边界

- **本地路径**：限制在 `-root` 内，拒绝 `..`、绝对路径和符号链接逃逸。复制和覆盖通过同级暂存、备份、提交与失败回滚完成；移动只有在目标完整提交后才删除源。外部 `7zz` 使用私有快照，避免子进程重新解析被替换的路径。
- **HTTP**：默认只监听回环地址，严格校验 Host、Origin 和 Fetch Metadata，并设置 CSP、`frame-ancestors 'none'`、`base-uri 'none'` 等响应头。Bearer 令牌使用常量时间比较。客户端错误不包含本地绝对路径，详细错误仅记录在服务端日志。
- **下载与任务**：上传、链接/BT 下载、任务、远程连接和归档均有资源上限。下载链接仅允许 HTTP、HTTPS 和 Magnet，拒绝内嵌账号信息、危险文件名、过多重定向、超限内容和路径穿越；分片严格校验范围、总长度和内容校验器。代理凭据及完整订阅地址不写入日志或设置；可选核心只执行固定版本且摘要匹配的 Mihomo，并为每个任务隔离回环入口。后台本地任务仅在任务中心显式取消，不随创建请求断开而取消。
- **MySQL**：查询接口只接受只读语句，写接口要求明确确认，并限制语句数量、长度、结果行数、连接数、分页和采样量。应用层确认不能替代数据库最小权限账号、网络访问控制和备份。
- **MySQL 运行时**：查询和分析请求最多同时执行 2 个，饱和时返回 429；连接失败时注销自定义 TLS 配置，断开时释放连接池。SQL 按字符串、反引号、转义和注释边界拆分，不把字符串或注释中的分号当成新 SQL。
- **导出与设置**：CSV 对 `=`, `+`, `-`, `@` 公式前缀进行转义，降低表格软件公式注入风险。设置文件拒绝未知字段、额外 JSON 对象和尾随数据，原子替换且权限为 `0600`。
- **超时**：HTTP 请求头读取超时为 15 秒、请求体总超时为 30 分钟、空闲连接超时为 90 秒；大文件下载不设置短写超时。SMB/SFTP 握手支持取消，MySQL 查询超时和分析超时可分别受设置与分析上限控制。

## 项目结构

```text
cmd/gofile/             程序入口、启动参数、令牌与优雅退出
internal/appearance/     背景、历史图片、品牌图标与受限 API 取图
internal/archive/       7zz 调用、归档校验与 ISO 支持
internal/downloader/    HTTP/HTTPS 动态分片、续传与 Magnet 下载
internal/downloadnet/   任务级代理、订阅解析和网络隔离
internal/proxycore/     可选 Mihomo 核心校验安装与进程生命周期
internal/fsstore/       本地文件操作、分页和全局模糊搜索
internal/mysqlstore/    MySQL 对象、行、SQL、关系与样本分析
internal/remote/        WebDAV、SMB、FTP、SFTP 连接管理
internal/server/        HTTP 路由、安全校验和 REST 处理器
internal/profiles/      非敏感远程配置与秘密引用持久化
internal/secrets/       zalando/go-keyring 与内存回退秘密服务
internal/settings/      非敏感服务端设置的校验与持久化
internal/smb2/          带最小安全补丁的 SMB2 实现
internal/tasks/         有界后台任务队列
web/                    浏览器界面与 `go:embed` 静态资源
```

## 验证

标准检查：

```bash
node --check web/app.js
node --check web/appearance.js
node --check web/database.js
node --check web/settings.js
gofmt -d cmd internal web/assets.go
go vet ./...
go test -race ./...
go build -o gofile ./cmd/gofile
go run golang.org/x/vuln/cmd/govulncheck@latest ./...
```

长压测与 fuzz：

```bash
GOFILE_STRESS=1 go test -race -run TestStress ./internal/server ./internal/fsstore
go test ./internal/fsstore -run='^$' -fuzz=FuzzCleanRelative -fuzztime=30s
go test ./internal/fsstore -run='^$' -fuzz=FuzzFuzzyScore -fuzztime=30s
go test ./internal/archive -run='^$' -fuzz=FuzzParseList -fuzztime=30s
go test ./internal/archive -run='^$' -fuzz=FuzzValidateEntryPath -fuzztime=30s
go test ./internal/downloader -run='^$' -fuzz=FuzzValidateDownload -fuzztime=30s
go test ./internal/downloader -run='^$' -fuzz=FuzzCleanDerivedName -fuzztime=30s
go test ./internal/smb2 -run='^$' -fuzz=FuzzNextQueryDirectoryOutput -fuzztime=30s
```

真实 MySQL 集成测试使用独立数据目录、socket 和端口，不操作现有数据库：

```bash
GOFILE_MYSQL_TEST_ADDR='127.0.0.1:13306' \
GOFILE_MYSQL_TEST_SOCKET='unix:///tmp/gofile-mysql/mysql.sock' \
go test -race ./internal/mysqlstore ./internal/settings
```

本轮已验证 TCP 与 Unix socket、参数化行 CRUD、主键冲突整批回滚、NULL/二进制、关系、SUM/COUNT 分析、查询取消及真实浏览器工作流。MySQL 混合查询和分析工作负载的 GoFile 进程实测峰值约为 23.00 MiB；远程 TLS 和公网 MySQL 不在该本地验收覆盖范围内。

测试同时覆盖路径穿越、符号链接竞态、自覆盖保护、取消清理、链接下载、真实本地 Magnet 传输、7-Zip、恶意归档、资源限制、REST API、请求来源校验、访问令牌、MySQL 对象/SQL/分析与设置校验、外观历史/配额/原子回滚、取图地址与响应限制、SMB 恶意响应、SMB/SFTP 握手取消和 SFTP 主机密钥校验。真实 SMB/FTP/SFTP 服务及真实 RAR 样本的兼容性仍取决于服务端实现、配置和可用测试环境。

本轮安全审计还修复了依赖漏洞、TLS 注册清理、MySQL 并发饱和、设置尾随 JSON、SQL 分号误拆和 CSV 公式注入。攻击复测覆盖恶意 Host/Origin、跨站 Fetch Metadata、危险标识符、未知设置字段、100 个 MySQL 并发分析请求及 10,000 个并发 HTTP 请求；未出现 500 响应，MySQL 运行时采样峰值约 23.77 MiB。
