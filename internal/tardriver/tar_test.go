package tardriver

import (
	"archive/tar"
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/bionicman/savetoa/internal/config"
	"golang.org/x/sys/unix"
)

type fakeRunner struct {
	version string
	paths   []string
	payload []byte
}

func (runner *fakeRunner) Version(context.Context) (string, error) {
	return runner.version, nil
}

func (runner *fakeRunner) Create(_ context.Context, _ string, paths []string, _ *FileMetadata) (io.ReadCloser, error) {
	runner.paths = append([]string(nil), paths...)
	return io.NopCloser(bytes.NewReader(runner.payload)), nil
}

func TestCaptureChecksSourcesAndReturnsTarStream(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "certificate.pem"), []byte("certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	runner := &fakeRunner{version: "1.35", payload: []byte("tar stream")}
	workRoot := t.TempDir()
	capture, err := NewCapturerWithRunner(runner).Capture(context.Background(), config.Target{
		Driver: "tar", Source: config.MariaDBSource{Paths: []string{root}},
	}, workRoot)
	if err != nil {
		t.Fatal(err)
	}
	defer capture.Close()
	data, err := io.ReadAll(capture.Reader())
	if err != nil || string(data) != "tar stream" {
		t.Fatalf("capture payload = %q, error = %v", data, err)
	}
	if capture.Report.Version != "1.35" || !reflect.DeepEqual(runner.paths, []string{root}) {
		t.Fatalf("capture = %#v, paths = %#v", capture, runner.paths)
	}
	if err := capture.Close(); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(workRoot)
	if err != nil || len(entries) != 0 {
		t.Fatalf("tar work file survived close: entries=%v error=%v", entries, err)
	}
}

func TestCheckRejectsUnsafeFilesystemEntries(t *testing.T) {
	tests := map[string]func(string) error{
		"configured symlink": func(root string) error {
			return os.Symlink(t.TempDir(), root)
		},
		"escaping symlink": func(root string) error {
			if err := os.Mkdir(root, 0o700); err != nil {
				return err
			}
			return os.Symlink("../../outside", filepath.Join(root, "escape"))
		},
		"special file": func(root string) error {
			if err := os.Mkdir(root, 0o700); err != nil {
				return err
			}
			return unix.Mkfifo(filepath.Join(root, "pipe"), 0o600)
		},
	}
	for name, prepare := range tests {
		t.Run(name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "source")
			if err := prepare(root); err != nil {
				t.Fatal(err)
			}
			_, err := NewCapturerWithRunner(&fakeRunner{version: "1.35"}).Check(context.Background(), config.Target{
				Driver: "tar", Source: config.MariaDBSource{Paths: []string{root}},
			})
			if err == nil || !strings.Contains(err.Error(), "tar source") {
				t.Fatalf("Check(unsafe source) error = %v", err)
			}
		})
	}
}

func TestCheckAcceptsRelativeSymlinkInsideSource(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "archive", "example"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "live", "example"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../archive/example/cert.pem", filepath.Join(root, "live", "example", "cert.pem")); err != nil {
		t.Fatal(err)
	}
	if _, err := NewCapturerWithRunner(&fakeRunner{version: "1.35"}).Check(context.Background(), config.Target{
		Driver: "tar", Source: config.MariaDBSource{Paths: []string{root}},
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCreateArgumentsAreFixedAndTerminateOptions(t *testing.T) {
	got := createArguments("/", []string{"/-leading", "/etc/acme"}, nil)
	want := []string{
		"--create", "--file=-", "--format=posix", "--numeric-owner", "--hard-dereference", "--directory=/", "--",
		"-leading", "etc/acme",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("createArguments() = %#v, want %#v", got, want)
	}
	got = createArguments("/snapshot", []string{"/var/lib/journal.log"}, &FileMetadata{UID: 12, GID: 34, Mode: 0o640})
	want = []string{
		"--create", "--file=-", "--format=posix", "--numeric-owner", "--hard-dereference", "--directory=/snapshot",
		"--owner=12", "--group=34", "--mode=0640", "--", "var/lib/journal.log",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("snapshot createArguments() = %#v, want %#v", got, want)
	}
}

func TestSnapshotSingleFileHashesArchivedBytesAndPreservesLogicalPath(t *testing.T) {
	runner := ProcessRunner{}
	if _, err := runner.Version(context.Background()); err != nil {
		t.Skipf("GNU tar is unavailable: %v", err)
	}
	sourceRoot := t.TempDir()
	sourcePath := filepath.Join(sourceRoot, "journal.log")
	if err := os.WriteFile(sourcePath, []byte("entry one\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	snapshot, err := NewCapturer().SnapshotSingleFile(context.Background(), config.Target{
		Driver: "tar", Source: config.MariaDBSource{Paths: []string{sourcePath}},
	}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer snapshot.Close()
	if snapshot.SHA256() != "f20645ab720020d8352ede551e85c5b3d09d99e205c85e299355a322edba8b4a" {
		t.Fatalf("snapshot digest=%q", snapshot.SHA256())
	}
	snapshotPath := filepath.Join(snapshot.root, strings.TrimPrefix(sourcePath, string(filepath.Separator)))
	info, err := os.Stat(snapshotPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("private snapshot mode=%v", info.Mode().Perm())
	}
	if err := os.WriteFile(sourcePath, []byte("new live bytes\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	capture, err := snapshot.Archive(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer capture.Close()
	reader := tar.NewReader(capture.Reader())
	header, err := reader.Next()
	if err != nil {
		t.Fatal(err)
	}
	if header.Name != strings.TrimPrefix(sourcePath, "/") {
		t.Fatalf("archive path=%q want=%q", header.Name, strings.TrimPrefix(sourcePath, "/"))
	}
	if header.Mode&0o777 != 0o640 {
		t.Fatalf("archive mode=%#o want=%#o", header.Mode&0o777, 0o640)
	}
	data, err := io.ReadAll(reader)
	if err != nil || string(data) != "entry one\n" {
		t.Fatalf("archived bytes=%q error=%v", data, err)
	}
}

func TestSnapshotStableFileRejectsConcurrentChange(t *testing.T) {
	root := t.TempDir()
	canonicalRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	sourcePath := filepath.Join(canonicalRoot, "journal.log")
	destinationPath := filepath.Join(root, "snapshot.log")
	if err := os.WriteFile(sourcePath, []byte("before"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, err = snapshotStableFile(context.Background(), sourcePath, destinationPath, func() {
		if writeErr := os.WriteFile(sourcePath, []byte("changed during copy"), 0o600); writeErr != nil {
			t.Fatal(writeErr)
		}
	})
	if err == nil || !strings.Contains(err.Error(), "changed during capture") {
		t.Fatalf("snapshotStableFile() error=%v", err)
	}
}

func TestSnapshotStableFileRejectsMissingAndSymlinkSources(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(root, "missing.log")
	if _, _, err := snapshotStableFile(context.Background(), missing, filepath.Join(root, "snapshot-missing"), nil); err == nil {
		t.Fatal("missing content-aware source was accepted")
	}
	realPath := filepath.Join(root, "real.log")
	if err := os.WriteFile(realPath, []byte("entry"), 0o600); err != nil {
		t.Fatal(err)
	}
	symlinkPath := filepath.Join(root, "link.log")
	if err := os.Symlink(realPath, symlinkPath); err != nil {
		t.Fatal(err)
	}
	if _, _, err := snapshotStableFile(context.Background(), symlinkPath, filepath.Join(root, "snapshot-link"), nil); err == nil {
		t.Fatal("symlinked content-aware source was accepted")
	}
}

func TestProcessRunnerProducesRestorableGNUtarStream(t *testing.T) {
	runner := ProcessRunner{}
	if _, err := runner.Version(context.Background()); err != nil {
		t.Skipf("GNU tar is unavailable: %v", err)
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "cert.pem"), []byte("certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("cert.pem", filepath.Join(root, "current.pem")); err != nil {
		t.Fatal(err)
	}
	stream, err := runner.Create(context.Background(), "/", []string{root}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	reader := tar.NewReader(stream)
	var regular, symlink bool
	for {
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		switch {
		case strings.HasSuffix(header.Name, "/cert.pem") && header.Typeflag == tar.TypeReg:
			regular = true
		case strings.HasSuffix(header.Name, "/current.pem") && header.Typeflag == tar.TypeSymlink && header.Linkname == "cert.pem":
			symlink = true
		}
	}
	if !regular || !symlink {
		t.Fatalf("GNU tar entries: regular=%t symlink=%t", regular, symlink)
	}

	missing := "/definitely-missing-savetoa-tar-source"
	failed, err := runner.Create(context.Background(), "/", []string{missing}, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.ReadAll(failed)
	_ = failed.Close()
	if err == nil || !strings.Contains(err.Error(), "GNU tar capture failed") || strings.Contains(err.Error(), missing) {
		t.Fatalf("GNU tar failure = %v", err)
	}
}
