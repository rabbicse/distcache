package storage

import (
	"fmt"
	"reflect"
	"sort"
	"testing"
)

// dump lists every entry of every database with the fields a rollback must
// restore, plus the accounting counters.
func dump(ks *Keyspace) []string {
	var out []string
	for i := 0; i < ks.NumShards(); i++ {
		for d := 0; d < ks.NumDB; d++ {
			ks.ForEachInShard(i, d, func(k string, e *Entry) bool {
				out = append(out, fmt.Sprintf("%d/%s=%v exp=%d lru=%d lfu=%d mem=%d", d, k, e.Value, e.ExpireAt, e.LRU(), e.LFUValue(), e.Mem))
				return true
			})
		}
	}
	sort.Strings(out)
	for d := 0; d < ks.NumDB; d++ {
		out = append(out, fmt.Sprintf("db%d size=%d expires=%d", d, ks.DBSize(d), ks.expires[d].Load()))
	}
	out = append(out, fmt.Sprintf("used=%d", ks.UsedMemory()))
	return out
}

func undoFixture() *Keyspace {
	ks := New(8, 4)
	for d := 0; d < 3; d++ {
		db := &DB{KS: ks, Idx: d, Write: true}
		for i := 0; i < 20; i++ {
			e := ks.NewEntry([]byte(fmt.Sprintf("v%d", i)))
			if i%4 == 0 {
				e.ExpireAt = 4_000_000_000_000 + int64(i)
			}
			e.SetLRU(uint32(100 + i))
			e.SetLFU(uint32(7 + i))
			db.Set(fmt.Sprintf("k%d", i), e)
		}
	}
	return ks
}

// write mimics a write command: preserve first, then mutate.
func write(ks *Keyspace, d int, key string, fn func(db *DB)) {
	db := &DB{KS: ks, Idx: d, Write: true}
	db.Preserve(key)
	fn(db)
}

func TestUndoRollbackRestoresEverything(t *testing.T) {
	ks := undoFixture()
	before := dump(ks)
	ks.LockAll(true)
	if err := ks.BeginUndo(); err != nil {
		t.Fatal(err)
	}
	write(ks, 0, "k1", func(db *DB) { db.Set("k1", ks.NewEntry([]byte("changed"))) }) // overwrite, TTL gone
	write(ks, 0, "k4", func(db *DB) { db.Delete("k4") })                              // a volatile key
	write(ks, 0, "new", func(db *DB) { db.Add("new", []byte("x")) })                  // created
	write(ks, 1, "k2", func(db *DB) { e := db.Lookup("k2"); db.SetExpire("k2", e, 5_000_000_000_000) })
	write(ks, 2, "new2", func(db *DB) { db.Add("new2", []byte("y")) })
	write(ks, 2, "new2", func(db *DB) { db.Delete("new2") }) // created then deleted
	ks.FlushDB(1)
	if reflect.DeepEqual(dump(ks), before) {
		t.Fatal("the writes changed nothing; the test is vacuous")
	}
	ks.EndUndo(true)
	ks.UnlockAll(true)
	if got := dump(ks); !reflect.DeepEqual(got, before) {
		t.Fatalf("after rollback:\n%v\nwant:\n%v", got, before)
	}
}

func TestUndoRollbackAcrossSwapDB(t *testing.T) {
	ks := undoFixture()
	before := dump(ks)
	ks.LockAll(true)
	if err := ks.BeginUndo(); err != nil {
		t.Fatal(err)
	}
	write(ks, 0, "k1", func(db *DB) { db.Delete("k1") })
	ks.SwapDB(0, 1)
	// db 0 now holds the old db 1: change it, and the old db 0 (now 1).
	write(ks, 0, "k2", func(db *DB) { db.Delete("k2") })
	write(ks, 1, "late", func(db *DB) { db.Add("late", []byte("z")) })
	ks.SwapDB(1, 2)
	write(ks, 1, "k3", func(db *DB) { db.Delete("k3") })
	ks.EndUndo(true)
	ks.UnlockAll(true)
	if got := dump(ks); !reflect.DeepEqual(got, before) {
		t.Fatalf("after rollback:\n%v\nwant:\n%v", got, before)
	}
}

func TestUndoCommitKeepsChanges(t *testing.T) {
	ks := undoFixture()
	ks.LockAll(true)
	if err := ks.BeginUndo(); err != nil {
		t.Fatal(err)
	}
	write(ks, 0, "k1", func(db *DB) { db.Delete("k1") })
	ks.EndUndo(false)
	ks.UnlockAll(true)
	db := &DB{KS: ks, Idx: 0}
	if db.Exists("k1") {
		t.Fatal("a committed undo brought the deleted key back")
	}
	if ks.SnapshotActive() {
		t.Fatal("the keyspace still records after EndUndo")
	}
}

func TestUndoRefusedWhileSnapshotActive(t *testing.T) {
	ks := undoFixture()
	ks.BeginSnapshot(nil)
	defer ks.EndSnapshot()
	ks.LockAll(true)
	defer ks.UnlockAll(true)
	if err := ks.BeginUndo(); err == nil {
		t.Fatal("BeginUndo succeeded during a snapshot")
	}
}

// The cost of an undo log is what the writes touch, not the dataset.
func TestUndoRecordsOnlyTouchedKeys(t *testing.T) {
	ks := undoFixture()
	ks.LockAll(true)
	defer ks.UnlockAll(true)
	if err := ks.BeginUndo(); err != nil {
		t.Fatal(err)
	}
	write(ks, 0, "k1", func(db *DB) { db.Delete("k1") })
	n := 0
	for _, sh := range ks.shards {
		for _, m := range sh.overlay {
			n += len(m)
		}
	}
	if n != 1 {
		t.Fatalf("undo log holds %d keys after one write, want 1", n)
	}
	ks.EndUndo(true)
}
