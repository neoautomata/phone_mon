//go:build unix

package storage

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestOpenSQLiteRejectsNonRegularFiles(t *testing.T) {
	t.Run("directory at db path", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "phonemon.db")
		if err := os.Mkdir(dbPath, 0o700); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		store, err := OpenSQLite(dbPath)
		if err == nil {
			if cerr := store.Close(); cerr != nil {
				t.Errorf("close: %v", cerr)
			}
			t.Fatalf("expected OpenSQLite to reject directory path")
		}
	})

	for _, suffix := range []string{"", "-wal", "-shm"} {
		t.Run("fifo"+suffix, func(t *testing.T) {
			dir := t.TempDir()
			dbPath := filepath.Join(dir, "phonemon.db")
			fifoPath := dbPath + suffix
			if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
				t.Fatalf("mkfifo %s: %v", fifoPath, err)
			}
			store, err := OpenSQLite(dbPath)
			if err == nil {
				if cerr := store.Close(); cerr != nil {
					t.Errorf("close: %v", cerr)
				}
				t.Fatalf("expected OpenSQLite to reject FIFO at %s", fifoPath)
			}
		})
	}
}
