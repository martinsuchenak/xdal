package xdal

import (
	"context"
	"testing"
	"time"
)

type reqKey struct{}

// ctxLogger records entries with the request id found in the context.
type ctxLogger struct {
	mockLogger
	ids map[string][]string // message -> request ids seen
}

type boundLogger struct {
	parent *ctxLogger
	id     string
}

func (c *ctxLogger) WithContext(ctx context.Context) Logger {
	id, _ := ctx.Value(reqKey{}).(string)
	return boundLogger{c, id}
}

func (b boundLogger) rec(level, msg string, kv []any) {
	b.parent.entries = append(b.parent.entries, logEntry{level, msg, kv})
	b.parent.ids[msg] = append(b.parent.ids[msg], b.id)
}
func (b boundLogger) Trace(msg string, kv ...any) { b.rec("trace", msg, kv) }
func (b boundLogger) Debug(msg string, kv ...any) { b.rec("debug", msg, kv) }
func (b boundLogger) Info(msg string, kv ...any)  { b.rec("info", msg, kv) }
func (b boundLogger) Warn(msg string, kv ...any)  { b.rec("warn", msg, kv) }
func (b boundLogger) Error(msg string, kv ...any) { b.rec("error", msg, kv) }
func (b boundLogger) Fatal(msg string, kv ...any) { b.rec("fatal", msg, kv) }

func TestContextLoggerGetsOperationContext(t *testing.T) {
	db, cleanup := setupTestDB(t)
	defer cleanup()
	log := &ctxLogger{ids: map[string][]string{}}
	bdb := NewBaseDB(db, &BaseDialect{Placeholder: QuestionMarkPlaceholder}, log)
	ctx := context.WithValue(context.Background(), reqKey{}, "req-1")

	if _, err := bdb.Exec(ctx, "CREATE TABLE t (id INTEGER)"); err != nil {
		t.Fatal(err)
	}
	rows, err := bdb.Query(ctx, "SELECT id FROM t")
	if err != nil {
		t.Fatal(err)
	}
	_ = rows.Close()
	_ = bdb.QueryRow(ctx, "SELECT 1").Scan(new(int))
	_, _ = bdb.Exec(ctx, "SELECT * FROM missing")

	tx, err := bdb.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	// A statement's own context wins over the BeginTx context.
	ctx2 := context.WithValue(context.Background(), reqKey{}, "req-2")
	if _, err := tx.Exec(ctx2, "INSERT INTO t VALUES (1)"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	want := map[string]string{
		"query exec": "req-1", "query": "req-1", "query_row": "req-1", "query exec error": "req-1",
		"begin_tx": "req-1", "tx exec": "req-2", "tx commit": "req-1",
	}
	for msg, id := range want {
		got := log.ids[msg]
		if len(got) == 0 || got[len(got)-1] != id {
			t.Errorf("%q logged with request ids %v, want %q", msg, got, id)
		}
	}
}

func TestLoggerForPlainLogger(t *testing.T) {
	m := &mockLogger{}
	if LoggerFor(context.Background(), m) != Logger(m) {
		t.Fatal("a plain Logger must be returned unchanged")
	}
}

func TestSlowQueryThreshold(t *testing.T) {
	db, cleanup := setupTestDB(t)
	defer cleanup()
	log := &mockLogger{}
	bdb := NewBaseDB(db, &BaseDialect{Placeholder: QuestionMarkPlaceholder}, log)
	ctx := context.Background()

	if _, err := bdb.Exec(ctx, "CREATE TABLE t (id INTEGER)"); err != nil {
		t.Fatal(err)
	}
	if log.find("warn", "slow query") != nil {
		t.Fatal("slow query logged with the threshold off")
	}
	bdb.SetSlowQueryThreshold(time.Nanosecond)
	if _, err := bdb.Exec(ctx, "INSERT INTO t VALUES (1)"); err != nil {
		t.Fatal(err)
	}
	tx, _ := bdb.BeginTx(ctx, nil)
	rows, err := tx.Query(ctx, "SELECT id FROM t")
	if err != nil {
		t.Fatal(err)
	}
	_ = rows.Close()
	_ = tx.Rollback()
	n := 0
	for _, e := range log.entries {
		if e.level == "warn" && e.msg == "slow query" {
			n++
		}
	}
	if n != 2 || !log.hasKey("slow query", "threshold") {
		t.Fatalf("want 2 slow query lines with a threshold, got %d", n)
	}
	bdb.SetSlowQueryThreshold(time.Hour)
	before := len(log.entries)
	_, _ = bdb.Exec(ctx, "INSERT INTO t VALUES (2)")
	for _, e := range log.entries[before:] {
		if e.msg == "slow query" {
			t.Fatal("fast query logged as slow")
		}
	}
}
