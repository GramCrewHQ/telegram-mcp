package store

import (
	"path/filepath"
	"testing"
	"time"
)

// Whoever closes the index of a removed account deletes it next, and Windows
// keeps a file that is still open.
func TestCloseWaitsForAReader(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	rows, err := s.db.Query(`SELECT 1`)
	if err != nil {
		t.Fatal(err)
	}
	closed := make(chan error)
	go func() { closed <- s.Close() }()
	select {
	case <-closed:
		t.Fatal("closed with the file still open")
	case <-time.After(100 * time.Millisecond):
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-closed; err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal("again:", err)
	}
}
