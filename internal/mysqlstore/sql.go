package mysqlstore

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"time"
)

type RowChange struct {
	Action   string         `json:"action"`
	Database string         `json:"database"`
	Table    string         `json:"table"`
	Values   map[string]any `json:"values"`
	Keys     map[string]any `json:"keys"`
}

type SQLRequest struct {
	Database           string   `json:"database"`
	Statements         []string `json:"statements"`
	Atomic             bool     `json:"atomic"`
	ConfirmWrite       bool     `json:"confirmWrite"`
	ConfirmDestructive bool     `json:"confirmDestructive"`
}

type QueryResult struct {
	Columns   []string `json:"columns"`
	Rows      [][]any  `json:"rows"`
	Truncated bool     `json:"truncated"`
}

type WriteResult struct {
	AffectedRows int64 `json:"affectedRows"`
	LastInsertID int64 `json:"lastInsertId"`
	Committed    bool  `json:"committed"`
}

func (c *Connection) InsertRow(ctx context.Context, change RowChange) (WriteResult, error) {
	columns, err := c.Metadata(ctx, change.Database, change.Table)
	if err != nil {
		return WriteResult{}, err
	}
	allowed := make(map[string]bool)
	for _, column := range columns {
		allowed[column.Name] = true
	}
	names := make([]string, 0, len(change.Values))
	for name := range change.Values {
		if !allowed[name] {
			return WriteResult{}, errors.New("INSERT 包含未知列")
		}
		names = append(names, name)
	}
	tableName, _ := qualifiedTable(change.Database, change.Table)
	if len(names) == 0 {
		result, err := c.db.ExecContext(ctx, "INSERT INTO "+tableName+" () VALUES ()")
		return writeResult(result, err, true)
	}
	placeholders := make([]string, len(names))
	quoted := make([]string, len(names))
	values := make([]any, len(names))
	for i, name := range names {
		quoted[i], _ = quoteIdentifier(name)
		placeholders[i] = "?"
		values[i] = change.Values[name]
	}
	query := "INSERT INTO " + tableName + " (" + strings.Join(quoted, ",") + ") VALUES (" + strings.Join(placeholders, ",") + ")"
	result, err := c.db.ExecContext(ctx, query, values...)
	return writeResult(result, err, true)
}

// UpdateRow 更新一行。必须提供完整主键与至少一个待修改列；
// 主键列不能作为赋值列，未知列会被拒绝。
func (c *Connection) UpdateRow(ctx context.Context, change RowChange) (WriteResult, error) {
	return c.changeRow(ctx, change, true)
}

// DeleteRow 按完整主键删除一行。
func (c *Connection) DeleteRow(ctx context.Context, change RowChange) (WriteResult, error) {
	return c.changeRow(ctx, change, false)
}

// changeRow 是更新/删除行的公共实现。
//
// 流程：读取表元数据确认主键列集合完整且请求的 keys 只含主键；
// 在事务内以 “主键 <=> ?” 条件执行 UPDATE/DELETE，要求影响行数恰好为 1，
// 否则回滚并报错；成功后提交并返回 Committed=true。
// 值为 nil 的主键条件使用 <=> 以便匹配 NULL（主键通常非空，但保持一致性）。
func (c *Connection) changeRow(ctx context.Context, change RowChange, update bool) (WriteResult, error) {
	columns, err := c.Metadata(ctx, change.Database, change.Table)
	if err != nil {
		return WriteResult{}, err
	}
	primary := make(map[string]bool)
	allowed := make(map[string]bool)
	for _, column := range columns {
		allowed[column.Name] = true
		if column.Primary {
			primary[column.Name] = true
		}
	}
	if len(primary) == 0 || len(change.Keys) != len(primary) {
		return WriteResult{}, errors.New("行修改必须提供完整主键")
	}
	for name := range change.Keys {
		if !primary[name] {
			return WriteResult{}, errors.New("行修改包含非主键条件")
		}
	}
	where := make([]string, 0, len(primary))
	keyValues := make([]any, 0, len(primary))
	for name := range primary {
		quoted, _ := quoteIdentifier(name)
		where = append(where, quoted+" <=> ?")
		keyValues = append(keyValues, change.Keys[name])
	}
	tableName, _ := qualifiedTable(change.Database, change.Table)
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return WriteResult{}, PublicError(err)
	}
	defer tx.Rollback()
	var result sql.Result
	if update {
		if len(change.Values) == 0 {
			return WriteResult{}, errors.New("UPDATE 没有需要修改的列")
		}
		assignments := make([]string, 0, len(change.Values))
		values := make([]any, 0, len(change.Values)+len(keyValues))
		for name, value := range change.Values {
			if !allowed[name] || primary[name] {
				return WriteResult{}, errors.New("UPDATE 包含未知列或主键列")
			}
			quoted, _ := quoteIdentifier(name)
			assignments = append(assignments, quoted+" = ?")
			values = append(values, value)
		}
		values = append(values, keyValues...)
		result, err = tx.ExecContext(ctx, "UPDATE "+tableName+" SET "+strings.Join(assignments, ",")+" WHERE "+strings.Join(where, " AND "), values...)
	} else {
		result, err = tx.ExecContext(ctx, "DELETE FROM "+tableName+" WHERE "+strings.Join(where, " AND "), keyValues...)
	}
	if err != nil {
		return WriteResult{}, PublicError(err)
	}
	affected, err := result.RowsAffected()
	if err != nil || affected != 1 {
		return WriteResult{}, errors.New("行修改影响行数不为 1，操作已回滚")
	}
	if err := tx.Commit(); err != nil {
		return WriteResult{}, PublicError(err)
	}
	return WriteResult{AffectedRows: 1, Committed: true}, nil
}

// writeResult 把 sql.Result 转换为对外结果；受影响行数或 lastInsertId
// 获取失败会被忽略（返回 0），仅 SQL 执行错误才返回 error。
func writeResult(result sql.Result, err error, committed bool) (WriteResult, error) {
	if err != nil {
		return WriteResult{}, PublicError(err)
	}
	affected, _ := result.RowsAffected()
	lastID, _ := result.LastInsertId()
	return WriteResult{AffectedRows: affected, LastInsertID: lastID, Committed: committed}, nil
}

// sqlTokens 把 SQL 语句切分为大写词元，同时丢弃注释、字符串字面量和反引号标识符。
// 关键字和破坏性判断都基于这些词元，避免注释、字符串或列名中的单词造成误判，
// 也避免 `DELETE FROM t -- WHERE` 这类注释绕过条件检查。
func sqlTokens(statement string) []string {
	var text strings.Builder
	text.Grow(len(statement))
	for i := 0; i < len(statement); {
		c := statement[i]
		switch {
		case c == '\'' || c == '"' || c == '`':
			quote := c
			i++
			for i < len(statement) {
				if statement[i] == '\\' && quote != '`' {
					i += 2
					continue
				}
				if statement[i] == quote {
					if i+1 < len(statement) && statement[i+1] == quote {
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
			text.WriteByte(' ')
		case c == '/' && i+1 < len(statement) && statement[i+1] == '*':
			end := strings.Index(statement[i+2:], "*/")
			if end < 0 {
				i = len(statement)
			} else {
				i += 2 + end + 2
			}
			text.WriteByte(' ')
		case c == '#':
			for i < len(statement) && statement[i] != '\n' {
				i++
			}
			text.WriteByte(' ')
		case c == '-' && i+1 < len(statement) && statement[i+1] == '-' &&
			(i+2 >= len(statement) || statement[i+2] == ' ' || statement[i+2] == '\t' || statement[i+2] == '\r' || statement[i+2] == '\n'):
			for i < len(statement) && statement[i] != '\n' {
				i++
			}
			text.WriteByte(' ')
		default:
			text.WriteByte(c)
			i++
		}
	}
	fields := strings.Fields(strings.ToUpper(text.String()))
	tokens := make([]string, 0, len(fields))
	for _, field := range fields {
		field = strings.Trim(field, "(),;")
		if field != "" {
			tokens = append(tokens, field)
		}
	}
	return tokens
}

func hasKeyword(tokens []string, keyword string) bool {
	for _, token := range tokens {
		if token == keyword {
			return true
		}
	}
	return false
}

func hasPhrase(tokens []string, phrase ...string) bool {
	for i := 0; i+len(phrase) <= len(tokens); i++ {
		matched := true
		for j, word := range phrase {
			if tokens[i+j] != word {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}

func statementKeyword(statement string) string {
	tokens := sqlTokens(statement)
	if len(tokens) == 0 {
		return ""
	}
	return tokens[0]
}

func isReadStatement(statement string) bool {
	switch statementKeyword(statement) {
	case "SELECT", "SHOW", "DESC", "DESCRIBE", "EXPLAIN":
		return true
	default:
		return false
	}
}

func isImplicitCommit(statement string) bool {
	switch statementKeyword(statement) {
	case "CREATE", "ALTER", "DROP", "TRUNCATE", "RENAME", "GRANT", "REVOKE", "SET", "USE",
		"BEGIN", "START", "COMMIT", "ROLLBACK", "SAVEPOINT", "RELEASE", "LOCK", "UNLOCK":
		return true
	default:
		return false
	}
}

func isDestructive(statement string) bool {
	tokens := sqlTokens(statement)
	if len(tokens) == 0 {
		return false
	}
	keyword := tokens[0]
	switch keyword {
	case "DROP", "TRUNCATE", "GRANT", "REVOKE":
		return true
	case "UPDATE", "DELETE":
		return !hasKeyword(tokens, "WHERE")
	case "CREATE", "ALTER":
		return hasKeyword(tokens, "USER") || hasKeyword(tokens, "ROLE")
	default:
		return false
	}
}

// isDangerousRead 识别名义上属于只读接口、实际可能写入服务端或绕过确认的语句。
// 例如 SELECT ... INTO OUTFILE 会在数据库服务器落盘文件，
// EXPLAIN ANALYZE 在 MySQL 8.0.18+ 会真正执行被分析的 DML。
func isDangerousRead(tokens []string) bool {
	return hasPhrase(tokens, "INTO", "OUTFILE") ||
		hasPhrase(tokens, "INTO", "DUMPFILE") ||
		hasPhrase(tokens, "EXPLAIN", "ANALYZE") ||
		hasPhrase(tokens, "FOR", "UPDATE") ||
		hasPhrase(tokens, "FOR", "SHARE") ||
		hasPhrase(tokens, "LOCK", "IN", "SHARE", "MODE")
}

// 显式事务与会话控制语句会破坏连接池状态和 Atomic 事务包装的可控性。
var unsupportedControlKeywords = map[string]bool{
	"USE": true, "SET": true, "BEGIN": true, "START": true, "COMMIT": true,
	"ROLLBACK": true, "SAVEPOINT": true, "RELEASE": true, "LOCK": true,
	"UNLOCK": true, "XA": true, "PREPARE": true, "EXECUTE": true, "DEALLOCATE": true,
}

func validateSQL(req SQLRequest, write bool) error {
	if len(req.Statements) == 0 || len(req.Statements) > 16 {
		return errors.New("SQL 语句数量为空或超过 16 条")
	}
	total := 0
	for _, statement := range req.Statements {
		total += len(statement)
		tokens := sqlTokens(statement)
		if len(tokens) == 0 {
			return errors.New("SQL 语句为空")
		}
		keyword := tokens[0]
		if keyword == "USE" {
			return errors.New("请通过数据库字段选择数据库，不执行 USE")
		}
		if unsupportedControlKeywords[keyword] {
			return errors.New("SQL 工作台不支持显式事务或会话控制语句")
		}
		if write && isReadStatement(statement) {
			return errors.New("写执行接口不允许混入查询语句")
		}
		if !write && (!isReadStatement(statement) || isDangerousRead(tokens)) {
			return errors.New("查询接口仅允许 SELECT/SHOW/DESC/EXPLAIN")
		}
	}
	if total > 65536 {
		return errors.New("SQL 总长度超过 64 KiB")
	}
	if write {
		if !req.ConfirmWrite {
			return errors.New("写 SQL 需要明确确认")
		}
		for _, statement := range req.Statements {
			if isDestructive(statement) && !req.ConfirmDestructive {
				return errors.New("破坏性 SQL 需要额外确认")
			}
		}
	}
	return nil
}

// withDatabaseConnection 在单个专用的 *sql.Conn 上执行 fn，并按需切换到请求指定的
// 默认数据库。
//
// 为什么不直接使用 db.QueryContext：多条语句若分散到连接池的不同物理连接，默认
// 数据库和事务边界就不可靠。这里先固定一条连接，执行 `USE` 后让所有语句共享
// 同一会话。请求结束后必须恢复会话状态：
//   - 连接本身配置了默认数据库时执行 `USE <原数据库>` 还原；
//   - 原始连接没有默认数据库时，MySQL 无法把默认数据库清空，于是通过
//     driver.ErrBadConn 让该物理连接退出连接池，避免后续请求继承本次选择。
func (c *Connection) withDatabaseConnection(ctx context.Context, database string, fn func(*sql.Conn) error) error {
	conn, err := c.db.Conn(ctx)
	if err != nil {
		return PublicError(err)
	}
	defer conn.Close()
	if database != "" {
		quoted, err := quoteIdentifier(database)
		if err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, "USE "+quoted); err != nil {
			return PublicError(err)
		}
		if c.Database != "" {
			defer func() {
				restore, err := quoteIdentifier(c.Database)
				if err != nil {
					return
				}
				restoreCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				if _, err := conn.ExecContext(restoreCtx, "USE "+restore); err != nil {
					// 还原失败时丢弃该连接，避免错误会话状态被复用。
					_ = conn.Raw(func(any) error { return driver.ErrBadConn })
				}
			}()
		} else {
			defer func() { _ = conn.Raw(func(any) error { return driver.ErrBadConn }) }()
		}
	}
	return fn(conn)
}

// QuerySQL 执行只读查询请求（最多 16 条）。
// validateSQL 只允许 SELECT/SHOW/DESC/DESCRIBE/EXPLAIN 并拒绝危险变体；
// 每条语句最多读取 200 行并返回 Truncated 标记。查询失败立即返回，
// 已成功的结果不返回部分列表（调用方按错误处理）。
func (c *Connection) QuerySQL(ctx context.Context, req SQLRequest) ([]QueryResult, error) {
	if err := validateSQL(req, false); err != nil {
		return nil, err
	}
	results := make([]QueryResult, 0, len(req.Statements))
	err := c.withDatabaseConnection(ctx, req.Database, func(conn *sql.Conn) error {
		for _, statement := range req.Statements {
			rows, err := conn.QueryContext(ctx, statement)
			if err != nil {
				return PublicError(err)
			}
			result, err := queryRows(rows)
			if err != nil {
				rows.Close()
				return err
			}
			results = append(results, result)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return results, nil
}

// queryRows 读取结果集的列名与前 200 行，超过部分通过 hasMore 标记；
// 无论读取成功与否都会关闭 rows。
func queryRows(rows *sql.Rows) (QueryResult, error) {
	columns, err := rows.Columns()
	if err != nil {
		return QueryResult{}, err
	}
	values, hasMore, err := readRows(rows, 200)
	if err != nil {
		return QueryResult{}, err
	}
	return QueryResult{Columns: columns, Rows: values, Truncated: hasMore}, rows.Close()
}

// ExecuteSQL 执行写 SQL。
//
// Atomic=true 时先拒绝 DDL 等隐式提交语句，所有语句在一个事务内顺序执行；
// 任一条失败则回滚并返回错误，全部成功提交后把每条结果的 Committed 置为 true。
// Atomic=false 时逐条自动提交，成功的结果会随错误一起返回，便于调用方展示
// “前面已执行、后面失败”的部分状态。显式事务/会话控制语句在 validateSQL 中被拒绝。
func (c *Connection) ExecuteSQL(ctx context.Context, req SQLRequest) ([]WriteResult, error) {
	if err := validateSQL(req, true); err != nil {
		return nil, err
	}
	if req.Atomic {
		for _, statement := range req.Statements {
			if isImplicitCommit(statement) {
				return nil, errors.New("DDL/隐式提交语句不能与原子 DML 混用，请分开执行")
			}
		}
	}
	results := make([]WriteResult, 0, len(req.Statements))
	err := c.withDatabaseConnection(ctx, req.Database, func(conn *sql.Conn) error {
		if req.Atomic {
			tx, err := conn.BeginTx(ctx, nil)
			if err != nil {
				return PublicError(err)
			}
			defer tx.Rollback()
			for _, statement := range req.Statements {
				result, err := tx.ExecContext(ctx, statement)
				if err != nil {
					return PublicError(err)
				}
				write, _ := writeResult(result, nil, false)
				results = append(results, write)
			}
			if err := tx.Commit(); err != nil {
				return PublicError(err)
			}
			for i := range results {
				results[i].Committed = true
			}
			return nil
		}
		for _, statement := range req.Statements {
			result, err := conn.ExecContext(ctx, statement)
			if err != nil {
				return PublicError(err)
			}
			write, _ := writeResult(result, nil, true)
			results = append(results, write)
		}
		return nil
	})
	if err != nil {
		return results, err
	}
	return results, nil
}

// ExplainSQL 仅允许 EXPLAIN 开头的语句并返回其执行计划行结果。
func (c *Connection) ExplainSQL(ctx context.Context, statement string) (QueryResult, error) {
	if statementKeyword(statement) != "EXPLAIN" {
		return QueryResult{}, fmt.Errorf("仅支持 EXPLAIN")
	}
	rows, err := c.db.QueryContext(ctx, statement)
	if err != nil {
		return QueryResult{}, PublicError(err)
	}
	return queryRows(rows)
}
