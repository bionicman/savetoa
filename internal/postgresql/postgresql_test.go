package postgresql

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/bionicman/savetoa/internal/config"
)

func writeTestTar(t *testing.T, path string, entries map[string]string) {
	t.Helper()
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	writer := tar.NewWriter(file)
	for name, value := range entries {
		if strings.HasSuffix(name, "/") {
			if err := writer.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeDir, Mode: 0o700}); err != nil {
				t.Fatal(err)
			}
			continue
		}
		data := []byte(value)
		if err := writer.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o600, Size: int64(len(data))}); err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

type fakeRunner struct {
	standby    bool
	probeErr   error
	captureErr error
	verifyErr  error
	verified   bool
}

func (runner *fakeRunner) Version(context.Context, string) (string, error) { return "18.1", nil }
func (runner *fakeRunner) Probe(context.Context, config.Target) (string, bool, error) {
	return "18.1", runner.standby, runner.probeErr
}
func (runner *fakeRunner) Capture(_ context.Context, target config.Target, directory string) error {
	if target.Driver == "postgresql-base" {
		if err := os.WriteFile(filepath.Join(directory, "base.tar"), []byte("base"), 0o600); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(directory, "pg_wal.tar"), []byte("wal"), 0o600); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(directory, "backup_manifest"), []byte("manifest"), 0o600); err != nil {
			return err
		}
	} else {
		if err := os.WriteFile(filepath.Join(directory, "database.dump"), []byte("dump"), 0o600); err != nil {
			return err
		}
	}
	return runner.captureErr
}
func (runner *fakeRunner) Verify(context.Context, config.Target, string) error {
	runner.verified = true
	return runner.verifyErr
}

func testTarget(t *testing.T, driver string) config.Target {
	t.Helper()
	passfile := filepath.Join(t.TempDir(), "pgpass")
	if err := os.WriteFile(passfile, []byte("localhost:5432:*:backup:secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return config.Target{Driver: driver, Credentials: config.FileReference{File: passfile}, Source: config.MariaDBSource{Host: "localhost", Port: 5432, Username: "backup", Database: "example"}}
}

func TestCaptureModes(t *testing.T) {
	for _, driver := range []string{"postgresql-base", "postgresql-dump"} {
		t.Run(driver, func(t *testing.T) {
			target := testTarget(t, driver)
			if driver == "postgresql-base" {
				target.Source.Database = ""
				required := true
				target.Source.RequireStandby = &required
			}
			runner := &fakeRunner{standby: true}
			capture, err := NewCapturerWithRunner(runner).Capture(context.Background(), target, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if !runner.verified || capture.Report.ToolVersion != "18.1" {
				t.Fatalf("capture report=%+v verified=%v", capture.Report, runner.verified)
			}
			path := capture.Path()
			if err := capture.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("work directory remains: %v", err)
			}
		})
	}
}

func TestBaseRejectsPrimaryAndDoesNotStartCapture(t *testing.T) {
	target := testTarget(t, "postgresql-base")
	target.Source.Database = ""
	required := true
	target.Source.RequireStandby = &required
	runner := &fakeRunner{}
	_, err := NewCapturerWithRunner(runner).Capture(context.Background(), target, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "not a standby") || runner.verified {
		t.Fatalf("unexpected result: %v", err)
	}
}

func TestCaptureFailureCleansPartialOutputAndRedactsNativeError(t *testing.T) {
	target := testTarget(t, "postgresql-dump")
	work := t.TempDir()
	runner := &fakeRunner{captureErr: errors.New("secret-from-native-stderr")}
	_, err := NewCapturerWithRunner(runner).Capture(context.Background(), target, work)
	if err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("native error leaked: %v", err)
	}
	entries, err := os.ReadDir(work)
	if err != nil || len(entries) != 0 {
		t.Fatalf("partial work remains: %v %v", entries, err)
	}
}

func TestPassfileRequiresMode0600AndNoSymlink(t *testing.T) {
	target := testTarget(t, "postgresql-dump")
	if err := os.Chmod(target.Credentials.File, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := NewCapturerWithRunner(&fakeRunner{}).Check(context.Background(), target); err == nil {
		t.Fatal("loose passfile accepted")
	}
	if err := os.Chmod(target.Credentials.File, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(target.Credentials.File, link); err != nil {
		t.Fatal(err)
	}
	target.Credentials.File = link
	if _, err := NewCapturerWithRunner(&fakeRunner{}).Check(context.Background(), target); err == nil {
		t.Fatal("symlink passfile accepted")
	}
}

func TestConnectionEnvironmentContainsPathNotPassword(t *testing.T) {
	target := testTarget(t, "postgresql-dump")
	got := strings.Join(connectionEnvironment(target, target.Source.Database), "\n")
	if strings.Contains(got, "secret") || !strings.Contains(got, "PGPASSFILE="+target.Credentials.File) {
		t.Fatalf("unsafe environment: %q", got)
	}
}

func TestNativeCommandsAreFixedAndSecretFree(t *testing.T) {
	for _, driver := range []string{"postgresql-base", "postgresql-dump"} {
		t.Run(driver, func(t *testing.T) {
			target := testTarget(t, driver)
			if driver == "postgresql-base" {
				target.Source.Database = ""
			}
			capture := captureCommand(context.Background(), target, "/private/work")
			verification := verificationCommand(context.Background(), target, "/private/work", "/private/backup_manifest", 18)
			joined := strings.Join(append(append([]string{}, capture.Args...), verification.Args...), " ")
			if strings.Contains(joined, "secret") || strings.Contains(joined, target.Credentials.File) {
				t.Fatalf("credentials in command: %q", joined)
			}
			if driver == "postgresql-base" {
				if capture.Path != "/usr/bin/pg_basebackup" || verification.Path != "/usr/lib/postgresql/18/bin/pg_verifybackup" || !slices.Contains(capture.Args, "--wal-method=stream") || !slices.Contains(verification.Args, "--no-parse-wal") || !slices.Contains(verification.Args, "--manifest-path=/private/backup_manifest") || slices.Contains(verification.Args, "--format=tar") {
					t.Fatalf("wrong base commands: %q %q", capture.Args, verification.Args)
				}
			} else if capture.Path != "/usr/bin/pg_dump" || verification.Path != "/usr/bin/pg_restore" || !slices.Contains(capture.Args, "--format=custom") || !slices.Contains(verification.Args, "--file=/dev/null") {
				t.Fatalf("wrong dump commands: %q %q", capture.Args, verification.Args)
			}
		})
	}
}

func TestPrepareBaseVerificationTreeWithTablespace(t *testing.T) {
	parent := t.TempDir()
	backup := filepath.Join(parent, ".postgresql-capture")
	if err := os.Mkdir(backup, 0o700); err != nil {
		t.Fatal(err)
	}
	writeTestTar(t, filepath.Join(backup, "base.tar"), map[string]string{
		"tablespace_map": "16384 /external/tablespace\n",
		"PG_VERSION":     "18\n",
		"pg_tblspc/":     "",
	})
	writeTestTar(t, filepath.Join(backup, "16384.tar"), map[string]string{
		"PG_18_TEST/5/42": "tablespace relation",
	})
	if err := os.WriteFile(filepath.Join(backup, "pg_wal.tar"), []byte("wal"), 0o600); err != nil {
		t.Fatal(err)
	}
	verification, work, err := prepareBaseVerificationTree(context.Background(), backup)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(work) })
	link, err := os.Readlink(filepath.Join(verification, "pg_tblspc", "16384"))
	if err != nil || link != filepath.Join("..", "..", "tablespaces", "16384") {
		t.Fatalf("tablespace link = %q, error = %v", link, err)
	}
	data, err := os.ReadFile(filepath.Join(verification, "pg_tblspc", "16384", "PG_18_TEST", "5", "42"))
	if err != nil || !bytes.Equal(data, []byte("tablespace relation")) {
		t.Fatalf("tablespace data = %q, error = %v", data, err)
	}
	if filepath.Dir(work) != parent || filepath.Dir(verification) != work {
		t.Fatalf("verification tree escaped work parent: work=%q data=%q", work, verification)
	}
}

func TestPrepareBaseVerificationTreeRejectsTablespaceArchiveMismatchAndCleans(t *testing.T) {
	for _, test := range []struct {
		name       string
		mapContent string
		archiveOID string
	}{
		{name: "missing", mapContent: "16384 /external/tablespace\n"},
		{name: "unexpected", archiveOID: "16384"},
		{name: "duplicate map OID", mapContent: "16384 /one\n16384 /two\n", archiveOID: "16384"},
	} {
		t.Run(test.name, func(t *testing.T) {
			parent := t.TempDir()
			backup := filepath.Join(parent, ".postgresql-capture")
			if err := os.Mkdir(backup, 0o700); err != nil {
				t.Fatal(err)
			}
			entries := map[string]string{"PG_VERSION": "18\n"}
			if test.mapContent != "" {
				entries["tablespace_map"] = test.mapContent
				entries["pg_tblspc/"] = ""
			}
			writeTestTar(t, filepath.Join(backup, "base.tar"), entries)
			if test.archiveOID != "" {
				writeTestTar(t, filepath.Join(backup, test.archiveOID+".tar"), map[string]string{"file": "data"})
			}
			if _, _, err := prepareBaseVerificationTree(context.Background(), backup); err == nil {
				t.Fatal("tablespace archive mismatch was accepted")
			}
			matches, err := filepath.Glob(filepath.Join(parent, ".postgresql-verify-*"))
			if err != nil || len(matches) != 0 {
				t.Fatalf("verification work remains: %v, error = %v", matches, err)
			}
		})
	}
}

func TestValidateTablespaceArchivesRejectsUnknownTar(t *testing.T) {
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, "unexpected.tar"), []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := validateTablespaceArchives(directory, nil); err == nil {
		t.Fatal("unknown PostgreSQL tar artifact was accepted")
	}
}
