package mysqlstore

import "testing"

func TestSQLValidationRejectsWriteBypass(t *testing.T) {
	readCases := []string{
		"SELECT * FROM metrics INTO OUTFILE '/tmp/x'",
		"SELECT * FROM metrics INTO DUMPFILE '/tmp/x'",
		"EXPLAIN ANALYZE DELETE FROM metrics WHERE id=1",
		"SELECT * FROM metrics FOR UPDATE",
		"SELECT * FROM metrics LOCK IN SHARE MODE",
	}
	for _, statement := range readCases {
		if err := validateSQL(SQLRequest{Statements: []string{statement}}, false); err == nil {
			t.Fatalf("dangerous read statement accepted: %s", statement)
		}
	}
	if err := validateSQL(SQLRequest{Statements: []string{"SELECT COUNT(*) FROM metrics"}}, false); err != nil {
		t.Fatalf("plain SELECT rejected: %v", err)
	}
}

func TestSQLValidationRejectsSessionControl(t *testing.T) {
	for _, statement := range []string{"BEGIN", "START TRANSACTION", "COMMIT", "ROLLBACK", "SAVEPOINT a", "SET autocommit=0", "LOCK TABLES metrics READ"} {
		req := SQLRequest{Statements: []string{statement}, ConfirmWrite: true, ConfirmDestructive: true}
		if err := validateSQL(req, true); err == nil {
			t.Fatalf("session control statement accepted: %s", statement)
		}
	}
}

func TestDestructiveDetectionIgnoresCommentsAndIdentifierText(t *testing.T) {
	destructive := []string{
		"DELETE FROM metrics -- WHERE",
		"DELETE FROM metrics /* WHERE id=1 */",
		"DELETE FROM `where`",
		"-- comment\nDROP TABLE metrics",
		"UPDATE metrics SET name='WHERE'",
	}
	for _, statement := range destructive {
		if !isDestructive(statement) {
			t.Fatalf("destructive statement not detected: %s", statement)
		}
	}
	safe := []string{
		"DELETE FROM metrics WHERE id=1",
		"DELETE FROM metrics WHERE id=1 -- trailing",
		"UPDATE metrics SET name='x' WHERE id=1",
	}
	for _, statement := range safe {
		if isDestructive(statement) {
			t.Fatalf("conditional statement marked destructive: %s", statement)
		}
	}
	if err := validateSQL(SQLRequest{Statements: []string{"DELETE FROM metrics -- WHERE"}, ConfirmWrite: true}, true); err == nil {
		t.Fatal("comment-hidden unconditional DELETE accepted without destructive confirmation")
	}
}
