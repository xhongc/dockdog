package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestVolumeBackupArchiveAndDownload(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DOCKDOG_DATA_DIR", dir)
	t.Setenv("DOCKDOG_PASSWORD", "secret")
	t.Setenv("DOCKDOG_BACKUP_KEY", "")
	var archive bytes.Buffer
	gz := gzip.NewWriter(&archive)
	tw := tar.NewWriter(gz)
	data := []byte("saved data")
	if err := tw.WriteHeader(&tar.Header{Name: "data.txt", Mode: 0600, Size: int64(len(data))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	fixture := filepath.Join(dir, "fixture.tar.gz")
	if err := os.WriteFile(fixture, archive.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nif [ \"$1\" = volume ] && [ \"$2\" = inspect ]; then exit 0; fi\nif [ \"$1\" = run ]; then /bin/cat \"$DOCKDOG_TEST_ARCHIVE\"; exit 0; fi\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("DOCKDOG_TEST_ARCHIVE", fixture)
	if _, err := backupVolume("bad,name"); err == nil {
		t.Fatal("mount option injection accepted")
	}
	item, err := backupVolume("test_volume")
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(archive.Bytes())
	if item.Size != int64(archive.Len()) || item.SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("wrong backup metadata: %#v", item)
	}
	items, err := listVolumeBackups()
	if err != nil || len(items) != 1 || items[0].ID != item.ID {
		t.Fatalf("wrong backup records: %#v %v", items, err)
	}
	token := createSession()
	defer revokeSession(token)
	req := httptest.NewRequest(http.MethodGet, "/api/backups/"+item.ID+"/download", nil)
	req.AddCookie(&http.Cookie{Name: "dockdog_session", Value: token})
	response := httptest.NewRecorder()
	api(response, req)
	if response.Code != http.StatusOK || !bytes.Equal(response.Body.Bytes(), archive.Bytes()) {
		t.Fatalf("backup download failed: %d", response.Code)
	}
	if err := os.WriteFile(fixture, archive.Bytes()[:archive.Len()-8], 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := backupVolume("test_volume"); err == nil || !strings.Contains(err.Error(), "校验失败") {
		t.Fatalf("truncated archive accepted: %v", err)
	}
	items, err = listVolumeBackups()
	if err != nil || len(items) != 1 {
		t.Fatalf("failed backup was recorded: %#v %v", items, err)
	}
}

func TestBackupRestoreRejectsUnsafeTarPaths(t *testing.T) {
	for _, test := range []struct {
		name    string
		entries []*tar.Header
	}{
		{name: "parent traversal", entries: []*tar.Header{{Name: "../escape", Typeflag: tar.TypeReg, Mode: 0600, Size: 0}}},
		{name: "absolute path", entries: []*tar.Header{{Name: "/etc/passwd", Typeflag: tar.TypeReg, Mode: 0600, Size: 0}}},
		{name: "symlink escape", entries: []*tar.Header{{Name: "link", Typeflag: tar.TypeSymlink, Linkname: "../../outside", Mode: 0777}}},
		{name: "write through symlink", entries: []*tar.Header{{Name: "link", Typeflag: tar.TypeSymlink, Linkname: "safe", Mode: 0777}, {Name: "link/file", Typeflag: tar.TypeReg, Mode: 0600, Size: 0}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			var archive bytes.Buffer
			gz := gzip.NewWriter(&archive)
			tarWriter := tar.NewWriter(gz)
			for _, header := range test.entries {
				if err := tarWriter.WriteHeader(header); err != nil {
					t.Fatal(err)
				}
			}
			if err := tarWriter.Close(); err != nil {
				t.Fatal(err)
			}
			if err := gz.Close(); err != nil {
				t.Fatal(err)
			}
			archivePath := filepath.Join(t.TempDir(), "unsafe.tar.gz")
			if err := os.WriteFile(archivePath, archive.Bytes(), 0600); err != nil {
				t.Fatal(err)
			}
			if err := validateBackupArchiveForRestore(archivePath); err == nil {
				t.Fatal("unsafe archive path was accepted")
			}
		})
	}
}

func TestRealVolumeBackup(t *testing.T) {
	if os.Getenv("DOCKDOG_REAL_BACKUP_TEST") != "1" {
		t.Skip("set DOCKDOG_REAL_BACKUP_TEST=1 to use Docker")
	}
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	t.Setenv("DOCKDOG_BACKUP_KEY", "")
	name := fmt.Sprintf("dockdog_backup_test_%d", os.Getpid())
	if out, err := exec.Command("docker", "volume", "create", name).CombinedOutput(); err != nil {
		t.Fatalf("create test volume: %v: %s", err, out)
	}
	defer exec.Command("docker", "volume", "rm", name).Run()
	if out, err := exec.Command("docker", "run", "--rm", "--network", "none", "--mount", "type=volume,source="+name+",target=/source", "busybox:1.36", "sh", "-c", "printf backup-test > /source/payload.txt").CombinedOutput(); err != nil {
		t.Fatalf("write test volume: %v: %s", err, out)
	}
	item, err := backupVolume(name)
	if err != nil {
		t.Fatal(err)
	}
	archivePath := backupArchivePath(item)
	size, checksum, err := verifyBackupArchive(archivePath)
	if err != nil || size != item.Size || checksum != item.SHA256 {
		t.Fatalf("backup verification: %d %s %v", size, checksum, err)
	}
	file, err := os.Open(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	gz, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	found := false
	for {
		header, err := tr.Next()
		if err != nil {
			break
		}
		if strings.TrimPrefix(header.Name, "./") == "payload.txt" {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("backup did not contain test payload")
	}
}

func TestDirectoryBackupRejectsTraversalAndArchivesFiles(t *testing.T) {
	data := t.TempDir()
	t.Setenv("DOCKDOG_DATA_DIR", filepath.Join(data, "state"))
	t.Setenv("DOCKDOG_BACKUP_KEY", "")
	root := filepath.Join(data, "source")
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "hello.txt"), []byte("directory backup"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("hello.txt", filepath.Join(root, "shortcut")); err != nil {
		t.Fatal(err)
	}
	if _, err := backupDirectory("relative/path"); err == nil {
		t.Fatal("relative path accepted")
	}
	linkedRoot := filepath.Join(data, "linked-source")
	if err := os.Symlink(root, linkedRoot); err != nil {
		t.Fatal(err)
	}
	if err := validateScheduledTargets(scheduledTask{Type: "directory-backup", Targets: []string{linkedRoot}}); err == nil {
		t.Fatal("symlinked source accepted by task validation")
	}
	item, err := backupDirectory(root)
	if err != nil {
		t.Fatal(err)
	}
	if item.Kind != "directory" || item.Volume != root {
		t.Fatalf("unexpected directory backup: %#v", item)
	}
	if _, _, err := verifyBackupArchive(filepath.Join(backupsDir(), item.ID+".tar.gz")); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(filepath.Join(backupsDir(), item.ID+".tar.gz"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	gz, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	defer gz.Close()
	archive := tar.NewReader(gz)
	found := false
	for {
		header, err := archive.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if header.Name == "shortcut" {
			if header.Typeflag != tar.TypeSymlink || header.Linkname != "hello.txt" {
				t.Fatalf("broken link header: %#v", header)
			}
			found = true
		}
	}
	if !found {
		t.Fatal("link omitted from archive")
	}
	if err := validateBackupDirectory(data); err == nil {
		t.Fatal("source containing backup output accepted")
	}
}

func TestBackupCipherAuthenticatesStreamedArchive(t *testing.T) {
	plain := bytes.Repeat([]byte("archive-data-"), backupCipherChunkSize*3/13+17)
	var encrypted bytes.Buffer
	key := sha256.Sum256([]byte("test backup key"))
	if err := encryptBackupArchive(bytes.NewReader(plain), &encrypted, key[:]); err != nil {
		t.Fatal(err)
	}
	var restored bytes.Buffer
	if err := decryptBackupArchive(bytes.NewReader(encrypted.Bytes()), &restored, key[:]); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(plain, restored.Bytes()) {
		t.Fatal("decrypted backup did not match the source")
	}
	corrupt := append([]byte(nil), encrypted.Bytes()...)
	corrupt[len(corrupt)-1] ^= 1
	if err := decryptBackupArchive(bytes.NewReader(corrupt), io.Discard, key[:]); err == nil {
		t.Fatal("modified encrypted backup was accepted")
	}
	truncated := encrypted.Bytes()[:encrypted.Len()-4]
	if err := decryptBackupArchive(bytes.NewReader(truncated), io.Discard, key[:]); err == nil {
		t.Fatal("truncated encrypted backup was accepted")
	}
}

func TestEncryptedBackupStorageAndRestoreRequiresKey(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	t.Setenv("DOCKDOG_BACKUP_KEY", "long stable backup key")
	if err := os.MkdirAll(backupsDir(), 0700); err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	gz := gzip.NewWriter(&archive)
	tw := tar.NewWriter(gz)
	data := []byte("secret backup data")
	if err := tw.WriteHeader(&tar.Header{Name: "data.txt", Typeflag: tar.TypeReg, Mode: 0600, Size: int64(len(data))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	plainPath := filepath.Join(backupsDir(), ".plain.tar.gz")
	if err := os.WriteFile(plainPath, archive.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(plainPath)
	size, checksum, err := verifyBackupArchive(plainPath)
	if err != nil {
		t.Fatal(err)
	}
	item, err := storeBackupArchive(plainPath, volumeBackup{ID: "encrypted-test", Kind: "directory", Volume: "/data", Size: size, SHA256: checksum, CreatedAt: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	if !item.Encrypted || filepath.Ext(backupArchivePath(item)) != ".enc" {
		t.Fatalf("backup was not encrypted: %#v", item)
	}
	decrypted, cleanup, err := openVerifiedBackup(item)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if _, actual, err := verifyBackupArchive(decrypted); err != nil || actual != checksum {
		t.Fatalf("encrypted backup did not round trip: %s %v", actual, err)
	}
	t.Setenv("DOCKDOG_BACKUP_KEY", "")
	if _, _, err := openVerifiedBackup(item); err == nil || !strings.Contains(err.Error(), "DOCKDOG_BACKUP_KEY") {
		t.Fatalf("restore without key returned %v", err)
	}
}

func TestLegacyBackupTableMigration(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DOCKDOG_DATA_DIR", dir)
	legacy, err := sql.Open("sqlite", filepath.Join(dir, "dockdog.db"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = legacy.Exec(`CREATE TABLE volume_backups (id TEXT PRIMARY KEY, volume TEXT NOT NULL, size INTEGER NOT NULL, sha256 TEXT NOT NULL, created_at INTEGER NOT NULL); INSERT INTO volume_backups VALUES ('old', 'data', 123, 'abc', 1)`)
	if err != nil {
		t.Fatal(err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}
	items, err := listVolumeBackups()
	if err != nil || len(items) != 1 || items[0].Kind != "volume" || items[0].Volume != "data" {
		t.Fatalf("legacy backup migration failed: %#v, %v", items, err)
	}
}

func writeBackupFixture(t *testing.T, item volumeBackup) {
	t.Helper()
	if err := os.MkdirAll(backupsDir(), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(backupsDir(), item.ID+".tar.gz"), []byte(item.ID), 0600); err != nil {
		t.Fatal(err)
	}
	if err := insertVolumeBackup(item); err != nil {
		t.Fatal(err)
	}
}

func TestPruneBackupsKeepsNewestPerKindAndTarget(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	created := time.Now().UTC()
	for i := 1; i <= 4; i++ {
		writeBackupFixture(t, volumeBackup{ID: fmt.Sprintf("volume-%d", i), Kind: "volume", Volume: "shared", CreatedAt: created.Add(time.Duration(i) * time.Minute)})
	}
	writeBackupFixture(t, volumeBackup{ID: "other-target", Kind: "volume", Volume: "other", CreatedAt: created})
	writeBackupFixture(t, volumeBackup{ID: "other-kind", Kind: "directory", Volume: "shared", CreatedAt: created})

	if err := pruneBackups("volume", "shared", 2); err != nil {
		t.Fatal(err)
	}
	items, err := listVolumeBackups()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, item := range items {
		got[item.ID] = true
	}
	for _, id := range []string{"volume-1", "volume-2"} {
		if got[id] {
			t.Errorf("old backup %s was retained", id)
		}
		if _, err := os.Stat(filepath.Join(backupsDir(), id+".tar.gz")); !os.IsNotExist(err) {
			t.Errorf("old archive %s still exists: %v", id, err)
		}
	}
	for _, id := range []string{"volume-3", "volume-4", "other-target", "other-kind"} {
		if !got[id] {
			t.Errorf("backup %s was unexpectedly removed", id)
		}
		if _, err := os.Stat(filepath.Join(backupsDir(), id+".tar.gz")); err != nil {
			t.Errorf("archive %s was unexpectedly removed: %v", id, err)
		}
	}
}

func TestPruneBackupsRestoresArchiveWhenDatabaseDeleteFails(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	created := time.Now().UTC()
	writeBackupFixture(t, volumeBackup{ID: "older", Kind: "volume", Volume: "shared", CreatedAt: created})
	writeBackupFixture(t, volumeBackup{ID: "newer", Kind: "volume", Volume: "shared", CreatedAt: created.Add(time.Minute)})
	db, err := database()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TRIGGER reject_backup_delete BEFORE DELETE ON volume_backups BEGIN SELECT RAISE(FAIL, 'delete rejected'); END`); err != nil {
		t.Fatal(err)
	}
	if err := pruneBackups("volume", "shared", 1); err == nil {
		t.Fatal("expected prune failure")
	}
	items, err := listVolumeBackups()
	if err != nil || len(items) != 2 {
		t.Fatalf("backup metadata was lost: %#v %v", items, err)
	}
	if _, err := os.Stat(filepath.Join(backupsDir(), "older.tar.gz")); err != nil {
		t.Fatalf("old archive was not restored: %v", err)
	}
}

func TestFailedScheduledBackupDoesNotPruneExistingArchives(t *testing.T) {
	dataDir := t.TempDir()
	t.Setenv("DOCKDOG_DATA_DIR", dataDir)
	writeBackupFixture(t, volumeBackup{ID: "existing", Kind: "volume", Volume: "test_volume", CreatedAt: time.Now().UTC()})
	bin := filepath.Join(dataDir, "bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nif [ \"$1\" = volume ] && [ \"$2\" = inspect ]; then exit 0; fi\nif [ \"$1\" = run ]; then echo failed >&2; exit 1; fi\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	keep := 1
	if err := runScheduledTask(scheduledTask{Type: "volume-backup", Targets: []string{"test_volume"}, RetentionCount: &keep}); err == nil {
		t.Fatal("expected backup failure")
	}
	items, err := listVolumeBackups()
	if err != nil || len(items) != 1 || items[0].ID != "existing" {
		t.Fatalf("failed backup pruned an existing record: %#v %v", items, err)
	}
	if _, err := os.Stat(filepath.Join(backupsDir(), "existing.tar.gz")); err != nil {
		t.Fatalf("failed backup removed existing archive: %v", err)
	}
}
