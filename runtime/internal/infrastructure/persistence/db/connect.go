package db

import (
	"context"
	"fmt"
	stdlog "log"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/driver/sqlserver"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

const (
	DriverPostgres  = "postgres"
	DriverMySQL     = "mysql"
	DriverSQLite    = "sqlite"
	DriverSQLServer = "sqlserver"
	DriverOracle    = "oracle"
)

type Options struct {
	Driver          string
	DSN             string
	MaxOpenConns    int
	MaxIdleConns    int
	ConnMaxLifetime time.Duration
	LogLevel        string
}

func Open(opts Options, logger *slog.Logger) (*gorm.DB, error) {
	dialector, err := dialect(opts.Driver, opts.DSN)
	if err != nil {
		return nil, err
	}

	tables := &sync.Map{}
	dialector = knownTables{Dialector: dialector, seen: tables}

	gcfg := &gorm.Config{
		// A statement is prepared once, the least used ones are closed.
		PrepareStmt:        true,
		PrepareStmtMaxSize: 128,
		Logger:             newGormLogger(logger, opts.LogLevel),
		NowFunc: func() time.Time {
			return time.Now().UTC()
		},
	}

	gdb, err := gorm.Open(dialector, gcfg)
	if err != nil {
		return nil, fmt.Errorf("db: open %s: %w", opts.Driver, err)
	}

	if err := gdb.Callback().Raw().After("gorm:raw").Register("tables:schema", func(tx *gorm.DB) { forgetTables(tx, tables) }); err != nil {
		return nil, fmt.Errorf("db: known tables: %w", err)
	}
	if err := useTableVersions(gdb); err != nil {
		return nil, fmt.Errorf("db: table versions: %w", err)
	}
	if opts.Driver == DriverSQLite || opts.Driver == DriverPostgres {
		if err := useAbsenceFilter(gdb); err != nil {
			return nil, fmt.Errorf("db: absence filter: %w", err)
		}
		if f, ok := gdb.Config.Plugins[absencePlugin].(*absenceFilter); ok && opts.Driver == DriverPostgres {
			f.dsn, f.logger = opts.DSN, logger
		}
	}

	sqlDB, err := gdb.DB()
	if err != nil {
		return nil, fmt.Errorf("db: get sql.DB: %w", err)
	}
	if opts.MaxOpenConns > 0 {
		sqlDB.SetMaxOpenConns(opts.MaxOpenConns)
	}
	if opts.Driver == DriverSQLite {
		// Opening a SQLite connection reads the schema and sets its pragmas:
		// connections are kept, not closed and reopened under load.
		sqlDB.SetMaxIdleConns(max(opts.MaxOpenConns, opts.MaxIdleConns))
	} else if opts.MaxIdleConns > 0 {
		sqlDB.SetMaxIdleConns(opts.MaxIdleConns)
	}
	if opts.ConnMaxLifetime > 0 {
		sqlDB.SetConnMaxLifetime(opts.ConnMaxLifetime)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := sqlDB.PingContext(ctx); err != nil {
		return nil, fmt.Errorf("db: ping %s: %w", opts.Driver, err)
	}

	return gdb, nil
}

func dialect(driver, dsn string) (gorm.Dialector, error) {
	switch driver {
	case DriverPostgres:
		return postgres.Open(dsn), nil
	case DriverMySQL:
		return mysql.Open(dsn), nil
	case DriverSQLite:
		ensureSQLiteDir(dsn)
		return sqlite.Open(SQLiteDSNWithPragmas(dsn)), nil
	case DriverSQLServer:
		return sqlserver.Open(dsn), nil
	case DriverOracle:
		return oracleDialect(dsn)
	default:
		return nil, fmt.Errorf("db: unknown driver %q (supported: postgres, mysql, sqlite, sqlserver, oracle)", driver)
	}
}

func SQLiteDSNWithPragmas(dsn string) string {
	add := []string{}
	if !strings.Contains(dsn, "_pragma=journal_mode") {
		add = append(add, "_pragma=journal_mode(WAL)")
	}
	if !strings.Contains(dsn, "_pragma=busy_timeout") {
		add = append(add, "_pragma=busy_timeout(5000)")
	}
	if !strings.Contains(dsn, "_pragma=synchronous") {
		add = append(add, "_pragma=synchronous(NORMAL)")
	}
	if !strings.Contains(dsn, "_pragma=temp_store") {
		add = append(add, "_pragma=temp_store(MEMORY)")
	}
	if len(add) == 0 {
		return dsn
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	return dsn + sep + strings.Join(add, "&")
}

func ensureSQLiteDir(dsn string) {
	p := strings.TrimPrefix(strings.TrimSpace(dsn), "file:")
	if i := strings.IndexByte(p, '?'); i >= 0 {
		p = p[:i]
	}
	if p == "" || strings.HasPrefix(p, ":") {
		return
	}
	if dir := filepath.Dir(p); dir != "" && dir != "." {
		_ = os.MkdirAll(dir, 0o755)
	}
}

func newGormLogger(logger *slog.Logger, level string) gormlogger.Interface {
	var lvl gormlogger.LogLevel
	switch level {
	case "silent":
		lvl = gormlogger.Silent
	case "error":
		lvl = gormlogger.Error
	case "info":
		lvl = gormlogger.Info
	default:
		lvl = gormlogger.Warn
	}
	// A lookup that finds nothing is an answer, not an error: logged, it buried the real errors under up to a million
	// lines a day and pushed the journal down to sixteen hours (02/11). Real errors and slow queries stay, without
	// the colour codes that made the lines unreadable once in the journal.
	return gormlogger.New(stdlog.New(os.Stdout, "\r\n", stdlog.LstdFlags), gormlogger.Config{
		SlowThreshold:             200 * time.Millisecond,
		LogLevel:                  lvl,
		IgnoreRecordNotFoundError: true,
		Colorful:                  false,
	})
}
