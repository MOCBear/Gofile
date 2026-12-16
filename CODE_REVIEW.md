# GoFile 代码检查与注释补充报告

检查日期：2026-12-15

## 检查范围

- 自有 Go 代码：`cmd/gofile` 与 `internal/` 下除 `internal/smb2` 外的全部包。
- 前端静态资源：`web/` 下的 HTML、CSS、JavaScript 与内嵌资源入口。
- 第三方 `internal/smb2`（hirochachacha/go-smb2 的最小安全补丁分支）仅作为依赖审查，未改动其源码。
- 检查重点：路径与访问控制、命令/子进程生命周期、下载大小限制与续传一致性、并发安全、资源泄漏、SQL 只读/写边界、事务语义与错误处理。

## 已修复的问题

### 1. 启动时内存限制过低导致 GC 抖动

- 位置：`cmd/gofile/main.go`
- 原代码设置 `debug.SetGCPercent(20)` 与 `debug.SetMemoryLimit(16 << 20)`，即把软内存上限设为 16 MiB。在加载大目录、BT/归档任务或内嵌前端资源时，GC 会接近持续运行。
- 处理：移除这两项硬编码调优，恢复 Go 默认的 GC 与内存限制；低内存相关逻辑仍保留在下载器、归档限制与并发上限中。

### 2. 7zz 输出超过上限时可能永久挂起

- 位置：`internal/archive/sevenzip.go` 的 `List`、`run`
- 原逻辑在 `List` 达到列表字节上限后先 `cmd.Wait()` 再检查 `limited.N`；此时 7zz 仍在向无人读取的管道写入，会阻塞在写端，请求与子进程都无法结束。`run` 的进度扫描器出错时也有同样问题。
- 处理：达到上限或扫描器出错时先取消子进程并回收，再检查并返回错误。

### 3. 无 Content-Length 的下载可超限并提交截断文件

- 位置：`internal/downloader/downloader.go` 的 `downloadHTTPSequential`
- 原逻辑只用 `total >= 0` 做完整性检查；响应没有 `Content-Length`（`total = -1`）时，`LimitedReader` 耗尽后仍会把 `maxBytes+1` 的缓存当作成功提交。
- 处理：当 `total < 0` 且读取限额耗尽的 `limited.N <= 0` 时返回 `ErrTooLarge`，保留断点缓存但不提交。

### 4. ISO 接口可对目录（包括根目录）递归快照

- 位置：`internal/server/archive.go` 的 `handleISOList`、`handleISOFile`
- 快照会递归复制目标路径；原代码不对路径做文件/目录校验，传入目录或空路径会复制整个管理根目录（默认 `/`）后再交给 7zz。
- 处理：先 `Stat` 并拒绝目录，再创建快照。

### 5. 只读目录导致复制/快照/导入失败

- 位置：`internal/fsstore/store.go`、`internal/fsstore/snapshot.go`
- 目录复制原先生成目标目录时就套用源目录权限（如 0555），随后创建子项会因无写权限失败。
- 处理：先用 0700（快照为 0700）创建目录，递归完成后再恢复源权限。

### 6. 移动覆盖时取消会导致误报失败但目标已被替换

- 位置：`internal/fsstore/store.go` 的 `commitTransfer`
- 源已重命名覆盖目标后，原代码仍检查 `ctx.Err()`；取消时报告失败，但 defer 会删除暂存目录中的旧目标备份，调用方看到“取消”而目标实际上已变更。
- 处理：提交完成后不再因取消返回错误，只继续删除源；提交前的取消检查保留。

### 7. 损坏的 profiles.json 静默退化为内存存储

- 位置：`internal/server/server.go` 的 `NewWithOptions`
- 原逻辑在解析失败时把 profiles 降级为空内存仓库，后续“保存成功”的记录会在重启后丢失，钥匙串条目也会成为孤儿。
- 处理：解析失败时先把旧文件重命名为 `profiles.json.corrupt-<时间>` 保留现场，再重新创建可持久化仓库；隔离失败时才保留内存降级。

### 8. 仅存内存的订阅无法删除

- 位置：`internal/server/profile_routes.go` 的 `handleProfileDelete`、`internal/server/credentials.go`
- 钥匙串不可用或订阅原文超过 1 MiB 时不会写入 profiles 记录，原删除接口因 `profiles.Get` 返回不存在而提前 404，内存中的订阅直到重启都无法移除。
- 处理：订阅类型在删除时忽略 `os.ErrNotExist`，继续调用 `downloadNetwork.Remove`。

### 9. MySQL 只读接口可被用于写入/绕过确认

- 位置：`internal/mysqlstore/sql.go`
- 原校验只看第一个关键词，以下语句可绕过功能/确认限制：
  - `SELECT ... INTO OUTFILE/DUMPFILE`：在数据库服务器落盘文件；
  - `EXPLAIN ANALYZE <DML>`：MySQL 8.0.18+ 会真正执行被分析的写语句；
  - `SELECT ... FOR UPDATE`/`LOCK IN SHARE MODE`：锁定读绕过写确认；
  - `BEGIN`/`COMMIT`/`ROLLBACK`/`SET autocommit=0` 等事务与会话控制：可提前结束 Atomic 事务或污染连接池会话。
- 处理：引入去除注释、字符串和反引号标识符的词元解析，只读接口拒绝上述危险读变体；写接口拒绝显式事务/会话控制语句；破坏性 SQL 判断改为基于词元检查真实 `WHERE`，修复 `DELETE FROM t -- WHERE`、注释和列名中 `where` 等绕过。

### 10. 保存未修改值时更新行被误判失败

- 位置：`internal/mysqlstore/mysqlstore.go` 的连接参数
- MySQL 驱动默认返回“实际变更行数”，用完整主键更新但字段值未变化时得到 0，`changeRow` 因此回滚并报“影响行数不为 1”。
- 处理：开启 `ClientFoundRows`，按匹配行数判断，主键存在时更新成功语义更符合预期；删除仍按实际删除行数校验。

### 11. SQL 工作台的“默认数据库”字段未生效

- 位置：`internal/mysqlstore/sql.go` 的 `QuerySQL`、`ExecuteSQL`
- 前端一直提交 `database` 字段，原实现完全忽略；未在连接配置中指定数据库时，未限定库名的 SQL 会失败或落到错误的默认库。
- 处理：每条 SQL 请求在一条专用 `*sql.Conn` 上执行，先 `USE` 请求指定的数据库；结束后恢复连接自身配置的数据库，原连接没有默认数据库时通过 `driver.ErrBadConn` 丢弃该物理连接，避免状态泄漏到后续请求。

### 12. 数据分析错误处理与指标一致性

- 位置：`internal/mysqlstore/analysis.go`
- Top 值查询未检查 `rows.Err()`，驱动中断时可能把部分结果当成功；列校验使用 `context.Background()` 丢失请求取消与超时；分布图接受 `avg` 但实际按 `count` 执行。
- 处理：补充 `rows.Err()` 检查、把请求 context 传入列元数据校验、分布图明确拒绝 `avg` 指标。

### 13. 凭据存储位置存在数据竞争

- 位置：`internal/server/credentials.go`、`internal/remote/remote.go`、`internal/mysqlstore/mysqlstore.go`
- 原代码在连接对象已加入管理器 map 后直接写 `CredentialStorage`，而 `List` 在读锁下读取同一字段。
- 处理：在 remote 与 mysqlstore 的管理器中增加受锁保护的 `SetCredentialStorage`，服务层统一通过 setter 更新。

### 14. WebDAV 地址中的内嵌账号被明文写入配置

- 位置：`internal/remote/remote.go` 的 `newWebDAV`
- `https://user:pass@host/...` 会被原样保存到 profiles.json，而 profiles 的秘密字段检查无法识别 URL 内的账号。
- 处理：拒绝带 userinfo 的 WebDAV 地址，要求通过用户名/密码字段填写（密码随后迁移到钥匙串）。

### 15. 同一远程连接被并发使用

- 位置：`internal/remote/remote.go`
- FTP 等底层客户端不保证并发安全，且断开连接可能与正在进行的操作并发关闭后端。
- 处理：每个 `Connection` 增加互斥锁，List/Write/Mkdir/Delete/Rename/Close 串行执行；`Open` 的读取流在 `Close` 前持有连接锁，避免同一会话并行读写。不同连接之间仍可并行。

### 16. 重复连接标识静默覆盖并泄漏资源

- 位置：`internal/mysqlstore/mysqlstore.go`、`internal/remote/remote.go`
- 并发重连同一标识时，新连接覆盖 map 中的旧连接，旧数据库连接池/协议连接/TLS 注册不会被释放。
- 处理：插入前检查标识是否已存在，存在时关闭新连接并返回“标识已存在”错误。

### 17. 新增回归测试

- 位置：`internal/mysqlstore/sql_validation_test.go`
- 覆盖危险只读语句、事务/会话控制、注释与字符串/标识符干扰下的破坏性判断。

### 18. `.gitignore` 误忽略程序入口目录

- 位置：`.gitignore`
- 原规则 `gofile` 会匹配任意层级中名为 `gofile` 的文件或目录，导致 `cmd/gofile/`（包含 `main.go` 与 `main_test.go`）从未被 Git 跟踪；克隆仓库后按 README 执行 `go build ./cmd/gofile` 会因缺少入口文件而失败。
- 处理：改为 `/gofile`，只忽略仓库根目录的编译产物，不再屏蔽 `cmd/gofile/`。

## 发现但未修改的建议

1. **上传超时与 16 GiB 默认上限不匹配**：`http.Server.ReadTimeout` 为 30 分钟，而 `-max-upload` 默认 16 GiB，慢速上传可能在未读完时被切断。建议改为按处理器控制上传超时或使用空闲超时策略，而不是简单移除保护。
2. **归档/ISO 预览每次都完整快照归档文件**：修复目录情况后仍会为每个预览复制整个归档到临时目录，较大 ISO/压缩包会带来额外磁盘与延迟。可考虑在 `os.Root` 安全路径下直接读取归档，或限制预览归档大小/做短期快照缓存。
3. **远程连接串行化的权衡**：单个远程连接在读取流期间持锁，长时间下载会阻塞同一连接上的列表/写入请求。这是为并发安全做的取舍；如需并发，应为任务建立独立连接或改用协议客户端连接池。
4. **前端缺少自动化测试**：`web/app.js`、`web/database.js`、`web/settings.js` 目前没有单元或端到端测试；依赖手工验证。
5. **第三方 SMB 代码**：`internal/smb2` 为上游 go-smb2 的补丁副本，应继续保留其 LICENSE 与上游同步记录；本次未对其添加项目注释，避免混入自有代码统计。
6. **未验证的 MySQL 数据库行为**：本次新增的默认数据库切换依赖 `USE` 权限与连接池丢弃语义，普通单元测试没有连接真实 MySQL；建议在 `GOFILE_MYSQL_TEST_ADDR` 环境下补一条“连接无默认库 + 指定 database”的集成测试。

## 注释补充

- 为 14 个自有 Go 包新增 `doc.go` 包级说明：`archive`、`downloader`、`downloadnet`、`fsstore`、`model`、`mysqlstore`、`profiles`、`proxycore`、`remote`、`secrets`、`server`、`settings`、`tasks`、`web`。
- 为 `cmd/gofile` 增加 `main` 包注释，说明启动流程与优雅关闭。
- 为各模块关键函数补充 doc 注释与关键逻辑注释，重点覆盖：
  - `fsstore` 的路径包含检查、快照/导入暂存提交、复制权限恢复、冲突处理与提交回滚；
  - `archive` 的 7zz 子进程取消、输出有界读取与解压前后限制检查；
  - `downloader` 的续传校验器、分片规划/领取、BT 低内存与路径安全约束；
  - `mysqlstore` 的 SQL 词元校验、事务边界、主键行修改与样本分析；
  - `server` 的 Host/Origin/Token/CSRF 校验链、错误信息脱敏与任务入队；
  - `remote` 的连接锁、`proxycore` 的摘要校验与回环代理配置、`secrets`/`profiles` 的秘密隔离。

## 代码统计

统计口径：只统计下列类别中的源文件，不含 `.git`、编译产物、`licenses/`、`web/vendor/`、`go.sum` 与测试临时目录；总行数包含空行，代码行不含仅注释行与空行，行尾注释仍按代码行计。

| 类别 | 文件数 | 总行数 | 代码行 | 注释行 | 空行 | 字节数 |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| 自有 Go 生产代码（`cmd/`、`internal/` 除 smb2、`web/*.go`） | 47 | 9,936 | 8,495 | 941 | 500 | 326,130 |
| 自有 Go 测试代码 | 23 | 3,247 | 3,087 | 0 | 160 | 106,998 |
| Web 前端（JS/HTML/CSS） | 5 | 3,257 | 3,046 | 1 | 210 | 217,585 |
| 第三方 go-smb2（含测试） | 45 | 16,305 | 12,813 | 1,023 | 2,469 | 722,664 |
| **合计** | **120** | **32,745** | **27,441** | **1,965** | **3,339** | **1,373,377** |

补充：

- 自有生产代码约 32.6 万字节（约 318 KiB），自有代码（生产 + 测试）共 9,936 + 3,247 = 13,183 行。
- 根目录说明与许可证文本（`README.md`、`LICENSE_AUDIT.md`、`THIRD_PARTY_NOTICES.md`、`LICENSE`）另计 509 行，不在上表源文件口径内。
- 本次注释补充前，`cmd/` 与 `internal/`（不含 smb2 与测试）共 8,714 行；当前对应范围为 9,917 行（新增包注释、关键函数注释与 13 个 `doc.go`），`web/*.go` 另有 19 行。

## 验证结果

- `go test ./...`：全部包通过（含 `internal/smb2` 及其子包）。
- `go vet`：检查的自有包无告警。
- `gofmt -l`：自有 Go 文件均符合格式。
- `go build ./cmd/gofile`：构建成功。

本次检查为代码审查与静态/测试验证；MySQL、远程文件等运行时行为仍建议在真实服务环境中补充集成验证。
