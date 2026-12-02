// Package capturestate persists the last fully delivered content-aware capture.
package capturestate

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	SchemaVersion = 1
	maxStateSize  = 64 << 10
)

var (
	targetPattern   = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)
	backupIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,127}$`)
	digestPattern   = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

type State struct {
	SchemaVersion       int       `json:"schema_version"`
	SourceSHA256        string    `json:"source_sha256"`
	ConfigurationSHA256 string    `json:"configuration_sha256"`
	BackupID            string    `json:"backup_id"`
	LastCheckedAt       time.Time `json:"last_checked_at"`
	LastBackupAt        time.Time `json:"last_backup_at"`
}

type Store struct {
	root *os.Root
}

func New(rootPath string) (*Store, error) {
	if rootPath == "" || !filepath.IsAbs(rootPath) || filepath.Clean(rootPath) != rootPath || rootPath == string(filepath.Separator) {
		return nil, errors.New("capture state directory must be a clean absolute path other than root")
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return nil, fmt.Errorf("open capture state directory: %w", err)
	}
	return &Store{root: root}, nil
}

func (store *Store) Close() error {
	if store == nil || store.root == nil {
		return nil
	}
	return store.root.Close()
}

func (store *Store) Load(target string) (*State, error) {
	filename, err := stateFilename(target)
	if err != nil {
		return nil, err
	}
	file, err := store.root.Open(filename)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open capture state: %w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxStateSize {
		return nil, errors.New("capture state must be a non-empty bounded regular file")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxStateSize+1))
	if err != nil || len(data) > maxStateSize {
		return nil, errors.New("read capture state")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var state State
	if err := decoder.Decode(&state); err != nil {
		return nil, errors.New("decode capture state")
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, errors.New("capture state must contain one JSON value")
	}
	if err := state.Validate(); err != nil {
		return nil, err
	}
	return &state, nil
}

func (store *Store) Save(target string, state State) error {
	filename, err := stateFilename(target)
	if err != nil {
		return err
	}
	if err := state.Validate(); err != nil {
		return err
	}
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return errors.New("encode capture state")
	}
	data = append(data, '\n')
	temporary, file, err := store.createTemporary(target)
	if err != nil {
		return err
	}
	remove := true
	defer func() {
		_ = file.Close()
		if remove {
			_ = store.root.Remove(temporary)
		}
	}()
	if _, err := file.Write(data); err != nil {
		return errors.New("write capture state")
	}
	if err := file.Sync(); err != nil {
		return errors.New("persist capture state")
	}
	if err := file.Close(); err != nil {
		return errors.New("close capture state")
	}
	if err := store.root.Rename(temporary, filename); err != nil {
		return fmt.Errorf("publish capture state: %w", err)
	}
	remove = false
	directory, err := store.root.Open(".")
	if err != nil {
		return errors.New("open capture state directory for sync")
	}
	defer directory.Close()
	if err := directory.Sync(); err != nil {
		return errors.New("persist capture state publication")
	}
	return nil
}

func (state State) Validate() error {
	if state.SchemaVersion != SchemaVersion {
		return fmt.Errorf("capture state schema_version must be %d", SchemaVersion)
	}
	if !digestPattern.MatchString(state.SourceSHA256) || !digestPattern.MatchString(state.ConfigurationSHA256) {
		return errors.New("capture state digests must be lowercase SHA-256 values")
	}
	if !backupIDPattern.MatchString(state.BackupID) {
		return errors.New("capture state backup_id is invalid")
	}
	if state.LastCheckedAt.IsZero() || state.LastBackupAt.IsZero() || state.LastCheckedAt.Before(state.LastBackupAt) {
		return errors.New("capture state timestamps are invalid")
	}
	return nil
}

func (store *Store) createTemporary(target string) (string, *os.File, error) {
	for attempt := 0; attempt < 8; attempt++ {
		var random [8]byte
		if _, err := rand.Read(random[:]); err != nil {
			return "", nil, errors.New("generate capture state temporary name")
		}
		name := "." + target + "." + hex.EncodeToString(random[:]) + ".tmp"
		file, err := store.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			return name, file, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return "", nil, fmt.Errorf("create capture state temporary file: %w", err)
		}
	}
	return "", nil, errors.New("create unique capture state temporary file")
}

func stateFilename(target string) (string, error) {
	if !targetPattern.MatchString(target) || strings.ContainsAny(target, `/\\`) {
		return "", errors.New("capture state target is invalid")
	}
	return target + ".json", nil
}
