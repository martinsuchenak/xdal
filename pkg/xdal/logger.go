package xdal

import (
	"context"
	"database/sql"
	"sync"
	"time"
)

// Logger defines a structured logging interface with six log levels.
// It is compatible with github.com/fortix/go-libs/logger.
type Logger interface {
	Trace(msg string, keysAndValues ...any)
	Debug(msg string, keysAndValues ...any)
	Info(msg string, keysAndValues ...any)
	Warn(msg string, keysAndValues ...any)
	Error(msg string, keysAndValues ...any)
	Fatal(msg string, keysAndValues ...any)
}

// ContextLogger is optionally implemented by a Logger that wants the context
// of each database operation, for example to add a request id or tenant
// carried in it. xdal calls WithContext with the operation's context and logs
// through the Logger it returns.
type ContextLogger interface {
	WithContext(ctx context.Context) Logger
}

// LoggerFor returns the logger to use for an operation running under ctx:
// log.WithContext(ctx) when log implements ContextLogger, otherwise log.
func LoggerFor(ctx context.Context, log Logger) Logger {
	if ctx == nil {
		return log
	}
	if cl, ok := log.(ContextLogger); ok {
		if l := cl.WithContext(ctx); l != nil {
			return l
		}
	}
	return log
}

// NoopLogger is a no-op Logger that discards all log output.
type NoopLogger struct{}

func (n NoopLogger) Trace(msg string, keysAndValues ...any) {}
func (n NoopLogger) Debug(msg string, keysAndValues ...any) {}
func (n NoopLogger) Info(msg string, keysAndValues ...any)  {}
func (n NoopLogger) Warn(msg string, keysAndValues ...any)  {}
func (n NoopLogger) Error(msg string, keysAndValues ...any) {}
func (n NoopLogger) Fatal(msg string, keysAndValues ...any) {}

var noopLogger = NoopLogger{}

// NoopLoggerInstance returns a shared NoopLogger instance.
func NoopLoggerInstance() Logger {
	return noopLogger
}

// DBExecutor is a common interface for Exec, Query, and QueryRow,
// satisfied by both BaseDB and Tx, enabling functions that accept either.
type DBExecutor interface {
	Exec(ctx context.Context, query string, args ...interface{}) (sql.Result, error)
	Query(ctx context.Context, query string, args ...interface{}) (*sql.Rows, error)
	QueryRow(ctx context.Context, query string, args ...interface{}) *sql.Row
}

// BaseDB wraps a *sql.DB with structured query logging.
// All database operations are logged at Debug level with query text, arguments,
// and duration. Errors are logged at Error level.
type BaseDB struct {
	db      *sql.DB
	dialect Dialect
	mu      sync.RWMutex
	log     Logger
	logArgs bool
	slow    time.Duration
}

// NewBaseDB creates a BaseDB wrapping the given *sql.DB. If log is nil, logging is disabled.
func NewBaseDB(db *sql.DB, dialect Dialect, log Logger) *BaseDB {
	if log == nil {
		log = noopLogger
	}
	return &BaseDB{db: db, dialect: dialect, log: log}
}

func (b *BaseDB) SetLogger(log Logger) {
	if log == nil {
		log = noopLogger
	}
	b.mu.Lock()
	b.log = log
	b.mu.Unlock()
}

func (b *BaseDB) SetLogArgs(enabled bool) {
	b.mu.Lock()
	b.logArgs = enabled
	b.mu.Unlock()
}

// SetSlowQueryThreshold logs Exec and Query calls (on the connection and in
// transactions) that take at least d at Warn level as "slow query", with
// their query and duration. Zero, the default, disables it. QueryRow is not
// timed, because *sql.Row runs the query when Scan is called.
func (b *BaseDB) SetSlowQueryThreshold(d time.Duration) {
	b.mu.Lock()
	b.slow = d
	b.mu.Unlock()
}

func (b *BaseDB) getSlow() time.Duration {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.slow
}

// logDone logs the end of a timed operation: at Warn as "slow query" when it
// reached the threshold, otherwise at Debug as msg.
func logDone(log Logger, slow time.Duration, msg, query string, elapsed time.Duration) {
	if slow > 0 && elapsed >= slow {
		log.Warn("slow query", "query", query, "duration", elapsed, "threshold", slow)
		return
	}
	log.Debug(msg, "query", query, "duration", elapsed)
}

// logger returns the logger for an operation under ctx.
func (b *BaseDB) logger(ctx context.Context) Logger {
	return LoggerFor(ctx, b.getLogger())
}

func (b *BaseDB) getLogger() Logger {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.log
}

func (b *BaseDB) getLogArgs() bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.logArgs
}

func (b *BaseDB) logArgsValue(args []interface{}) interface{} {
	if b.getLogArgs() {
		return args
	}
	return "<redacted>"
}

func (b *BaseDB) Exec(ctx context.Context, query string, args ...interface{}) (sql.Result, error) {
	log := b.logger(ctx)
	start := time.Now()
	log.Debug("query exec", "query", query, "args", b.logArgsValue(args))
	result, err := b.db.ExecContext(ctx, query, args...)
	elapsed := time.Since(start)
	if err != nil {
		log.Error("query exec error", "query", query, "error", err, "duration", elapsed)
		return nil, err
	}
	logDone(log, b.getSlow(), "query exec done", query, elapsed)
	return result, nil
}

func (b *BaseDB) Query(ctx context.Context, query string, args ...interface{}) (*sql.Rows, error) {
	log := b.logger(ctx)
	start := time.Now()
	log.Debug("query", "query", query, "args", b.logArgsValue(args))
	rows, err := b.db.QueryContext(ctx, query, args...)
	elapsed := time.Since(start)
	if err != nil {
		log.Error("query error", "query", query, "error", err, "duration", elapsed)
		return nil, err
	}
	logDone(log, b.getSlow(), "query done", query, elapsed)
	return rows, nil
}

func (b *BaseDB) QueryRow(ctx context.Context, query string, args ...interface{}) *sql.Row {
	b.logger(ctx).Debug("query_row", "query", query, "args", b.logArgsValue(args))
	return b.db.QueryRowContext(ctx, query, args...)
}

func (b *BaseDB) Close() error {
	b.getLogger().Debug("close")
	return b.db.Close()
}

func (b *BaseDB) Ping(ctx context.Context) error {
	b.logger(ctx).Debug("ping")
	return b.db.PingContext(ctx)
}

// DB returns the underlying *sql.DB for advanced use cases
// (connection pool configuration, raw queries, etc.).
func (b *BaseDB) DB() *sql.DB {
	return b.db
}

// Dialect returns the dialect used by this database connection.
func (b *BaseDB) Dialect() Dialect {
	return b.dialect
}

// Select starts a SELECT query pre-wired to this database connection.
// Call Query(ctx) or QueryRow(ctx) to execute directly, or Build() for the raw SQL.
func (b *BaseDB) Select(columns ...string) *SelectQuery {
	return &SelectQuery{columns: columns, dialect: b.dialect, db: b}
}

// Insert starts an INSERT query pre-wired to this database connection.
// Call Exec(ctx) to execute directly, or Build() for the raw SQL.
func (b *BaseDB) Insert(table string) *InsertQuery {
	return &InsertQuery{table: table, dialect: b.dialect, db: b}
}

// Update starts an UPDATE query pre-wired to this database connection.
// Call Exec(ctx) to execute directly, or Build() for the raw SQL.
func (b *BaseDB) Update(table string) *UpdateQuery {
	return &UpdateQuery{table: table, dialect: b.dialect, db: b}
}

// Delete starts a DELETE query pre-wired to this database connection.
// Call Exec(ctx) to execute directly, or Build() for the raw SQL.
func (b *BaseDB) Delete(table string) *DeleteQuery {
	return &DeleteQuery{table: table, dialect: b.dialect, db: b}
}

// NewQueryBuilder returns a standalone QueryBuilder using this connection's dialect.
// For direct execution, prefer the Select/Insert/Update/Delete factory methods instead.
func (b *BaseDB) NewQueryBuilder() *QueryBuilder {
	return NewQueryBuilder(b.dialect)
}

// WithTx executes fn within a transaction. If fn returns an error, the transaction
// is rolled back. If fn returns nil, the transaction is committed.
// This ensures proper cleanup even on panic.
func (b *BaseDB) WithTx(ctx context.Context, opts *sql.TxOptions, fn func(*Tx) error) error {
	tx, err := b.BeginTx(ctx, opts)
	if err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	committed = true
	return nil
}

// Tx wraps a *sql.Tx with structured query logging, mirroring BaseDB's interface.
// Statements log with their own context; Commit and Rollback, which take
// none, log with the context passed to BeginTx.
type Tx struct {
	tx      *sql.Tx
	base    Logger // the connection's logger, before WithContext
	log     Logger // base for the BeginTx context
	logArgs bool
	slow    time.Duration
}

func (b *BaseDB) BeginTx(ctx context.Context, opts *sql.TxOptions) (*Tx, error) {
	base := b.getLogger()
	log := LoggerFor(ctx, base)
	log.Debug("begin_tx")
	tx, err := b.db.BeginTx(ctx, opts)
	if err != nil {
		log.Error("begin_tx error", "error", err)
		return nil, err
	}
	return &Tx{tx: tx, base: base, log: log, logArgs: b.getLogArgs(), slow: b.getSlow()}, nil
}

func (t *Tx) logger(ctx context.Context) Logger {
	return LoggerFor(ctx, t.base)
}

func (t *Tx) logArgsValue(args []interface{}) interface{} {
	if t.logArgs {
		return args
	}
	return "<redacted>"
}

// Exec executes a query within the transaction, with logging.
func (t *Tx) Exec(ctx context.Context, query string, args ...interface{}) (sql.Result, error) {
	log := t.logger(ctx)
	start := time.Now()
	log.Debug("tx exec", "query", query, "args", t.logArgsValue(args))
	result, err := t.tx.ExecContext(ctx, query, args...)
	elapsed := time.Since(start)
	if err != nil {
		log.Error("tx exec error", "query", query, "error", err, "duration", elapsed)
		return nil, err
	}
	logDone(log, t.slow, "tx exec done", query, elapsed)
	return result, nil
}

// Query executes a query within the transaction that returns rows, with logging.
func (t *Tx) Query(ctx context.Context, query string, args ...interface{}) (*sql.Rows, error) {
	log := t.logger(ctx)
	start := time.Now()
	log.Debug("tx query", "query", query, "args", t.logArgsValue(args))
	rows, err := t.tx.QueryContext(ctx, query, args...)
	elapsed := time.Since(start)
	if err != nil {
		log.Error("tx query error", "query", query, "error", err, "duration", elapsed)
		return nil, err
	}
	logDone(log, t.slow, "tx query done", query, elapsed)
	return rows, nil
}

// QueryRow executes a query within the transaction expected to return at most one row.
// Note: duration and errors are not logged because *sql.Row defers execution until Scan().
func (t *Tx) QueryRow(ctx context.Context, query string, args ...interface{}) *sql.Row {
	t.logger(ctx).Debug("tx query_row", "query", query, "args", t.logArgsValue(args))
	return t.tx.QueryRowContext(ctx, query, args...)
}

// Commit commits the transaction, with logging.
func (t *Tx) Commit() error {
	t.log.Debug("tx commit")
	err := t.tx.Commit()
	if err != nil {
		t.log.Error("tx commit error", "error", err)
	}
	return err
}

// Rollback rolls back the transaction, with logging.
func (t *Tx) Rollback() error {
	t.log.Debug("tx rollback")
	err := t.tx.Rollback()
	if err != nil {
		t.log.Error("tx rollback error", "error", err)
	}
	return err
}
