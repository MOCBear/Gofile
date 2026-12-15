package mysqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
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

func (c *Connection) UpdateRow(ctx context.Context, change RowChange) (WriteResult, error) {
	return c.changeRow(ctx, change, true)
}

func (c *Connection) DeleteRow(ctx context.Context, change RowChange) (WriteResult, error) {
	return c.changeRow(ctx, change, false)
}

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

func writeResult(result sql.Result, err error, committed bool) (WriteResult, error) {
	if err != nil {
		return WriteResult{}, PublicError(err)
	}
	affected, _ := result.RowsAffected()
	lastID, _ := result.LastInsertId()
	return WriteResult{AffectedRows: affected, LastInsertID: lastID, Committed: committed}, nil
}

func statementKeyword(statement string) string {
	statement = strings.TrimSpace(statement)
	for strings.HasPrefix(statement, "/*") {
		end := strings.Index(statement, "*/")
		if end < 0 {
			return ""
		}
		statement = strings.TrimSpace(statement[end+2:])
	}
	if statement == "" {
		return ""
	}
	fields := strings.Fields(statement)
	if len(fields) == 0 {
		return ""
	}
	return strings.ToUpper(strings.Trim(fields[0], "`();"))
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
	case "CREATE", "ALTER", "DROP", "TRUNCATE", "RENAME", "GRANT", "REVOKE", "SET", "USE":
		return true
	default:
		return false
	}
}

func isDestructive(statement string) bool {
	keyword := statementKeyword(statement)
	upper := strings.ToUpper(statement)
	switch keyword {
	case "DROP", "TRUNCATE", "GRANT", "REVOKE":
		return true
	case "UPDATE", "DELETE":
		return !strings.Contains(upper, "WHERE")
	case "CREATE", "ALTER":
		return strings.Contains(upper, "USER") || strings.Contains(upper, "ROLE")
	default:
		return false
	}
}

func validateSQL(req SQLRequest, write bool) error {
	if len(req.Statements) == 0 || len(req.Statements) > 16 {
		return errors.New("SQL 语句数量为空或超过 16 条")
	}
	total := 0
	for _, statement := range req.Statements {
		total += len(statement)
		if statementKeyword(statement) == "USE" {
			return errors.New("请通过数据库字段选择数据库，不执行 USE")
		}
		if write && isReadStatement(statement) {
			return errors.New("写执行接口不允许混入查询语句")
		}
		if !write && !isReadStatement(statement) {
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

func (c *Connection) QuerySQL(ctx context.Context, req SQLRequest) ([]QueryResult, error) {
	if err := validateSQL(req, false); err != nil {
		return nil, err
	}
	results := make([]QueryResult, 0, len(req.Statements))
	for _, statement := range req.Statements {
		rows, err := c.db.QueryContext(ctx, statement)
		if err != nil {
			return nil, PublicError(err)
		}
		result, err := queryRows(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		results = append(results, result)
	}
	return results, nil
}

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
	if req.Atomic {
		tx, err := c.db.BeginTx(ctx, nil)
		if err != nil {
			return nil, PublicError(err)
		}
		defer tx.Rollback()
		for _, statement := range req.Statements {
			result, err := tx.ExecContext(ctx, statement)
			if err != nil {
				return nil, PublicError(err)
			}
			write, _ := writeResult(result, nil, false)
			results = append(results, write)
		}
		if err := tx.Commit(); err != nil {
			return nil, PublicError(err)
		}
		for i := range results {
			results[i].Committed = true
		}
		return results, nil
	}
	for _, statement := range req.Statements {
		result, err := c.db.ExecContext(ctx, statement)
		if err != nil {
			return results, PublicError(err)
		}
		write, _ := writeResult(result, nil, true)
		results = append(results, write)
	}
	return results, nil
}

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
