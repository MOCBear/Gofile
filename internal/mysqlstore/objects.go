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

func pageLimit(limit int) int {
	if limit <= 0 {
		return 100
	}
	if limit > 200 {
		return 200
	}
	return limit
}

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
