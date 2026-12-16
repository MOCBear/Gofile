// Package mysqlstore 封装 MySQL 连接管理与只读/写操作能力。
//
// 职责范围：
//   - 连接 MySQL（TCP 或 Unix socket），默认要求验证证书与主机名的 TLS，
//     也支持自定义 PEM CA 与显式禁用 TLS；连接后记录实际协商的安全状态；
//   - 浏览数据库、表、列元数据与分页行数据，执行表结构查询与外键关系查询；
//   - 基于完整主键的行级 INSERT/UPDATE/DELETE，使用事务并校验影响行数恰好为 1；
//   - SQL 工作台：只读查询、写 SQL、原子 DML 事务、DDL 单独执行；
//   - 基于有界样本的列概况、热力图、分布等数据分析；
//   - 区分“功能开关”（启用/写/分析）与“数据库账号权限”，最终权限由 MySQL 决定。
//
// SQL 校验（validateSQL）：
//   - 查询接口只接受 SELECT/SHOW/DESC/DESCRIBE/EXPLAIN，并额外拒绝
//     INTO OUTFILE/DUMPFILE、EXPLAIN ANALYZE 与锁定读等会写入或绕过确认的语句；
//   - 写接口必须带 ConfirmWrite，破坏性语句（DROP/TRUNCATE/无条件 UPDATE/DELETE、
//     权限操作等）还需 ConfirmDestructive；判断基于去除注释、字符串和反引号标识符后的词元；
//   - 不允许混用 USE、显式事务/会话控制语句，避免破坏连接池状态与 Atomic 事务包装；
//   - Atomic 模式拒绝隐式提交语句，所有 DML 在单个事务内执行，失败整体回滚。
//   - 请求中的 Database 字段会在一条专用连接上通过 USE 切换为默认数据库，
//     请求结束后还原为连接自身配置的数据库（原连接无默认库时会丢弃该物理连接）。
//
// 并发与资源：Connection 持有 *sql.DB（每连接最多 2 个底层连接），
// Manager 用 RWMutex 保护连接表；服务层限制并发 MySQL 请求数量。
// 查询结果最多返回 200 行，SQL 语句最多 16 条、总长 64 KiB，
// 分析默认样本 5000 行、超时 60 秒。
package mysqlstore
