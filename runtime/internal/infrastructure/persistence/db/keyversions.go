package db

import (
	"hash/maphash"
	"sync"
	"sync/atomic"

	"gorm.io/gorm"
)

// keySlots is how many versions a table's keys share. Two keys on one slot only cost each other a read of the database.
const keySlots = 4096

const keyedWrite = "versions:key"

type keyedTable struct {
	column string
	every  atomic.Uint64
	slots  [keySlots]atomic.Uint64
}

var (
	keyedTables sync.Map // table -> *keyedTable
	keySeed     = maphash.MakeSeed()
)

// WatchKeys makes KeyVersion follow the rows of table by their value of column. Like WatchTables, it comes before the
// database is opened.
func WatchKeys(table, column string) {
	keyedTables.LoadOrStore(table, &keyedTable{column: column})
	WatchTables(table)
}

// KeyVersion moves when a row of key may have changed, on this node or another one, and not when another key's did:
// one user's write does not empty what is remembered of all the others.
func KeyVersion(table, key string) uint64 {
	k := keysOf(table)
	if k == nil {
		return RowsVersion(table)
	}
	return untrackedWrite.Load() + k.every.Load() + k.slot(key).Load()
}

// WriteKey runs one write to the rows of key. A write to the table made any other way moves the versions of every key.
func WriteKey(conn *gorm.DB, table, key string, write func(*gorm.DB) error) error {
	defer keyChanged(table, key)
	return write(conn.Set(keyedWrite, true))
}

func keysOf(table string) *keyedTable {
	k, ok := keyedTables.Load(table)
	if !ok {
		return nil
	}
	return k.(*keyedTable)
}

func (k *keyedTable) slot(key string) *atomic.Uint64 {
	return &k.slots[maphash.String(keySeed, key)%keySlots]
}

func keyChanged(table, key string) {
	if k := keysOf(table); k != nil {
		k.slot(key).Add(1)
	}
}

func everyKeyChanged(table string) {
	if k := keysOf(table); k != nil {
		k.every.Add(1)
	}
}

func isKeyedWrite(db *gorm.DB) bool {
	_, ok := db.Get(keyedWrite)
	return ok
}
