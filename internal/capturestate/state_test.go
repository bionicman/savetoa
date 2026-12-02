package capturestate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStoreRoundTripAndAtomicReplacement(t *testing.T) {
	root := t.TempDir()
	store, err := New(root)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	first := validState()
	if err := store.Save("journal", first); err != nil {
		t.Fatal(err)
	}
	first.LastCheckedAt = first.LastCheckedAt.Add(time.Minute)
	if err := store.Save("journal", first); err != nil {
		t.Fatal(err)
	}
	loaded, err := store.Load("journal")
	if err != nil || loaded == nil || !loaded.LastCheckedAt.Equal(first.LastCheckedAt) {
		t.Fatalf("Load()=%#v error=%v", loaded, err)
	}
	info, err := os.Lstat(filepath.Join(root, "journal.json"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("state mode=%v error=%v", info.Mode().Perm(), err)
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 1 {
		t.Fatalf("state entries=%v error=%v", entries, err)
	}
}

func TestStoreMissingAndInvalidState(t *testing.T) {
	root := t.TempDir()
	store, err := New(root)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if state, err := store.Load("journal"); err != nil || state != nil {
		t.Fatalf("missing state=%#v error=%v", state, err)
	}
	if err := os.WriteFile(filepath.Join(root, "journal.json"), []byte(`{"schema_version":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load("journal"); err == nil {
		t.Fatal("invalid state was accepted")
	}
}

func validState() State {
	backup := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	return State{
		SchemaVersion: SchemaVersion, SourceSHA256: strings.Repeat("0", 64), ConfigurationSHA256: strings.Repeat("1", 64),
		BackupID: "20261202t120000z-abcdef", LastBackupAt: backup, LastCheckedAt: backup.Add(time.Second),
	}
}
