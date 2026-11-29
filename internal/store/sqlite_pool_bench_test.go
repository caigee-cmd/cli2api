package store

import (
	"database/sql"
	"math/rand"
	"path/filepath"
	"testing"
)

func benchRead(b *testing.B, dsnSuffix string, maxConns int) {
	dsn := filepath.Join(b.TempDir(), "bench.db") + dsnSuffix
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		b.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(maxConns)
	db.SetMaxIdleConns(maxConns)
	if _, err := db.Exec("CREATE TABLE kv(id INTEGER PRIMARY KEY, v TEXT)"); err != nil {
		b.Fatal(err)
	}
	for i := 0; i < 2000; i++ {
		if _, err := db.Exec("INSERT INTO kv(id, v) VALUES(?, ?)", i, "value"); err != nil {
			b.Fatal(err)
		}
	}
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		r := rand.New(rand.NewSource(7))
		for pb.Next() {
			var v string
			if err := db.QueryRow("SELECT v FROM kv WHERE id = ?", r.Intn(2000)).Scan(&v); err != nil {
				b.Error(err)
				return
			}
		}
	})
}

func BenchmarkSQLiteReadLegacy(b *testing.B) {
	benchRead(b, "?_foreign_keys=on", 1)
}

func BenchmarkSQLiteReadWALPool(b *testing.B) {
	benchRead(b, "?_foreign_keys=on&_journal_mode=WAL&_synchronous=NORMAL&_busy_timeout=5000&_txlock=immediate", 4)
}

func benchWrite(b *testing.B, dsnSuffix string) {
	dsn := filepath.Join(b.TempDir(), "bench.db") + dsnSuffix
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		b.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("CREATE TABLE w(id INTEGER PRIMARY KEY AUTOINCREMENT, v TEXT)"); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := db.Exec("INSERT INTO w(v) VALUES('x')"); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkSQLiteWriteLegacy(b *testing.B) {
	benchWrite(b, "?_foreign_keys=on")
}

func BenchmarkSQLiteWriteWALNext(b *testing.B) {
	benchWrite(b, "?_foreign_keys=on&_journal_mode=WAL&_synchronous=NORMAL&_busy_timeout=5000&_txlock=immediate")
}
