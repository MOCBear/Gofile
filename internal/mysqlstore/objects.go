package mysqlstore

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type Object struct {
	Name      string `json:"name"`
	Type      string `json:"type"`
	Engine    string `json:"engine,omitempty"`
	Rows      int64  `json:"rows"`
	Size      int64  `json:"size"`
	Collation string `json:"collation,omitempty"`
}

type Column struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Nullable bool   `json:"nullable"`
	Default  any    `json:"default"`
	Primary  bool   `json:"primary"`
	Extra    string `json:"extra"`
	Position int    `json:"position"`
}

type RowsPage struct {
	Columns    []Column `json:"columns"`
	Rows       [][]any  `json:"rows"`
	HasMore    bool     `json:"hasMore"`
	NextCursor string   `json:"nextCursor"`
}

type Relation struct {
	Table            string `json:"table"`
	Column           string `json:"column"`
	ReferencedTable  string `json:"referencedTable"`
	ReferencedColumn string `json:"referencedColumn"`
}

// quoteIdentifier 安全引用 MySQL 标识符：拒绝空名、超过 64 个 rune、包含点号
// 或控制字符的名称，并把反引号写成双反引号后再包裹在反引号中。
// 因此无法通过数据库/表/列名传入任意 SQL 片段。
func quoteIdentifier(name string) (string, error) {
	if name == "" || utf8.RuneCountInString(name) > 64 || strings.Contains(name, ".") {
		return "", errors.New("MySQL 标识符无效或过长")
	}
	for _, char := range name {
		if unicode.IsControl(char) {
			return "", errors.New("MySQL 标识符包含控制字符")
		}
	}
	return "`" + strings.ReplaceAll(name, "`", "``") + "`", nil
}

// qualifiedTable 把数据库名与表名分别引用后拼成 `db`.`table`，
// 任一标识符非法都会返回错误。
func qualifiedTable(database, table string) (string, error) {
	db, err := quoteIdentifier(database)
	if err != nil {
		return "", err
	}
	tbl, err := quoteIdentifier(table)
	if err != nil {
		return "", err
	}
	return db + "." + tbl, nil
}

// pageLimit 规范分页大小：默认 100，最大 200，非正值回退到 100。
func pageLimit(limit int) int {
	if limit <= 0 {
		return 100
	}
	if limit > 200 {
		return 200
	}
	return limit
}

// Databases 分页列出当前账号可见的数据库（按名称排序，多取 1 条判断是否还有下一页）。
func (c *Connection) Databases(ctx context.Context, cursor, limit int) ([]Object, string, error) {
	limit = pageLimit(limit)
	if cursor < 0 {
		return nil, "", errors.New("分页游标无效")
	}
	rows, err := c.db.QueryContext(ctx, "SELECT SCHEMA_NAME FROM information_schema.SCHEMATA ORDER BY SCHEMA_NAME LIMIT ? OFFSET ?", limit+1, cursor)
	if err != nil {
		return nil, "", PublicError(err)
	}
	defer rows.Close()
	objects := make([]Object, 0, limit+1)
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, "", err
		}
		objects = append(objects, Object{Name: name, Type: "database"})
	}
	next := ""
	if len(objects) > limit {
		objects = objects[:limit]
		next = fmt.Sprint(cursor + limit)
	}
	return objects, next, rows.Err()
}

// Tables 分页列出指定数据库中可见的表/视图/引擎与估算行数、大小信息。
func (c *Connection) Tables(ctx context.Context, database string, cursor, limit int) ([]Object, string, error) {
	if _, err := quoteIdentifier(database); err != nil {
		return nil, "", err
	}
	limit = pageLimit(limit)
	rows, err := c.db.QueryContext(ctx, "SELECT TABLE_NAME,TABLE_TYPE,COALESCE(ENGINE,''),COALESCE(TABLE_ROWS,0),COALESCE(DATA_LENGTH+INDEX_LENGTH,0),COALESCE(TABLE_COLLATION,'') FROM information_schema.TABLES WHERE TABLE_SCHEMA=? ORDER BY TABLE_NAME LIMIT ? OFFSET ?", database, limit+1, cursor)
	if err != nil {
		return nil, "", PublicError(err)
	}
	defer rows.Close()
	objects := make([]Object, 0, limit+1)
	for rows.Next() {
		var item Object
		if err := rows.Scan(&item.Name, &item.Type, &item.Engine, &item.Rows, &item.Size, &item.Collation); err != nil {
			return nil, "", err
		}
		objects = append(objects, item)
	}
	next := ""
	if len(objects) > limit {
		objects = objects[:limit]
		next = fmt.Sprint(cursor + limit)
	}
	return objects, next, rows.Err()
}

// Metadata 读取表最多 100 列的列名、类型、可空性、默认值、主键标记、额外属性与顺序。
func (c *Connection) Metadata(ctx context.Context, database, table string) ([]Column, error) {
	if _, err := qualifiedTable(database, table); err != nil {
		return nil, err
	}
	rows, err := c.db.QueryContext(ctx, "SELECT COLUMN_NAME,COLUMN_TYPE,IS_NULLABLE,COLUMN_DEFAULT,COLUMN_KEY,EXTRA,ORDINAL_POSITION FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=? AND TABLE_NAME=? ORDER BY ORDINAL_POSITION LIMIT 100", database, table)
	if err != nil {
		return nil, PublicError(err)
	}
	defer rows.Close()
	columns := make([]Column, 0)
	for rows.Next() {
		var column Column
		var nullable, key string
		var defaultValue sql.RawBytes
		var hasDefault bool
		_ = hasDefault
		if err := rows.Scan(&column.Name, &column.Type, &nullable, &defaultValue, &key, &column.Extra, &column.Position); err != nil {
			return nil, err
		}
		column.Nullable = nullable == "YES"
		column.Primary = key == "PRI"
		if defaultValue != nil {
			column.Default = string(defaultValue)
		}
		columns = append(columns, column)
	}
	return columns, rows.Err()
}

// Rows 分页读取表数据。查询按主键列排序（有主键时）以保证分页稳定；
// 每页最多 200 行，多取 1 行计算 HasMore/NextCursor。
// 单元格经 normalizeCell 规范化，超长文本/二进制截断到 64 KiB 并标记 truncated。
func (c *Connection) Rows(ctx context.Context, database, table string, cursor, limit int) (RowsPage, error) {
	if _, err := qualifiedTable(database, table); err != nil {
		return RowsPage{}, err
	}
	columns, err := c.Metadata(ctx, database, table)
	if err != nil {
		return RowsPage{}, err
	}
	order := make([]string, 0)
	for _, column := range columns {
		if column.Primary {
			name, _ := quoteIdentifier(column.Name)
			order = append(order, name)
		}
	}
	orderSQL := ""
	if len(order) > 0 {
		orderSQL = " ORDER BY " + strings.Join(order, ",")
	}
	tableName, _ := qualifiedTable(database, table)
	limit = pageLimit(limit)
	rows, err := c.db.QueryContext(ctx, "SELECT * FROM "+tableName+orderSQL+" LIMIT ? OFFSET ?", limit+1, cursor)
	if err != nil {
		return RowsPage{}, PublicError(err)
	}
	defer rows.Close()
	values, hasMore, err := readRows(rows, limit)
	if err != nil {
		return RowsPage{}, err
	}
	next := ""
	if hasMore {
		next = fmt.Sprint(cursor + limit)
	}
	return RowsPage{Columns: columns, Rows: values, HasMore: hasMore, NextCursor: next}, nil
}

// readRows 读取结果集最多 limit 行，若还存在下一行则返回 hasMore=true；
// 每个单元格先复制到 any 指针再扫描，最后统一规范化。结尾检查 rows.Err() 以
// 避免驱动中断时把部分结果当成功。
func readRows(rows *sql.Rows, limit int) ([][]any, bool, error) {
	columns, err := rows.Columns()
	if err != nil {
		return nil, false, err
	}
	out := make([][]any, 0, limit)
	for rows.Next() {
		if len(out) >= limit {
			return out, true, nil
		}
		values := make([]any, len(columns))
		for i := range values {
			values[i] = new(any)
		}
		if err := rows.Scan(values...); err != nil {
			return nil, false, err
		}
		row := make([]any, len(columns))
		for i, value := range values {
			cell, err := normalizeCell(*(value.(*any)))
			if err != nil {
				return nil, false, err
			}
			row[i] = cell
		}
		out = append(out, row)
	}
	return out, false, rows.Err()
}

// normalizeCell 把数据库值转换为可 JSON 序列化的形式：
//   - nil 保持为 nil；
//   - 合法 UTF-8 的 []byte 转为字符串（超过 64 KiB 截断并标记）；
//   - 非 UTF-8 二进制转为 base64 包装（超过 64 KiB 截断并标记）；
//   - time.Time 转为 RFC3339Nano 字符串；
//   - NaN/Inf 浮点数返回错误，避免 JSON 编码失败。
func normalizeCell(value any) (any, error) {
	switch cell := value.(type) {
	case nil:
		return nil, nil
	case []byte:
		if utf8.Valid(cell) {
			if len(cell) > 65536 {
				return map[string]any{"text": string(cell[:65536]), "truncated": true}, nil
			}
			return string(cell), nil
		}
		if len(cell) > 65536 {
			cell = cell[:65536]
			return map[string]any{"base64": base64.StdEncoding.EncodeToString(cell), "truncated": true}, nil
		}
		return map[string]any{"base64": base64.StdEncoding.EncodeToString(cell)}, nil
	case time.Time:
		return cell.Format(time.RFC3339Nano), nil
	case float64:
		if math.IsNaN(cell) || math.IsInf(cell, 0) {
			return nil, errors.New("MySQL 返回了非有限浮点数")
		}
		return cell, nil
	default:
		return cell, nil
	}
}

// Relations 读取数据库中所有外键关系（最多返回 300 条），用于前端关系图。
func (c *Connection) Relations(ctx context.Context, database string) ([]Relation, error) {
	if _, err := quoteIdentifier(database); err != nil {
		return nil, err
	}
	rows, err := c.db.QueryContext(ctx, "SELECT TABLE_NAME,COLUMN_NAME,REFERENCED_TABLE_NAME,REFERENCED_COLUMN_NAME FROM information_schema.KEY_COLUMN_USAGE WHERE TABLE_SCHEMA=? AND REFERENCED_TABLE_NAME IS NOT NULL ORDER BY TABLE_NAME,ORDINAL_POSITION LIMIT 301", database)
	if err != nil {
		return nil, PublicError(err)
	}
	defer rows.Close()
	relations := make([]Relation, 0)
	for rows.Next() {
		var relation Relation
		if err := rows.Scan(&relation.Table, &relation.Column, &relation.ReferencedTable, &relation.ReferencedColumn); err != nil {
			return nil, err
		}
		relations = append(relations, relation)
	}
	if len(relations) > 300 {
		return nil, errors.New("关系数量超过 300，请缩小数据库范围")
	}
	return relations, rows.Err()
}
