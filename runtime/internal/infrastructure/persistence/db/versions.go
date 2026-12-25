package db

import (
	"strings"
	"sync"
	"sync/atomic"

	"gorm.io/gorm"
)

var (
	tableVersions  sync.Map
	rowVersions    sync.Map
	untrackedWrite atomic.Uint64
)

// TableVersion moves on every write to table, on this node or another one.
func TableVersion(table string) uint64 {
	v, _ := tableVersions.LoadOrStore(table, new(atomic.Uint64))
	return v.(*atomic.Uint64).Load() + untrackedWrite.Load()
}

// RowsVersion moves when a row of table already there may have changed: an
// update, a delete or a write that cannot be told apart. An insert does not move
// it, so a cache of rows found (never of rows missing) stays valid when rows are added.
func RowsVersion(table string) uint64 {
	v, _ := rowVersions.LoadOrStore(table, new(atomic.Uint64))
	return v.(*atomic.Uint64).Load() + untrackedWrite.Load()
}

func bumpTableOp(table string, insert bool) {
	if table == "" {
		untrackedWrite.Add(1)
		return
	}
	v, _ := tableVersions.LoadOrStore(table, new(atomic.Uint64))
	v.(*atomic.Uint64).Add(1)
	if !insert {
		r, _ := rowVersions.LoadOrStore(table, new(atomic.Uint64))
		r.(*atomic.Uint64).Add(1)
	}
}

func bumpWritten(db *gorm.DB) {
	if db.Statement == nil {
		untrackedWrite.Add(1)
		return
	}
	bumpStatement(db, db.Statement.Table, false)
}

func bumpStatement(db *gorm.DB, table string, insert bool) {
	bumpTableOp(table, insert)
	if !insert && !isKeyedWrite(db) {
		everyKeyChanged(table)
	}
}

// bumpCreated: an insert, unless it also updates rows on conflict.
func bumpCreated(db *gorm.DB) {
	if db.Statement == nil {
		untrackedWrite.Add(1)
		return
	}
	_, upsert := db.Statement.Clauses["ON CONFLICT"]
	bumpStatement(db, db.Statement.Table, !upsert)
}

func bumpRaw(db *gorm.DB) {
	if db.Statement == nil {
		untrackedWrite.Add(1)
		return
	}
	sql := strings.ToUpper(strings.TrimSpace(db.Statement.SQL.String()))
	if strings.HasPrefix(sql, "SELECT") || strings.HasPrefix(sql, "PRAGMA") || strings.HasPrefix(sql, "WITH") && !strings.Contains(sql, "INSERT") && !strings.Contains(sql, "UPDATE") && !strings.Contains(sql, "DELETE") {
		return
	}
	if table, insert, ok := rawTarget(sql); ok {
		bumpStatement(db, table, insert)
		return
	}
	untrackedWrite.Add(1)
}

// rawTarget names the one table a raw INSERT, UPDATE or DELETE writes, so it
// moves that table's versions alone; anything else (several statements, DDL)
// is not told apart and moves every table's.
func rawTarget(upper string) (table string, insert, ok bool) {
	if strings.Contains(strings.TrimSuffix(upper, ";"), ";") {
		return "", false, false
	}
	fields := strings.Fields(upper)
	var at int
	switch {
	case len(fields) >= 3 && fields[0] == "INSERT" && fields[1] == "INTO":
		at, insert = 2, !strings.Contains(upper, "ON CONFLICT") && !strings.Contains(upper, "ON DUPLICATE")
	case len(fields) >= 2 && fields[0] == "UPDATE":
		at = 1
	case len(fields) >= 3 && fields[0] == "DELETE" && fields[1] == "FROM":
		at = 2
	default:
		return "", false, false
	}
	if fields[at] == "ONLY" && len(fields) > at+1 {
		at++
	}
	name := fields[at]
	if i := strings.IndexByte(name, '('); i >= 0 {
		name = name[:i]
	}
	name = strings.Trim(name, "`\"")
	if i := strings.LastIndexByte(name, '.'); i >= 0 {
		name = strings.Trim(name[i+1:], "`\"")
	}
	if name == "" || !identPattern.MatchString(strings.ToLower(name)) {
		return "", false, false
	}
	return strings.ToLower(name), insert, true
}

var trackedConfigs sync.Map // *gorm.Config whose writes move the versions

// TrackVersions counts the writes of a database opened without Open (a test's,
// a host's), so caches may trust its versions.
func TrackVersions(root *gorm.DB) error {
	return useTableVersions(root)
}

func useTableVersions(root *gorm.DB) error {
	if _, done := trackedConfigs.Load(root.Config); done {
		return nil
	}
	cb := root.Callback()
	if err := cb.Create().After("gorm:create").Register("versions:create", bumpCreated); err != nil {
		return err
	}
	if err := cb.Update().After("gorm:update").Register("versions:update", bumpWritten); err != nil {
		return err
	}
	if err := cb.Delete().After("gorm:delete").Register("versions:delete", bumpWritten); err != nil {
		return err
	}
	if err := cb.Raw().After("gorm:raw").Register("versions:raw", bumpRaw); err != nil {
		return err
	}
	trackedConfigs.Store(root.Config, true)
	return nil
}
