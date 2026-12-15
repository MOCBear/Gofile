package mysqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

type ValueCount struct {
	Value any     `json:"value"`
	Count float64 `json:"count"`
}

type Bucket struct {
	Label string `json:"label"`
	Count int64  `json:"count"`
}

type ColumnProfile struct {
	Name      string       `json:"name"`
	Type      string       `json:"type"`
	Sample    int64        `json:"sample"`
	NullCount int64        `json:"nullCount"`
	Distinct  int64        `json:"distinct"`
	Min       any          `json:"min"`
	Max       any          `json:"max"`
	Mean      *float64     `json:"mean,omitempty"`
	Top       []ValueCount `json:"top"`
	Histogram []Bucket     `json:"histogram,omitempty"`
	Trend     []Bucket     `json:"trend,omitempty"`
}

type TableProfile struct {
	Table      Object          `json:"table"`
	SampleSize int             `json:"sampleSize"`
	Sampled    bool            `json:"sampled"`
	Columns    []ColumnProfile `json:"columns"`
}

type HeatmapCell struct {
	X     any     `json:"x"`
	Y     any     `json:"y"`
	Value float64 `json:"value"`
}

type AnalysisRequest struct {
	Database     string `json:"database"`
	Table        string `json:"table"`
	X            string `json:"x"`
	Y            string `json:"y"`
	Category     string `json:"category"`
	Metric       string `json:"metric"`
	MetricColumn string `json:"metricColumn"`
	SampleSize   int    `json:"sampleSize"`
}

func analysisSample(size int) int {
	if size <= 0 {
		return 5000
	}
	if size > 5000 {
		return 5000
	}
	return size
}

func (c *Connection) Profile(ctx context.Context, database, table string, sampleSize int) (TableProfile, error) {
	sampleSize = analysisSample(sampleSize)
	tableName, err := qualifiedTable(database, table)
	if err != nil {
		return TableProfile{}, err
	}
	var object Object
	if err := c.db.QueryRowContext(ctx, "SELECT TABLE_NAME,TABLE_TYPE,COALESCE(ENGINE,''),COALESCE(TABLE_ROWS,0),COALESCE(DATA_LENGTH+INDEX_LENGTH,0),COALESCE(TABLE_COLLATION,'') FROM information_schema.TABLES WHERE TABLE_SCHEMA=? AND TABLE_NAME=?", database, table).Scan(&object.Name, &object.Type, &object.Engine, &object.Rows, &object.Size, &object.Collation); err != nil {
		return TableProfile{}, PublicError(err)
	}
	metadata, err := c.Metadata(ctx, database, table)
	if err != nil {
		return TableProfile{}, err
	}
	profile := TableProfile{Table: object, SampleSize: sampleSize, Sampled: true, Columns: make([]ColumnProfile, 0, len(metadata))}
	for _, column := range metadata {
		columnName, _ := quoteIdentifier(column.Name)
		item := ColumnProfile{Name: column.Name, Type: column.Type, Top: []ValueCount{}}
		query := "SELECT COUNT(*),COUNT(" + columnName + "),COUNT(DISTINCT " + columnName + "),MIN(" + columnName + "),MAX(" + columnName + "),AVG(" + columnName + ") FROM (SELECT " + columnName + " FROM " + tableName + " LIMIT ?) sample"
		var min, max any
		var mean sql.NullFloat64
		if err := c.db.QueryRowContext(ctx, query, sampleSize).Scan(&item.Sample, &item.NullCount, &item.Distinct, &min, &max, &mean); err != nil {
			return TableProfile{}, PublicError(err)
		}
		item.NullCount = item.Sample - item.NullCount
		item.Min, err = normalizeCell(min)
		if err != nil {
			return TableProfile{}, err
		}
		item.Max, err = normalizeCell(max)
		if err != nil {
			return TableProfile{}, err
		}
		if mean.Valid && isNumericType(column.Type) {
			item.Mean = &mean.Float64
		}
		topQuery := "SELECT " + columnName + ",COUNT(*) FROM (SELECT " + columnName + " FROM " + tableName + " LIMIT ?) sample GROUP BY " + columnName + " ORDER BY COUNT(*) DESC LIMIT 10"
		rows, err := c.db.QueryContext(ctx, topQuery, sampleSize)
		if err != nil {
			return TableProfile{}, PublicError(err)
		}
		for rows.Next() {
			var value any
			var count int64
			if err := rows.Scan(&value, &count); err != nil {
				rows.Close()
				return TableProfile{}, err
			}
			normalized, err := normalizeCell(value)
			if err != nil {
				rows.Close()
				return TableProfile{}, err
			}
			item.Top = append(item.Top, ValueCount{Value: normalized, Count: float64(count)})
		}
		if err := rows.Close(); err != nil {
			return TableProfile{}, err
		}
		if isNumericType(column.Type) || isDateType(column.Type) {
			buckets, err := c.sampleBuckets(ctx, tableName, columnName, column.Type, sampleSize, isNumericType(column.Type))
			if err != nil {
				return TableProfile{}, err
			}
			if isNumericType(column.Type) {
				item.Histogram = buckets
			} else {
				item.Trend = buckets
			}
		}
		profile.Columns = append(profile.Columns, item)
	}
	return profile, nil
}

func isNumericType(value string) bool {
	value = strings.ToLower(value)
	for _, kind := range []string{"int", "decimal", "float", "double", "numeric"} {
		if strings.Contains(value, kind) {
			return true
		}
	}
	return false
}

func isDateType(value string) bool {
	value = strings.ToLower(value)
	return strings.Contains(value, "date") || strings.Contains(value, "time") || strings.Contains(value, "year")
}

func (c *Connection) sampleBuckets(ctx context.Context, tableName, columnName, columnType string, sampleSize int, numeric bool) ([]Bucket, error) {
	rows, err := c.db.QueryContext(ctx, "SELECT "+columnName+" FROM "+tableName+" WHERE "+columnName+" IS NOT NULL LIMIT ?", sampleSize)
	if err != nil {
		return nil, PublicError(err)
	}
	defer rows.Close()
	if numeric {
		min, max := 0.0, 0.0
		counts := make([]int64, 10)
		values := make([]float64, 0, sampleSize)
		for rows.Next() {
			var raw sql.RawBytes
			if err := rows.Scan(&raw); err != nil {
				return nil, err
			}
			value, err := strconv.ParseFloat(string(raw), 64)
			if err != nil {
				continue
			}
			values = append(values, value)
			if len(values) == 1 || value < min {
				min = value
			}
			if len(values) == 1 || value > max {
				max = value
			}
		}
		if len(values) == 0 {
			return []Bucket{}, nil
		}
		if max == min {
			return []Bucket{{Label: fmt.Sprintf("%.4g", min), Count: int64(len(values))}}, nil
		}
		width := (max - min) / 10
		for _, value := range values {
			index := int((value - min) / width)
			if index >= 10 {
				index = 9
			}
			if index < 0 {
				index = 0
			}
			counts[index]++
		}
		buckets := make([]Bucket, 10)
		for i := range buckets {
			buckets[i] = Bucket{Label: fmt.Sprintf("%.3g", min+float64(i)*width), Count: counts[i]}
		}
		return buckets, rows.Err()
	}
	counts := make(map[string]int64)
	for rows.Next() {
		var raw sql.RawBytes
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		value := string(raw)
		if len(value) >= 7 {
			value = value[:7]
		}
		counts[value]++
	}
	buckets := make([]Bucket, 0, len(counts))
	for label, count := range counts {
		buckets = append(buckets, Bucket{Label: label, Count: count})
	}
	for i := 0; i < len(buckets); i++ {
		for j := i + 1; j < len(buckets); j++ {
			if buckets[j].Label < buckets[i].Label {
				buckets[i], buckets[j] = buckets[j], buckets[i]
			}
		}
	}
	if len(buckets) > 30 {
		buckets = buckets[len(buckets)-30:]
	}
	return buckets, rows.Err()
}

func (c *Connection) Heatmap(ctx context.Context, req AnalysisRequest) ([]HeatmapCell, error) {
	if err := c.validateAnalysisColumns(req.Database, req.Table, req.X, req.Y, req.Metric, req.MetricColumn); err != nil {
		return nil, err
	}
	x, _ := quoteIdentifier(req.X)
	y, _ := quoteIdentifier(req.Y)
	tableName, _ := qualifiedTable(req.Database, req.Table)
	metric := "COUNT(*)"
	if req.Metric == "sum" || req.Metric == "avg" {
		value, _ := quoteIdentifier(req.MetricColumn)
		metric = strings.ToUpper(req.Metric) + "(" + value + ")"
	}
	query := "SELECT " + x + "," + y + "," + metric + " FROM " + tableName + " GROUP BY " + x + "," + y + " LIMIT 626"
	rows, err := c.db.QueryContext(ctx, query)
	if err != nil {
		return nil, PublicError(err)
	}
	defer rows.Close()
	cells := make([]HeatmapCell, 0, 625)
	for rows.Next() {
		var xValue, yValue any
		var value float64
		if err := rows.Scan(&xValue, &yValue, &value); err != nil {
			return nil, err
		}
		cell := HeatmapCell{Value: value}
		var err error
		cell.X, err = normalizeCell(xValue)
		if err != nil {
			return nil, err
		}
		cell.Y, err = normalizeCell(yValue)
		if err != nil {
			return nil, err
		}
		cells = append(cells, cell)
		if len(cells) > 625 {
			return nil, errors.New("热力图超过 25×25 单元格，请增加过滤条件")
		}
	}
	return cells, rows.Err()
}

func (c *Connection) Distribution(ctx context.Context, req AnalysisRequest) ([]ValueCount, error) {
	if req.Category == "" {
		req.Category = req.X
	}
	if err := c.validateAnalysisColumns(req.Database, req.Table, req.Category, req.Category, req.Metric, req.MetricColumn); err != nil {
		return nil, err
	}
	category, _ := quoteIdentifier(req.Category)
	tableName, _ := qualifiedTable(req.Database, req.Table)
	metric := "COUNT(*)"
	if req.Metric == "sum" {
		value, _ := quoteIdentifier(req.MetricColumn)
		metric = "SUM(" + value + ")"
	}
	sampleSize := analysisSample(req.SampleSize)
	query := "SELECT " + category + "," + metric + " FROM (SELECT " + category + " FROM " + tableName + " LIMIT ?) sample GROUP BY " + category + " ORDER BY " + metric + " DESC LIMIT 8"
	if req.Metric == "sum" {
		value, _ := quoteIdentifier(req.MetricColumn)
		query = "SELECT " + category + ",SUM(" + value + ") FROM (SELECT " + category + "," + value + " FROM " + tableName + " LIMIT ?) sample GROUP BY " + category + " ORDER BY SUM(" + value + ") DESC LIMIT 8"
	}
	rows, err := c.db.QueryContext(ctx, query, sampleSize)
	if err != nil {
		return nil, PublicError(err)
	}
	defer rows.Close()
	values := make([]ValueCount, 0, 9)
	var topTotal float64
	for rows.Next() {
		var categoryValue any
		var count float64
		if err := rows.Scan(&categoryValue, &count); err != nil {
			return nil, err
		}
		normalized, err := normalizeCell(categoryValue)
		if err != nil {
			return nil, err
		}
		values = append(values, ValueCount{Value: normalized, Count: count})
		topTotal += count
	}
	var total sql.NullFloat64
	totalMetric := "COUNT(*)"
	selected := category
	if req.Metric == "sum" {
		value, _ := quoteIdentifier(req.MetricColumn)
		totalMetric = "SUM(" + value + ")"
		selected += "," + value
	}
	if err := c.db.QueryRowContext(ctx, "SELECT "+totalMetric+" FROM (SELECT "+selected+" FROM "+tableName+" LIMIT ?) sample", sampleSize).Scan(&total); err != nil && err != sql.ErrNoRows {
		return nil, PublicError(err)
	}
	if other := total.Float64 - topTotal; total.Valid && other > 0 {
		values = append(values, ValueCount{Value: "其他", Count: other})
	}
	return values, rows.Err()
}

func (c *Connection) validateAnalysisColumns(database, table, x, y, metric, metricColumn string) error {
	if metric == "" {
		metric = "count"
	}
	if metric != "count" && metric != "sum" && metric != "avg" {
		return errors.New("分析指标无效")
	}
	metadata, err := c.Metadata(context.Background(), database, table)
	if err != nil {
		return err
	}
	columns := make(map[string]string)
	for _, column := range metadata {
		columns[column.Name] = column.Type
	}
	if _, ok := columns[x]; !ok {
		return errors.New("分析 X 维度列不存在")
	}
	if _, ok := columns[y]; !ok {
		return errors.New("分析 Y 维度列不存在")
	}
	if metric != "count" {
		kind, ok := columns[metricColumn]
		if !ok || !isNumericType(kind) {
			return errors.New("SUM/AVG 需要数值列")
		}
	}
	return nil
}

func AnalysisTimeout() time.Duration { return 60 * time.Second }
