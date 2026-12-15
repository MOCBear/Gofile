package mysqlstore

import (
	"context"
	"os"
	"testing"
	"time"
)

func testConnection(t *testing.T) (*Manager, string) {
	t.Helper()
	address := os.Getenv("GOFILE_MYSQL_TEST_ADDR")
	if address == "" {
		t.Skip("GOFILE_MYSQL_TEST_ADDR is not set")
	}
	manager := NewManager(2)
	connection, err := manager.Connect(context.Background(), Config{Address: address, Username: "root", Database: "gofile_test", TLSMode: "disabled"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Close)
	return manager, connection.ID
}

func TestMySQLBrowsingCRUDAndTransaction(t *testing.T) {
	manager, id := testConnection(t)
	connection, err := manager.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	databases, _, err := connection.Databases(ctx, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, database := range databases {
		if database.Name == "gofile_test" {
			found = true
		}
	}
	if !found {
		t.Fatal("gofile_test database not listed")
	}
	tables, _, err := connection.Tables(ctx, "gofile_test", 0, 100)
	if err != nil || len(tables) != 2 {
		t.Fatalf("tables=%#v err=%v", tables, err)
	}
	page, err := connection.Rows(ctx, "gofile_test", "metrics", 0, 5)
	if err != nil || len(page.Rows) != 5 || !page.HasMore {
		t.Fatalf("page=%#v err=%v", page, err)
	}
	metadata, err := connection.Metadata(ctx, "gofile_test", "metrics")
	if err != nil || len(metadata) != 7 || !metadata[0].Primary {
		t.Fatalf("metadata=%#v err=%v", metadata, err)
	}
	relations, err := connection.Relations(ctx, "gofile_test")
	if err != nil || len(relations) != 2 {
		t.Fatalf("relations=%#v err=%v", relations, err)
	}

	inserted, err := connection.InsertRow(ctx, RowChange{Database: "gofile_test", Table: "categories", Values: map[string]any{"name": "TEST"}})
	if err != nil || inserted.LastInsertID == 0 {
		t.Fatalf("insert=%#v err=%v", inserted, err)
	}
	keys := map[string]any{"id": inserted.LastInsertID}
	updated, err := connection.UpdateRow(ctx, RowChange{Database: "gofile_test", Table: "categories", Values: map[string]any{"name": "TEST-UPDATED"}, Keys: keys})
	if err != nil || updated.AffectedRows != 1 {
		t.Fatalf("update=%#v err=%v", updated, err)
	}
	deleted, err := connection.DeleteRow(ctx, RowChange{Database: "gofile_test", Table: "categories", Keys: keys})
	if err != nil || deleted.AffectedRows != 1 {
		t.Fatalf("delete=%#v err=%v", deleted, err)
	}

	if _, err := connection.ExecuteSQL(ctx, SQLRequest{Statements: []string{"INSERT INTO metrics (category,amount,recorded_at) VALUES ('ROLLBACK',1,'2026-01-01')"}, Atomic: true}); err == nil {
		t.Fatal("write without confirmation was accepted")
	}
	_, err = connection.ExecuteSQL(ctx, SQLRequest{Statements: []string{
		"INSERT INTO metrics (id,category,amount,recorded_at) VALUES (1000001,'ROLLBACK',1,'2026-01-01')",
		"INSERT INTO metrics (id,category,amount,recorded_at) VALUES (1000001,'ROLLBACK',2,'2026-01-01')",
	}, Atomic: true, ConfirmWrite: true, ConfirmDestructive: true})
	if err == nil {
		t.Fatal("duplicate key did not fail")
	}
	results, err := connection.QuerySQL(ctx, SQLRequest{Statements: []string{"SELECT COUNT(*) FROM metrics WHERE id=1000001"}})
	if err != nil || len(results) != 1 || len(results[0].Rows) != 1 || results[0].Rows[0][0] != int64(0) {
		t.Fatalf("rollback check=%#v err=%v", results, err)
	}
	if _, err := connection.ExecuteSQL(ctx, SQLRequest{Statements: []string{"INSERT INTO metrics (id,category,amount,recorded_at) VALUES (1000001,'COMMIT',1,'2026-01-01')"}, Atomic: true, ConfirmWrite: true, ConfirmDestructive: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := connection.ExecuteSQL(ctx, SQLRequest{Statements: []string{"DELETE FROM metrics WHERE id=1000001"}, Atomic: true, ConfirmWrite: true, ConfirmDestructive: true}); err != nil {
		t.Fatal(err)
	}
}

func TestMySQLAnalysisAndCancellation(t *testing.T) {
	manager, id := testConnection(t)
	connection, _ := manager.Get(id)
	ctx := context.Background()
	profile, err := connection.Profile(ctx, "gofile_test", "metrics", 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(profile.Columns) != 7 {
		t.Fatalf("profile columns=%d", len(profile.Columns))
	}
	var nullable, amount ColumnProfile
	for _, column := range profile.Columns {
		if column.Name == "nullable_text" {
			nullable = column
		}
		if column.Name == "amount" {
			amount = column
		}
	}
	if nullable.NullCount != 3 {
		t.Fatalf("nullable profile=%#v", nullable)
	}
	if len(amount.Histogram) == 0 || amount.Mean == nil {
		t.Fatalf("amount profile=%#v", amount)
	}
	cells, err := connection.Heatmap(ctx, AnalysisRequest{Database: "gofile_test", Table: "metrics", X: "category", Y: "category", Metric: "count"})
	if err != nil || len(cells) != 3 {
		t.Fatalf("cells=%#v err=%v", cells, err)
	}
	distribution, err := connection.Distribution(ctx, AnalysisRequest{Database: "gofile_test", Table: "metrics", Category: "category", Metric: "count"})
	if err != nil || len(distribution) != 3 {
		t.Fatalf("distribution=%#v err=%v", distribution, err)
	}
	if distribution[0].Count != 2 {
		t.Fatalf("unexpected category count=%#v", distribution[0])
	}
	sums, err := connection.Distribution(ctx, AnalysisRequest{Database: "gofile_test", Table: "metrics", Category: "category", Metric: "sum", MetricColumn: "amount"})
	if err != nil {
		t.Fatal(err)
	}
	expected := map[string]float64{"A": 30.5, "B": 70, "C": 110}
	for _, item := range sums {
		if expected[item.Value.(string)] != item.Count {
			t.Fatalf("unexpected SUM distribution: %#v", sums)
		}
	}
	cancelCtx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	started := time.Now()
	if _, err := connection.QuerySQL(cancelCtx, SQLRequest{Statements: []string{"SELECT SLEEP(5)"}}); err == nil {
		t.Fatal("SLEEP was not cancelled")
	}
	if time.Since(started) > 2*time.Second {
		t.Fatal("cancellation took too long")
	}
}

func TestMySQLUnixSocket(t *testing.T) {
	address := os.Getenv("GOFILE_MYSQL_TEST_SOCKET")
	if address == "" {
		t.Skip("GOFILE_MYSQL_TEST_SOCKET is not set")
	}
	manager := NewManager(1)
	defer manager.Close()
	info, err := manager.Connect(context.Background(), Config{Address: address, Username: "root", Database: "gofile_test"})
	if err != nil {
		t.Fatal(err)
	}
	if info.Protocol != "mysql" {
		t.Fatalf("unexpected info=%#v", info)
	}
}

func TestMySQLSafetyValidation(t *testing.T) {
	if _, err := quoteIdentifier("table`name"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"", "a.b", "a\x00b"} {
		if _, err := quoteIdentifier(name); err == nil {
			t.Fatalf("unsafe identifier accepted: %q", name)
		}
	}
	if !isDestructive("DELETE FROM metrics") {
		t.Fatal("unconditional DELETE was not marked destructive")
	}
	if isDestructive("DELETE FROM metrics WHERE id=1") {
		t.Fatal("conditional DELETE was marked destructive")
	}
	if err := validateSQL(SQLRequest{Statements: []string{"DROP TABLE metrics"}, ConfirmWrite: true}, true); err == nil {
		t.Fatal("destructive SQL accepted without confirmation")
	}
}
