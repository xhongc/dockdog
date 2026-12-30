package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type bccTarEntry struct {
	Name string
	Data string
	Type byte
	Link string
	Mode int64
}

type bccFailWriter struct {
	failAt int
	writes int
}

func (w *bccFailWriter) Write(p []byte) (int, error) {
	if w.writes >= w.failAt {
		return 0, errors.New("write failed")
	}
	w.writes++
	return len(p), nil
}

type bccDataErrReader struct {
	data []byte
	sent error
}

func (r *bccDataErrReader) Read(p []byte) (int, error) {
	if len(r.data) > 0 {
		n := copy(p, r.data)
		r.data = r.data[n:]
		return n, nil
	}
	return 0, r.sent
}

func bccEnv(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("DOCKDOG_DATA_DIR", dir)
	t.Setenv("DOCKDOG_BACKUP_KEY", "")
	t.Setenv("DOCKDOG_PASSWORD", "")
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	return dir
}

func bccDocker(t *testing.T, script string) {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\n"+script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func bccTarBytes(t *testing.T, entries ...bccTarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, entry := range entries {
		mode := entry.Mode
		if mode == 0 {
			mode = 0600
		}
		typ := entry.Type
		if typ == 0 {
			typ = tar.TypeReg
		}
		header := &tar.Header{Name: entry.Name, Mode: mode, Typeflag: typ, Linkname: entry.Link}
		if typ == tar.TypeReg || typ == tar.TypeRegA {
			header.Size = int64(len(entry.Data))
		}
		if err := tw.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if (typ == tar.TypeReg || typ == tar.TypeRegA) && entry.Data != "" {
			if _, err := tw.Write([]byte(entry.Data)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func bccGzipBytes(t *testing.T, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	if _, err := gz.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func bccArchiveBytes(t *testing.T, entries ...bccTarEntry) []byte {
	t.Helper()
	return bccGzipBytes(t, bccTarBytes(t, entries...))
}

func bccWriteFileBytes(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func bccBackupItem(t *testing.T, id, kind, volume string, archive []byte, createdAt time.Time) volumeBackup {
	t.Helper()
	if err := os.MkdirAll(backupsDir(), 0700); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(archive)
	item := volumeBackup{ID: id, Kind: kind, Volume: volume, Size: int64(len(archive)), SHA256: hex.EncodeToString(sum[:]), CreatedAt: createdAt}
	bccWriteFileBytes(t, backupArchivePath(item), archive)
	if err := insertVolumeBackup(item); err != nil {
		t.Fatal(err)
	}
	return item
}

func bccTestKey() []byte {
	sum := sha256.Sum256([]byte("bcc-test-key"))
	return sum[:]
}

func bccSealFrame(t *testing.T, key, prefix []byte, counter uint32, final bool, content []byte) []byte {
	t.Helper()
	aead, err := backupAEAD(key)
	if err != nil {
		t.Fatal(err)
	}
	additional := make([]byte, 5)
	binary.BigEndian.PutUint32(additional, counter)
	if final {
		additional[4] = 1
	}
	sealed := aead.Seal(nil, backupNonce(prefix, counter), content, additional)
	length := uint32(len(sealed))
	if final {
		length |= 1 << 31
	}
	var header [4]byte
	binary.BigEndian.PutUint32(header[:], length)
	return append(header[:], sealed...)
}

func bccEncodeHeader(length uint32) []byte {
	var header [4]byte
	binary.BigEndian.PutUint32(header[:], length)
	return header[:]
}

func TestBCCPruneBackupsEdges(t *testing.T) {
	t.Run("invalid keep", func(t *testing.T) {
		bccEnv(t)
		if err := pruneBackups("volume", "shared", 0); err == nil {
			t.Fatal("expected invalid keep 0 to fail")
		}
		if err := pruneBackups("volume", "shared", 101); err == nil {
			t.Fatal("expected invalid keep 101 to fail")
		}
	})
	t.Run("database error", func(t *testing.T) {
		dir := bccEnv(t)
		file := filepath.Join(dir, "not-a-dir")
		bccWriteFileBytes(t, file, []byte("x"))
		t.Setenv("DOCKDOG_DATA_DIR", file)
		if err := pruneBackups("volume", "shared", 1); err == nil {
			t.Fatal("expected database error")
		}
	})
	t.Run("query error", func(t *testing.T) {
		bccEnv(t)
		db, err := database()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec("DROP TABLE volume_backups"); err != nil {
			t.Fatal(err)
		}
		if err := pruneBackups("volume", "shared", 1); err == nil {
			t.Fatal("expected query error")
		}
	})
	t.Run("scan error", func(t *testing.T) {
		bccEnv(t)
		db, err := database()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec("DROP TABLE volume_backups"); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec("CREATE TABLE volume_backups (id TEXT, kind TEXT, volume TEXT, created_at INTEGER)"); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec("INSERT INTO volume_backups VALUES ('newer','volume','shared',200),(NULL,'volume','shared',100)"); err != nil {
			t.Fatal(err)
		}
		if err := pruneBackups("volume", "shared", 1); err == nil {
			t.Fatal("expected scan error")
		}
	})
	t.Run("invalid stored id", func(t *testing.T) {
		bccEnv(t)
		now := time.Now().UTC()
		if err := insertVolumeBackup(volumeBackup{ID: "-bad", Kind: "volume", Volume: "shared", CreatedAt: now.Add(-time.Minute)}); err != nil {
			t.Fatal(err)
		}
		if err := insertVolumeBackup(volumeBackup{ID: "newer1", Kind: "volume", Volume: "shared", CreatedAt: now}); err != nil {
			t.Fatal(err)
		}
		if err := pruneBackups("volume", "shared", 1); err == nil {
			t.Fatal("expected invalid id to fail prune")
		}
	})
	t.Run("missing backups dir", func(t *testing.T) {
		bccEnv(t)
		now := time.Now().UTC()
		if _, err := database(); err != nil {
			t.Fatal(err)
		}
		if err := insertVolumeBackup(volumeBackup{ID: "old-missing", Kind: "volume", Volume: "shared", CreatedAt: now.Add(-time.Minute)}); err != nil {
			t.Fatal(err)
		}
		if err := insertVolumeBackup(volumeBackup{ID: "new-missing", Kind: "volume", Volume: "shared", CreatedAt: now}); err != nil {
			t.Fatal(err)
		}
		if err := pruneBackups("volume", "shared", 1); err == nil {
			t.Fatal("expected MkdirTemp failure")
		}
	})
	t.Run("missing archive still deletes row", func(t *testing.T) {
		bccEnv(t)
		if err := os.MkdirAll(backupsDir(), 0700); err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC()
		if err := insertVolumeBackup(volumeBackup{ID: "old-no-file", Kind: "volume", Volume: "shared", CreatedAt: now.Add(-time.Minute)}); err != nil {
			t.Fatal(err)
		}
		if err := insertVolumeBackup(volumeBackup{ID: "new-no-file", Kind: "volume", Volume: "shared", CreatedAt: now}); err != nil {
			t.Fatal(err)
		}
		if err := pruneBackups("volume", "shared", 1); err != nil {
			t.Fatal(err)
		}
		if _, err := getVolumeBackup("old-no-file"); err == nil {
			t.Fatal("old row should be deleted")
		}
	})
	t.Run("staged remove failure restores archive", func(t *testing.T) {
		bccEnv(t)
		now := time.Now().UTC()
		if err := os.MkdirAll(backupsDir(), 0700); err != nil {
			t.Fatal(err)
		}
		oldArchive := filepath.Join(backupsDir(), "old-dir.tar.gz")
		bccWriteFileBytes(t, filepath.Join(oldArchive, "child"), []byte("keep"))
		if err := insertVolumeBackup(volumeBackup{ID: "old-dir", Kind: "volume", Volume: "shared", CreatedAt: now.Add(-time.Minute)}); err != nil {
			t.Fatal(err)
		}
		if err := insertVolumeBackup(volumeBackup{ID: "new-dir", Kind: "volume", Volume: "shared", CreatedAt: now}); err != nil {
			t.Fatal(err)
		}
		err := pruneBackups("volume", "shared", 1)
		if err == nil || !strings.Contains(err.Error(), "删除旧备份") {
			t.Fatalf("expected staged removal failure, got %v", err)
		}
		if _, statErr := os.Stat(filepath.Join(oldArchive, "child")); statErr != nil {
			t.Fatalf("archive directory was not restored: %v", statErr)
		}
	})
	t.Run("delete affects no rows restores archive", func(t *testing.T) {
		bccEnv(t)
		now := time.Now().UTC()
		oldItem := bccBackupItem(t, "old-ignore", "volume", "shared", bccArchiveBytes(t, bccTarEntry{Name: "a.txt", Data: "a"}), now.Add(-time.Minute))
		bccBackupItem(t, "new-ignore", "volume", "shared", bccArchiveBytes(t, bccTarEntry{Name: "a.txt", Data: "a"}), now)
		db, err := database()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec("CREATE TRIGGER bcc_ignore_delete BEFORE DELETE ON volume_backups BEGIN SELECT RAISE(IGNORE); END"); err != nil {
			t.Fatal(err)
		}
		err = pruneBackups("volume", "shared", 1)
		if err == nil || !strings.Contains(err.Error(), "旧备份记录已变化") {
			t.Fatalf("expected changed row error, got %v", err)
		}
		if _, statErr := os.Stat(backupArchivePath(oldItem)); statErr != nil {
			t.Fatalf("archive was not restored: %v", statErr)
		}
	})
}

func TestBCCVerifyBackupArchiveEdges(t *testing.T) {
	dir := t.TempDir()
	if _, _, err := verifyBackupArchive(filepath.Join(dir, "missing")); err == nil {
		t.Fatal("expected open error")
	}
	invalidGzip := filepath.Join(dir, "bad.gz")
	bccWriteFileBytes(t, invalidGzip, []byte("not gzip"))
	if _, _, err := verifyBackupArchive(invalidGzip); err == nil {
		t.Fatal("expected gzip error")
	}
	empty := filepath.Join(dir, "empty.tar.gz")
	if err := os.WriteFile(empty, bccArchiveBytes(t), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := verifyBackupArchive(empty); err == nil || !strings.Contains(err.Error(), "为空") {
		t.Fatalf("expected empty archive error, got %v", err)
	}
	badTar := filepath.Join(dir, "badtar.tar.gz")
	bccWriteFileBytes(t, badTar, bccGzipBytes(t, []byte("garbage that is not tar")))
	if _, _, err := verifyBackupArchive(badTar); err == nil {
		t.Fatal("expected tar header error")
	}
	// valid tar header but truncated content
	fullTar := bccTarBytes(t, bccTarEntry{Name: "file.txt", Data: "0123456789"})
	truncatedTar := fullTar[:512+5]
	truncated := filepath.Join(dir, "trunc.tar.gz")
	bccWriteFileBytes(t, truncated, bccGzipBytes(t, truncatedTar))
	if _, _, err := verifyBackupArchive(truncated); err == nil {
		t.Fatal("expected truncated tar content error")
	}
	// valid tar followed by corrupt gzip trailer
	gzBytes := bccArchiveBytes(t, bccTarEntry{Name: "a.txt", Data: "a"})
	badTrailer := filepath.Join(dir, "trailer.tar.gz")
	bccWriteFileBytes(t, badTrailer, gzBytes[:len(gzBytes)-8])
	if _, _, err := verifyBackupArchive(badTrailer); err == nil {
		t.Fatal("expected gzip trailer error")
	}
}

func TestBCCBackupCipherEdges(t *testing.T) {
	if _, err := backupAEAD([]byte("bad")); err == nil {
		t.Fatal("expected invalid key length error")
	}
	if err := encryptBackupArchive(bytes.NewReader(nil), io.Discard, []byte("bad")); err == nil {
		t.Fatal("expected encrypt invalid key error")
	}
	key := bccTestKey()
	for _, failAt := range []int{0, 1, 2, 3} {
		writer := &bccFailWriter{failAt: failAt}
		if err := encryptBackupArchive(bytes.NewReader([]byte("payload")), writer, key); err == nil {
			t.Fatalf("expected write error at %d", failAt)
		}
	}
	boom := errors.New("read boom")
	raw := bytes.Repeat([]byte("x"), backupCipherChunkSize+5)
	if err := encryptBackupArchive(&bccDataErrReader{data: raw, sent: boom}, io.Discard, key); !errors.Is(err, boom) {
		t.Fatalf("expected custom read error, got %v", err)
	}
	if _, err := newBackupDecryptReader(bytes.NewReader(nil), []byte("bad")); err == nil {
		t.Fatal("expected decrypt key error")
	}
	if _, err := newBackupDecryptReader(bytes.NewReader([]byte("short")), key); err == nil {
		t.Fatal("expected short header error")
	}
	if err := decryptBackupArchive(bytes.NewReader([]byte("short")), io.Discard, key); err == nil {
		t.Fatal("expected decrypt header error")
	}
	magicAndPrefix := append(append([]byte(nil), backupCipherMagic...), []byte("12345678")...)
	readErr := func(stream []byte, key []byte) error {
		r, err := newBackupDecryptReader(bytes.NewReader(stream), key)
		if err != nil {
			t.Fatal(err)
		}
		_, err = io.ReadAll(r)
		return err
	}
	if err := readErr(append(append([]byte(nil), magicAndPrefix...), 0, 0), key); err == nil {
		t.Fatal("expected truncated frame error")
	}
	if err := readErr(append(append([]byte(nil), magicAndPrefix...), bccEncodeHeader(1)...), key); err == nil {
		t.Fatal("expected small length error")
	}
	if err := readErr(append(append([]byte(nil), magicAndPrefix...), bccEncodeHeader(backupCipherChunkSize+100)...), key); err == nil {
		t.Fatal("expected large length error")
	}
	finalBadLen := bccEncodeHeader(1<<31 | 17)
	if err := readErr(append(append([]byte(nil), magicAndPrefix...), finalBadLen...), key); err == nil {
		t.Fatal("expected invalid final length error")
	}
	if err := readErr(append(append([]byte(nil), magicAndPrefix...), bccEncodeHeader(16)...), key); err == nil {
		t.Fatal("expected truncated sealed body error")
	}
	badAuthFrame := bccSealFrame(t, key, []byte("12345678"), 0, false, []byte("hello"))
	badAuthFrame[len(badAuthFrame)-1] ^= 1
	if err := readErr(append(append([]byte(nil), magicAndPrefix...), badAuthFrame...), key); err == nil {
		t.Fatal("expected authentication error")
	}
	nonEmptyFinal := bccSealFrame(t, key, []byte("12345678"), 0, true, []byte("x"))
	if err := readErr(append(append([]byte(nil), magicAndPrefix...), nonEmptyFinal...), key); err == nil {
		t.Fatal("expected non-empty final error")
	}
	trailing := append(bccSealFrame(t, key, []byte("12345678"), 0, true, nil), 'x')
	if err := readErr(append(append([]byte(nil), magicAndPrefix...), trailing...), key); err == nil {
		t.Fatal("expected trailing data error")
	}
	emptyNonFinal := bccSealFrame(t, key, []byte("12345678"), 0, false, nil)
	if err := readErr(append(append([]byte(nil), magicAndPrefix...), emptyNonFinal...), key); err == nil {
		t.Fatal("expected empty non-final error")
	}
	// partial buffer reads then done EOF
	var encrypted bytes.Buffer
	if err := encryptBackupArchive(bytes.NewReader([]byte("hello world")), &encrypted, key); err != nil {
		t.Fatal(err)
	}
	reader, err := newBackupDecryptReader(bytes.NewReader(encrypted.Bytes()), key)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := reader.Read(nil); n != 0 || err != nil {
		t.Fatalf("zero read = %d, %v", n, err)
	}
	var out []byte
	small := make([]byte, 2)
	for {
		n, err := reader.Read(small)
		out = append(out, small[:n]...)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if string(out) != "hello world" {
		t.Fatalf("decrypted = %q", out)
	}
	if n, err := reader.Read(small); n != 0 || err != io.EOF {
		t.Fatalf("done read = %d, %v", n, err)
	}
	// limitedBuffer caps stored output
	buf := &limitedBuffer{max: 4}
	if n, err := buf.Write([]byte("abcdefgh")); n != 8 || err != nil || string(buf.data) != "abcd" {
		t.Fatalf("limited write = %d, %q, %v", n, buf.data, err)
	}
	if n, err := buf.Write([]byte("more")); n != 4 || err != nil || string(buf.data) != "abcd" {
		t.Fatalf("limited overflow = %d, %q, %v", n, buf.data, err)
	}
}

func TestBCCStoreBackupArchiveEdges(t *testing.T) {
	key := "bcc-secret"
	keyBytes := sha256.Sum256([]byte(key))
	_ = keyBytes

	t.Run("encrypted temp error", func(t *testing.T) {
		dir := bccEnv(t)
		t.Setenv("DOCKDOG_BACKUP_KEY", key)
		plain := filepath.Join(dir, "plain.tar.gz")
		bccWriteFileBytes(t, plain, []byte("data"))
		if _, err := storeBackupArchive(plain, volumeBackup{ID: "enc-temp", Kind: "directory"}); err == nil {
			t.Fatal("expected CreateTemp error when backups dir missing")
		}
	})
	t.Run("encrypted source open error", func(t *testing.T) {
		dir := bccEnv(t)
		t.Setenv("DOCKDOG_BACKUP_KEY", key)
		if err := os.MkdirAll(backupsDir(), 0700); err != nil {
			t.Fatal(err)
		}
		if _, err := storeBackupArchive(filepath.Join(dir, "missing.tar.gz"), volumeBackup{ID: "enc-open", Kind: "directory"}); err == nil {
			t.Fatal("expected source open error")
		}
	})
	t.Run("encrypted source read error", func(t *testing.T) {
		bccEnv(t)
		t.Setenv("DOCKDOG_BACKUP_KEY", key)
		if err := os.MkdirAll(backupsDir(), 0700); err != nil {
			t.Fatal(err)
		}
		sourceDir := filepath.Join(t.TempDir(), "asdir")
		if err := os.Mkdir(sourceDir, 0700); err != nil {
			t.Fatal(err)
		}
		if _, err := storeBackupArchive(sourceDir, volumeBackup{ID: "enc-dir", Kind: "directory"}); err == nil {
			t.Fatal("expected encryption read error")
		}
	})
	t.Run("plain hash error and rename error", func(t *testing.T) {
		dir := bccEnv(t)
		if _, err := storeBackupArchive(filepath.Join(dir, "missing.tar.gz"), volumeBackup{ID: "missing", Kind: "directory"}); err == nil {
			t.Fatal("expected hash open error")
		}
		plain := filepath.Join(dir, "plain.tar.gz")
		bccWriteFileBytes(t, plain, []byte("data"))
		if _, err := storeBackupArchive(plain, volumeBackup{ID: "rename-fail", Kind: "directory"}); err == nil {
			t.Fatal("expected rename error when backups dir missing")
		}
	})
	t.Run("insert error removes final archive", func(t *testing.T) {
		dir := bccEnv(t)
		if err := os.MkdirAll(backupsDir(), 0700); err != nil {
			t.Fatal(err)
		}
		db, err := database()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec("CREATE TRIGGER bcc_fail_backup_insert BEFORE INSERT ON volume_backups BEGIN SELECT RAISE(FAIL, 'insert fail'); END"); err != nil {
			t.Fatal(err)
		}
		plain := filepath.Join(dir, "plain.tar.gz")
		bccWriteFileBytes(t, plain, []byte("data"))
		item := volumeBackup{ID: "insert-fail", Kind: "directory"}
		if _, err := storeBackupArchive(plain, item); err == nil {
			t.Fatal("expected insert error")
		}
		if _, err := os.Stat(backupArchivePath(item)); !os.IsNotExist(err) {
			t.Fatalf("final archive should have been removed: %v", err)
		}
	})
}

func TestBCCOpenVerifiedBackupEdges(t *testing.T) {
	t.Run("missing and hash mismatch", func(t *testing.T) {
		bccEnv(t)
		if _, _, err := openVerifiedBackup(volumeBackup{ID: "missing", Kind: "volume", Size: 1, SHA256: "x"}); err == nil {
			t.Fatal("expected hash failure")
		}
		if err := os.MkdirAll(backupsDir(), 0700); err != nil {
			t.Fatal(err)
		}
		bccWriteFileBytes(t, backupArchivePath(volumeBackup{ID: "mismatch"}), []byte("abc"))
		if _, _, err := openVerifiedBackup(volumeBackup{ID: "mismatch", Size: 1, SHA256: "bad"}); err == nil {
			t.Fatal("expected size mismatch failure")
		}
	})
	t.Run("plain invalid archive", func(t *testing.T) {
		bccEnv(t)
		if err := os.MkdirAll(backupsDir(), 0700); err != nil {
			t.Fatal(err)
		}
		item := volumeBackup{ID: "bad-archive", Kind: "volume"}
		data := []byte("not gzip")
		item.Size = int64(len(data))
		sum := sha256.Sum256(data)
		item.SHA256 = hex.EncodeToString(sum[:])
		bccWriteFileBytes(t, backupArchivePath(item), data)
		if _, _, err := openVerifiedBackup(item); err == nil {
			t.Fatal("expected verify failure")
		}
	})
	t.Run("encrypted temp error", func(t *testing.T) {
		bccEnv(t)
		t.Setenv("DOCKDOG_BACKUP_KEY", "bcc-key")
		if err := os.MkdirAll(backupsDir(), 0700); err != nil {
			t.Fatal(err)
		}
		item := volumeBackup{ID: "enc-ro", Kind: "directory", Encrypted: true}
		data := []byte("data")
		item.Size = int64(len(data))
		sum := sha256.Sum256(data)
		item.SHA256 = hex.EncodeToString(sum[:])
		bccWriteFileBytes(t, backupArchivePath(item), data)
		if err := os.Chmod(backupsDir(), 0500); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(backupsDir(), 0700)
		if _, _, err := openVerifiedBackup(item); err == nil {
			t.Fatal("expected CreateTemp error")
		}
	})
	t.Run("encrypted decrypt failure", func(t *testing.T) {
		bccEnv(t)
		t.Setenv("DOCKDOG_BACKUP_KEY", "bcc-key")
		if err := os.MkdirAll(backupsDir(), 0700); err != nil {
			t.Fatal(err)
		}
		item := volumeBackup{ID: "enc-bad", Kind: "directory", Encrypted: true}
		data := []byte("not encrypted")
		item.Size = int64(len(data))
		sum := sha256.Sum256(data)
		item.SHA256 = hex.EncodeToString(sum[:])
		bccWriteFileBytes(t, backupArchivePath(item), data)
		if _, _, err := openVerifiedBackup(item); err == nil {
			t.Fatal("expected decrypt failure")
		}
	})
	t.Run("decrypted archive invalid", func(t *testing.T) {
		bccEnv(t)
		t.Setenv("DOCKDOG_BACKUP_KEY", "bcc-key")
		if err := os.MkdirAll(backupsDir(), 0700); err != nil {
			t.Fatal(err)
		}
		item := volumeBackup{ID: "enc-plain-bad", Kind: "directory", Encrypted: true}
		var buf bytes.Buffer
		key := sha256.Sum256([]byte("bcc-key"))
		if err := encryptBackupArchive(strings.NewReader("not a gzip archive"), &buf, key[:]); err != nil {
			t.Fatal(err)
		}
		data := buf.Bytes()
		item.Size = int64(len(data))
		sum := sha256.Sum256(data)
		item.SHA256 = hex.EncodeToString(sum[:])
		bccWriteFileBytes(t, backupArchivePath(item), data)
		if _, _, err := openVerifiedBackup(item); err == nil {
			t.Fatal("expected decrypted verify failure")
		}
	})
}

func TestBCCValidateBackupArchiveForRestoreEdges(t *testing.T) {
	dir := t.TempDir()
	if err := validateBackupArchiveForRestore(filepath.Join(dir, "missing")); err == nil {
		t.Fatal("expected open error")
	}
	badGzip := filepath.Join(dir, "bad.gz")
	bccWriteFileBytes(t, badGzip, []byte("not gzip"))
	if err := validateBackupArchiveForRestore(badGzip); err == nil {
		t.Fatal("expected gzip error")
	}
	badTar := filepath.Join(dir, "badtar.gz")
	bccWriteFileBytes(t, badTar, bccGzipBytes(t, []byte("garbage")))
	if err := validateBackupArchiveForRestore(badTar); err == nil {
		t.Fatal("expected tar error")
	}
	cases := []struct {
		name    string
		entries []bccTarEntry
	}{
		{"absolute hardlink", []bccTarEntry{{Name: "h", Type: tar.TypeLink, Link: "/etc/passwd"}}},
		{"parent hardlink", []bccTarEntry{{Name: "h", Type: tar.TypeLink, Link: "../outside"}}},
		{"hardlink to symlink", []bccTarEntry{{Name: "l", Type: tar.TypeSymlink, Link: "ok"}, {Name: "h", Type: tar.TypeLink, Link: "l"}}},
		{"unsupported fifo", []bccTarEntry{{Name: "f", Type: tar.TypeFifo}}},
	}
	for _, tc := range cases {
		path := filepath.Join(dir, strings.ReplaceAll(tc.name, " ", "_")+".tar.gz")
		bccWriteFileBytes(t, path, bccArchiveBytes(t, tc.entries...))
		if err := validateBackupArchiveForRestore(path); err == nil {
			t.Fatalf("%s should be rejected", tc.name)
		}
	}
	valid := filepath.Join(dir, "valid.tar.gz")
	bccWriteFileBytes(t, valid, bccArchiveBytes(t,
		bccTarEntry{Name: "dir", Type: tar.TypeDir, Mode: 0755},
		bccTarEntry{Name: "dir/file.txt", Data: "ok"},
		bccTarEntry{Name: "dir/link", Type: tar.TypeSymlink, Link: "file.txt"},
		bccTarEntry{Name: "dir/hard", Type: tar.TypeLink, Link: "dir/file.txt"},
	))
	if err := validateBackupArchiveForRestore(valid); err != nil {
		t.Fatal(err)
	}
	fullTar := bccTarBytes(t, bccTarEntry{Name: "trunc.txt", Data: "0123456789"})
	truncated := filepath.Join(dir, "truncated.tar.gz")
	bccWriteFileBytes(t, truncated, bccGzipBytes(t, fullTar[:512+5]))
	if err := validateBackupArchiveForRestore(truncated); err == nil {
		t.Fatal("expected truncated archive error")
	}
}

func TestBCCRestoreBackupEdges(t *testing.T) {
	t.Run("validation errors", func(t *testing.T) {
		bccEnv(t)
		bccDocker(t, "if [ \"$1\" = volume ] && [ \"$2\" = inspect ]; then exit 0; fi\nif [ \"$1\" = run ]; then cat >/dev/null; exit 0; fi\nexit 1\n")
		if err := restoreBackup("-bad", ""); err == nil {
			t.Fatal("expected invalid id error")
		}
		if err := restoreBackup("missing-id", ""); err == nil {
			t.Fatal("expected missing backup error")
		}
		archive := bccArchiveBytes(t, bccTarEntry{Name: "a.txt", Data: "ok"})
		bccBackupItem(t, "fresh-id", "volume", "vol1", archive, time.Now().UTC())
		if err := restoreBackup("fresh-id", ""); err != nil {
			t.Fatal(err)
		}
		bccBackupItem(t, "badsum-id", "volume", "vol1", archive, time.Now().UTC())
		if _, err := database(); err != nil {
			t.Fatal(err)
		}
		db, _ := database()
		if _, err := db.Exec("UPDATE volume_backups SET sha256='bad' WHERE id='badsum-id'"); err != nil {
			t.Fatal(err)
		}
		if err := restoreBackup("badsum-id", ""); err == nil || !strings.Contains(err.Error(), "校验失败") {
			t.Fatalf("expected checksum failure, got %v", err)
		}
		unsafeArchive := bccArchiveBytes(t, bccTarEntry{Name: "../escape", Data: "x"})
		bccBackupItem(t, "unsafe-id", "volume", "vol1", unsafeArchive, time.Now().UTC())
		if err := restoreBackup("unsafe-id", ""); err == nil || !strings.Contains(err.Error(), "安全校验失败") {
			t.Fatalf("expected safety error, got %v", err)
		}
		weird := bccBackupItem(t, "weird-id", "other", "vol1", archive, time.Now().UTC())
		_ = weird
		if err := restoreBackup("weird-id", ""); err == nil || !strings.Contains(err.Error(), "不支持") {
			t.Fatalf("expected unsupported kind error, got %v", err)
		}
	})
	t.Run("volume restore paths", func(t *testing.T) {
		bccEnv(t)
		archive := bccArchiveBytes(t, bccTarEntry{Name: "a.txt", Data: "ok"})
		bccBackupItem(t, "vol-ok", "volume", "vol1", archive, time.Now().UTC())
		bccBackupItem(t, "vol-fail", "volume", "vol1", archive, time.Now().UTC())
		bccBackupItem(t, "vol-stream", "volume", "vol1", archive, time.Now().UTC())
		bccDocker(t, "if [ \"$1\" = volume ] && [ \"$2\" = inspect ]; then exit 0; fi\nif [ \"$1\" = run ]; then cat >/dev/null; exit 0; fi\nexit 1\n")
		if err := restoreBackup("vol-ok", ""); err != nil {
			t.Fatal(err)
		}
		if err := restoreBackup("vol-ok", "bad,name"); err == nil {
			t.Fatal("expected invalid target error")
		}
		bccDocker(t, "exit 1\n")
		if err := restoreBackup("vol-fail", "other"); err == nil || !strings.Contains(err.Error(), "目标数据卷不存在") {
			t.Fatalf("expected inspect failure, got %v", err)
		}
		bccDocker(t, "if [ \"$1\" = volume ] && [ \"$2\" = inspect ]; then exit 0; fi\nif [ \"$1\" = run ]; then echo boom >&2; exit 1; fi\nexit 1\n")
		if err := restoreBackup("vol-stream", ""); err == nil || !strings.Contains(err.Error(), "恢复失败") {
			t.Fatalf("expected stream failure, got %v", err)
		}
	})
	t.Run("directory restore paths", func(t *testing.T) {
		bccEnv(t)
		archive := bccArchiveBytes(t, bccTarEntry{Name: "nested/a.txt", Data: "ok"})
		bccBackupItem(t, "dir-id", "directory", "/orig", archive, time.Now().UTC())
		if err := restoreBackup("dir-id", "relative"); err == nil {
			t.Fatal("expected validate target error")
		}
		nonEmpty := t.TempDir()
		bccWriteFileBytes(t, filepath.Join(nonEmpty, "keep.txt"), []byte("x"))
		if err := restoreBackup("dir-id", nonEmpty); err == nil || !strings.Contains(err.Error(), "必须为空") {
			t.Fatalf("expected non-empty target error, got %v", err)
		}
		empty := t.TempDir()
		if err := restoreBackup("dir-id", empty); err != nil {
			t.Fatal(err)
		}
		if data, err := os.ReadFile(filepath.Join(empty, "nested", "a.txt")); err != nil || string(data) != "ok" {
			t.Fatalf("restored data = %q, %v", data, err)
		}
	})
}

func TestBCCStreamBackupIntoVolumeEdges(t *testing.T) {
	// config error
	bccEnv(t)
	dir := t.TempDir()
	broken := filepath.Join(dir, "broken")
	bccWriteFileBytes(t, broken, []byte("x"))
	t.Setenv("DOCKDOG_DATA_DIR", broken)
	if err := streamBackupIntoVolume(filepath.Join(dir, "missing"), []string{"run"}); err == nil {
		t.Fatal("expected config error")
	}
	// missing archive
	bccEnv(t)
	if err := streamBackupIntoVolume(filepath.Join(t.TempDir(), "missing"), []string{"run"}); err == nil {
		t.Fatal("expected open error")
	}
	archive := filepath.Join(t.TempDir(), "a.tar.gz")
	bccWriteFileBytes(t, archive, []byte("data"))
	bccDocker(t, "cat >/dev/null; echo failed >&2; exit 1\n")
	if err := streamBackupIntoVolume(archive, []string{"run"}); err == nil || !strings.Contains(err.Error(), "恢复失败") {
		t.Fatalf("expected docker failure, got %v", err)
	}
	bccDocker(t, "cat >/dev/null; exit 0\n")
	if err := streamBackupIntoVolume(archive, []string{"run"}); err != nil {
		t.Fatal(err)
	}
}

func TestBCCRestoreDirectoryArchiveEdges(t *testing.T) {
	dir := t.TempDir()
	validArchive := bccArchiveBytes(t,
		bccTarEntry{Name: ".", Type: tar.TypeDir, Mode: 0755},
		bccTarEntry{Name: "dir", Type: tar.TypeDir, Mode: 0755},
		bccTarEntry{Name: "dir/one.txt", Data: "one"},
		bccTarEntry{Name: "dir/link", Type: tar.TypeSymlink, Link: "one.txt"},
		bccTarEntry{Name: "dir/hard", Type: tar.TypeLink, Link: "dir/one.txt"},
	)
	archivePath := filepath.Join(dir, "valid.tar.gz")
	bccWriteFileBytes(t, archivePath, validArchive)
	target := filepath.Join(dir, "target")
	if err := os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	if err := restoreDirectoryArchive(archivePath, target); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(target, "dir", "one.txt")); err != nil || string(data) != "one" {
		t.Fatalf("restored = %q, %v", data, err)
	}
	// multiple nested directories exercise sorting and creation
	nestedArchive := filepath.Join(dir, "nested.tar.gz")
	bccWriteFileBytes(t, nestedArchive, bccArchiveBytes(t,
		bccTarEntry{Name: "longdirname", Type: tar.TypeDir, Mode: 0750},
		bccTarEntry{Name: "longdirname/inner", Type: tar.TypeDir, Mode: 0750},
		bccTarEntry{Name: "longdirname/inner/data.txt", Data: "deep"},
	))
	nestedTarget := filepath.Join(dir, "nested-target")
	if err := os.Mkdir(nestedTarget, 0700); err != nil {
		t.Fatal(err)
	}
	if err := restoreDirectoryArchive(nestedArchive, nestedTarget); err != nil {
		t.Fatal(err)
	}
	// parent path is a file -> MkdirAll error
	parentFileArchive := filepath.Join(dir, "parentfile.tar.gz")
	bccWriteFileBytes(t, parentFileArchive, bccArchiveBytes(t,
		bccTarEntry{Name: "a", Data: "x"},
		bccTarEntry{Name: "a/b", Data: "y"},
	))
	parentFileTarget := filepath.Join(dir, "parentfile-target")
	if err := os.Mkdir(parentFileTarget, 0700); err != nil {
		t.Fatal(err)
	}
	if err := restoreDirectoryArchive(parentFileArchive, parentFileTarget); err == nil {
		t.Fatal("expected parent mkdir error")
	}
	// directory entry collides with existing file
	dirConflictArchive := filepath.Join(dir, "dirconflict.tar.gz")
	bccWriteFileBytes(t, dirConflictArchive, bccArchiveBytes(t,
		bccTarEntry{Name: "x", Data: "x"},
		bccTarEntry{Name: "x", Type: tar.TypeDir, Mode: 0755},
	))
	dirConflictTarget := filepath.Join(dir, "dirconflict-target")
	if err := os.Mkdir(dirConflictTarget, 0700); err != nil {
		t.Fatal(err)
	}
	if err := restoreDirectoryArchive(dirConflictArchive, dirConflictTarget); err == nil {
		t.Fatal("expected directory conflict error")
	}
	if err := restoreDirectoryArchive(archivePath, filepath.Join(dir, "missing-parent", "target")); err == nil {
		t.Fatal("expected stage mkdir error")
	}
	if err := restoreDirectoryArchive(filepath.Join(dir, "missing.tar.gz"), target); err == nil {
		t.Fatal("expected archive open error")
	}
	badGzip := filepath.Join(dir, "bad.gz")
	bccWriteFileBytes(t, badGzip, []byte("not gzip"))
	if err := restoreDirectoryArchive(badGzip, target); err == nil {
		t.Fatal("expected gzip error")
	}
	badTar := filepath.Join(dir, "badtar.gz")
	bccWriteFileBytes(t, badTar, bccGzipBytes(t, []byte("garbage")))
	if err := restoreDirectoryArchive(badTar, target); err == nil {
		t.Fatal("expected tar error")
	}
	// duplicate regular file name -> O_EXCL failure
	dupArchive := filepath.Join(dir, "dup.tar.gz")
	bccWriteFileBytes(t, dupArchive, bccArchiveBytes(t,
		bccTarEntry{Name: "dup.txt", Data: "a"},
		bccTarEntry{Name: "dup.txt", Data: "b"},
	))
	dupTarget := filepath.Join(dir, "dup-target")
	if err := os.Mkdir(dupTarget, 0700); err != nil {
		t.Fatal(err)
	}
	if err := restoreDirectoryArchive(dupArchive, dupTarget); err == nil {
		t.Fatal("expected duplicate file error")
	}
	// invalid hardlink target
	badLinkArchive := filepath.Join(dir, "badlink.tar.gz")
	bccWriteFileBytes(t, badLinkArchive, bccArchiveBytes(t, bccTarEntry{Name: "h", Type: tar.TypeLink, Link: "missing"}))
	badLinkTarget := filepath.Join(dir, "badlink-target")
	if err := os.Mkdir(badLinkTarget, 0700); err != nil {
		t.Fatal(err)
	}
	if err := restoreDirectoryArchive(badLinkArchive, badLinkTarget); err == nil {
		t.Fatal("expected invalid hardlink target error")
	}
	// duplicate symlink -> EEXIST
	dupSymlink := filepath.Join(dir, "dupsym.tar.gz")
	bccWriteFileBytes(t, dupSymlink, bccArchiveBytes(t,
		bccTarEntry{Name: "s", Type: tar.TypeSymlink, Link: "x"},
		bccTarEntry{Name: "s", Type: tar.TypeSymlink, Link: "y"},
	))
	dupSymTarget := filepath.Join(dir, "dupsym-target")
	if err := os.Mkdir(dupSymTarget, 0700); err != nil {
		t.Fatal(err)
	}
	if err := restoreDirectoryArchive(dupSymlink, dupSymTarget); err == nil {
		t.Fatal("expected duplicate symlink error")
	}
	// duplicate hardlink -> os.Link failure
	dupHard := filepath.Join(dir, "duphard.tar.gz")
	bccWriteFileBytes(t, dupHard, bccArchiveBytes(t,
		bccTarEntry{Name: "orig", Data: "x"},
		bccTarEntry{Name: "h", Type: tar.TypeLink, Link: "orig"},
		bccTarEntry{Name: "h", Type: tar.TypeLink, Link: "orig"},
	))
	dupHardTarget := filepath.Join(dir, "duphard-target")
	if err := os.Mkdir(dupHardTarget, 0700); err != nil {
		t.Fatal(err)
	}
	if err := restoreDirectoryArchive(dupHard, dupHardTarget); err == nil {
		t.Fatal("expected duplicate hardlink error")
	}
	// truncated regular file content -> CopyN error
	fullTar := bccTarBytes(t, bccTarEntry{Name: "trunc.txt", Data: "0123456789"})
	truncArchive := filepath.Join(dir, "trunc.tar.gz")
	bccWriteFileBytes(t, truncArchive, bccGzipBytes(t, fullTar[:512+5]))
	truncTarget := filepath.Join(dir, "trunc-target")
	if err := os.Mkdir(truncTarget, 0700); err != nil {
		t.Fatal(err)
	}
	if err := restoreDirectoryArchive(truncArchive, truncTarget); err == nil {
		t.Fatal("expected truncated content error")
	}
	// rename conflict rolls back previously moved entries
	conflictArchive := filepath.Join(dir, "conflict.tar.gz")
	bccWriteFileBytes(t, conflictArchive, bccArchiveBytes(t,
		bccTarEntry{Name: "a.txt", Data: "a"},
		bccTarEntry{Name: "blocked", Type: tar.TypeDir, Mode: 0755},
	))
	conflictTarget := filepath.Join(dir, "conflict")
	bccWriteFileBytes(t, filepath.Join(conflictTarget, "blocked", "child"), []byte("x"))
	if err := restoreDirectoryArchive(conflictArchive, conflictTarget); err == nil {
		t.Fatal("expected rename conflict error")
	}
	if _, err := os.Stat(filepath.Join(conflictTarget, "a.txt")); !os.IsNotExist(err) {
		t.Fatalf("rollback did not remove moved entry: %v", err)
	}
}

func TestBCCBackupVolumeAndDirectoryErrors(t *testing.T) {
	bccEnv(t)
	bccDocker(t, "exit 1\n")
	if _, err := backupVolume("vol1"); err == nil {
		t.Fatal("expected inspect failure")
	}
	// Chmod/Test backup directory edges
	source := t.TempDir()
	bccWriteFileBytes(t, filepath.Join(source, "file.txt"), []byte("data"))
	if err := validateBackupDirectory(filepath.Join(source, "..", filepath.Base(source))); err != nil {
		t.Fatal(err)
	}
	if err := validateBackupDirectory(" relative"); err == nil {
		t.Fatal("expected non-clean path error")
	}
	if err := validateBackupDirectory(filepath.Join(source, "missing")); err == nil {
		t.Fatal("expected missing dir error")
	}
	notDir := filepath.Join(source, "file.txt")
	if err := validateBackupDirectory(notDir); err == nil {
		t.Fatal("expected non-dir error")
	}
	// backups dir as read-only blocks CreateTemp
	if err := os.MkdirAll(backupsDir(), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(backupsDir(), 0500); err != nil {
		t.Fatal(err)
	}
	if _, err := backupDirectory(source); err == nil {
		t.Fatal("expected CreateTemp failure")
	}
	if err := os.Chmod(backupsDir(), 0700); err != nil {
		t.Fatal(err)
	}
	// unreadable subdirectory -> Walk error
	unreadableDir := filepath.Join(source, "unreadable")
	if err := os.Mkdir(unreadableDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(unreadableDir, 0000); err != nil {
		t.Fatal(err)
	}
	_, err := backupDirectory(source)
	_ = os.Chmod(unreadableDir, 0700)
	if err == nil {
		t.Fatal("expected walk error")
	}
	// unreadable file -> os.Open error in walk
	if err := os.RemoveAll(unreadableDir); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(source, "secret.txt")
	bccWriteFileBytes(t, secret, []byte("secret"))
	if err := os.Chmod(secret, 0000); err != nil {
		t.Fatal(err)
	}
	_, err = backupDirectory(source)
	_ = os.Chmod(secret, 0600)
	if err == nil {
		t.Fatal("expected open error")
	}
	// backupVolume MkdirAll error after successful inspect
	dir := bccEnv(t)
	bccDocker(t, "if [ \"$1\" = volume ] && [ \"$2\" = inspect ]; then rm -rf \"$DOCKDOG_DATA_DIR\"; printf x > \"$DOCKDOG_DATA_DIR\"; exit 0; fi\nexit 1\n")
	if _, err := backupVolume("vol1"); err == nil {
		t.Fatal("expected MkdirAll failure")
	}
	_ = dir
	// backupVolume second temporaryDockerConfig failure
	bccEnv(t)
	bccDocker(t, "if [ \"$1\" = volume ] && [ \"$2\" = inspect ]; then mkdir -p \"$DOCKDOG_DATA_DIR/docker-config\"; printf garbage > \"$DOCKDOG_DATA_DIR/docker-config/config.enc\"; exit 0; fi\nexit 1\n")
	if _, err := backupVolume("vol1"); err == nil {
		t.Fatal("expected temporaryDockerConfig failure")
	}
	// validateBackupDirectory MkdirAll error with broken data dir
	brokenRoot := t.TempDir()
	broken := filepath.Join(brokenRoot, "broken")
	bccWriteFileBytes(t, broken, []byte("x"))
	t.Setenv("DOCKDOG_DATA_DIR", broken)
	src2 := t.TempDir()
	if err := validateBackupDirectory(src2); err == nil {
		t.Fatal("expected MkdirAll backups dir error")
	}
}

const bccComposeGoodScript = `
case " $* " in
  *' config --format json '*)
    echo '{"services":{"app":{"image":"nginx:alpine"}}}'
    ;;
  *' ps --all --format json '*)
    echo '{"Service":"app","State":"running"}'
    ;;
esac
exit 0
`

func bccExec(t *testing.T, statement string) {
	t.Helper()
	db, err := database()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(statement); err != nil {
		t.Fatal(err)
	}
}

func bccWaitJobStatus(t *testing.T, id string, wanted ...string) *job {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		item, ok := getJob(id)
		if ok {
			for _, status := range wanted {
				if item.Status == status {
					return item
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("job %s did not reach %v: %+v", id, wanted, item)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func bccWaitDeployGone(t *testing.T, id string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, ok := deployCancels.Load(id); !ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("deployment %s did not finish", id)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func bccBegin(t *testing.T, req composeRequest) (int, map[string]any) {
	t.Helper()
	return beginComposeDeployment(req)
}

func bccStartJob(t *testing.T, body map[string]any) string {
	t.Helper()
	id, ok := body["id"].(string)
	if !ok || id == "" {
		t.Fatalf("missing job id in %#v", body)
	}
	return id
}

func TestBCCBeginComposeDeploymentValidation(t *testing.T) {
	t.Run("invalid request", func(t *testing.T) {
		bccEnv(t)
		status, _ := bccBegin(t, composeRequest{Name: "../bad", YAML: "services: {}"})
		if status != http.StatusBadRequest {
			t.Fatalf("status = %d", status)
		}
	})
	t.Run("docker failure", func(t *testing.T) {
		bccEnv(t)
		bccDocker(t, "exit 1\n")
		status, _ := bccBegin(t, composeRequest{Name: "app", YAML: "services: {}"})
		if status != http.StatusBadRequest {
			t.Fatalf("status = %d", status)
		}
	})
	t.Run("safety issues", func(t *testing.T) {
		bccEnv(t)
		bccDocker(t, "echo '{\"services\":{\"app\":{\"privileged\":true}}}'\n")
		status, body := bccBegin(t, composeRequest{Name: "app", YAML: "services: {}", EnforceSafety: true})
		if status != http.StatusUnprocessableEntity || body["safetyIssues"] == nil {
			t.Fatalf("status = %d body = %#v", status, body)
		}
	})
	t.Run("port conflict", func(t *testing.T) {
		bccEnv(t)
		bccDocker(t, `case " $* " in
  *' config --format json '*) echo '{"services":{"web":{"ports":[{"published":18080,"protocol":"tcp"}]}}}' ;;
  *) exit 0 ;;
esac
`)
		if err := putAppState("port-manager", `{"start":1,"end":65535,"notes":{},"reservations":{"tcp:18080":"other"},"reservationExpires":{}}`); err != nil {
			t.Fatal(err)
		}
		status, _ := bccBegin(t, composeRequest{Name: "app", YAML: "services: {}"})
		if status != http.StatusConflict {
			t.Fatalf("status = %d", status)
		}
	})
	t.Run("requires confirmation for bind mount", func(t *testing.T) {
		bccEnv(t)
		bccDocker(t, "echo '{\"services\":{\"app\":{\"volumes\":[{\"type\":\"bind\",\"source\":\"/srv/data\"}]}}}'\n")
		status, body := bccBegin(t, composeRequest{Name: "app", YAML: "services: {}"})
		if status != http.StatusConflict || body["requiresConfirmation"] != true {
			t.Fatalf("status = %d body = %#v", status, body)
		}
	})
	t.Run("existing project requires replace", func(t *testing.T) {
		bccEnv(t)
		bccDocker(t, bccComposeGoodScript)
		if err := saveProject("exists", "services: {}"); err != nil {
			t.Fatal(err)
		}
		status, _ := bccBegin(t, composeRequest{Name: "exists", YAML: "services: {}", Confirm: true})
		if status != http.StatusConflict {
			t.Fatalf("status = %d", status)
		}
	})
	t.Run("new job error", func(t *testing.T) {
		bccEnv(t)
		bccDocker(t, bccComposeGoodScript)
		bccExec(t, "CREATE TRIGGER bcc_no_jobs BEFORE INSERT ON jobs BEGIN SELECT RAISE(FAIL, 'blocked'); END")
		status, _ := bccBegin(t, composeRequest{Name: "app", YAML: "services: {}"})
		if status != http.StatusInternalServerError {
			t.Fatalf("status = %d", status)
		}
	})
}

func TestBCCBeginComposeDeploymentSuccess(t *testing.T) {
	bccEnv(t)
	bccDocker(t, bccComposeGoodScript)
	status, body := bccBegin(t, composeRequest{Name: "bccok", YAML: "services:\n  app:\n    image: nginx:alpine", Environment: "KEY=1", Override: "services: {}"})
	if status != http.StatusAccepted {
		t.Fatalf("status = %d body = %#v", status, body)
	}
	item := bccWaitJobStatus(t, bccStartJob(t, body), "succeeded")
	if item.Step != "部署完成" || item.Project != "bccok" {
		t.Fatalf("job = %+v", item)
	}
	yaml, err := projectYAML("bccok")
	if err != nil || !strings.Contains(yaml, "nginx:alpine") {
		t.Fatalf("yaml = %q, %v", yaml, err)
	}
}

func TestBCCBeginComposeDeploymentWorkerFailures(t *testing.T) {
	t.Run("cancel before lock acquired", func(t *testing.T) {
		bccEnv(t)
		bccDocker(t, bccComposeGoodScript)
		unlock := lockComposeProject("cancelapp")
		status, body := bccBegin(t, composeRequest{Name: "cancelapp", YAML: "services: {}"})
		if status != http.StatusAccepted {
			unlock()
			t.Fatalf("status = %d", status)
		}
		id := bccStartJob(t, body)
		value, ok := deployCancels.Load(id)
		if !ok {
			unlock()
			t.Fatal("missing cancel entry")
		}
		value.(context.CancelFunc)()
		unlock()
		item := bccWaitJobStatus(t, id, "failed")
		if item.Step != "部署已取消" {
			t.Fatalf("job = %+v", item)
		}
	})
	t.Run("project created after preflight", func(t *testing.T) {
		bccEnv(t)
		bccDocker(t, bccComposeGoodScript)
		unlock := lockComposeProject("createdapp")
		status, body := bccBegin(t, composeRequest{Name: "createdapp", YAML: "services: {}"})
		if status != http.StatusAccepted {
			unlock()
			t.Fatalf("status = %d", status)
		}
		id := bccStartJob(t, body)
		if err := saveProject("createdapp", "services: {}"); err != nil {
			unlock()
			t.Fatal(err)
		}
		unlock()
		item := bccWaitJobStatus(t, id, "failed")
		if !strings.Contains(item.Step, "项目已存在") {
			t.Fatalf("job = %+v", item)
		}
	})
	t.Run("project deleted after preflight", func(t *testing.T) {
		bccEnv(t)
		bccDocker(t, bccComposeGoodScript)
		if err := saveProject("deletedapp", "services: {}"); err != nil {
			t.Fatal(err)
		}
		unlock := lockComposeProject("deletedapp")
		status, body := bccBegin(t, composeRequest{Name: "deletedapp", YAML: "services: {}", Confirm: true, Replace: true})
		if status != http.StatusAccepted {
			unlock()
			t.Fatalf("status = %d", status)
		}
		id := bccStartJob(t, body)
		if _, err := database(); err != nil {
			unlock()
			t.Fatal(err)
		}
		db, _ := database()
		if _, err := db.Exec("DELETE FROM projects WHERE name='deletedapp'"); err != nil {
			unlock()
			t.Fatal(err)
		}
		unlock()
		item := bccWaitJobStatus(t, id, "failed")
		if item.Step != "项目已删除" {
			t.Fatalf("job = %+v", item)
		}
	})
	t.Run("managed project lookup error in worker", func(t *testing.T) {
		bccEnv(t)
		bccDocker(t, bccComposeGoodScript)
		unlock := lockComposeProject("lookupapp")
		status, body := bccBegin(t, composeRequest{Name: "lookupapp", YAML: "services: {}"})
		if status != http.StatusAccepted {
			unlock()
			t.Fatalf("status = %d", status)
		}
		id := bccStartJob(t, body)
		if _, err := database(); err != nil {
			unlock()
			t.Fatal(err)
		}
		db, _ := database()
		if _, err := db.Exec("DROP TABLE projects"); err != nil {
			unlock()
			t.Fatal(err)
		}
		unlock()
		item := bccWaitJobStatus(t, id, "failed")
		if item.Step != "读取项目状态失败" {
			t.Fatalf("job = %+v", item)
		}
	})
	t.Run("previous yaml lookup error in worker", func(t *testing.T) {
		bccEnv(t)
		bccDocker(t, bccComposeGoodScript)
		if err := saveProject("prevapp", "services: {}"); err != nil {
			t.Fatal(err)
		}
		unlock := lockComposeProject("prevapp")
		status, body := bccBegin(t, composeRequest{Name: "prevapp", YAML: "services: {}", Confirm: true, Replace: true})
		if status != http.StatusAccepted {
			unlock()
			t.Fatalf("status = %d", status)
		}
		id := bccStartJob(t, body)
		if _, err := database(); err != nil {
			unlock()
			t.Fatal(err)
		}
		db, _ := database()
		if _, err := db.Exec("DROP TABLE projects; CREATE VIEW projects AS SELECT 'prevapp' AS name, 'services: {}' AS yaml"); err != nil {
			unlock()
			t.Fatal(err)
		}
		unlock()
		item := bccWaitJobStatus(t, id, "failed")
		if item.Step != "读取原项目配置失败" {
			t.Fatalf("job = %+v", item)
		}
	})
	t.Run("persist running state failure", func(t *testing.T) {
		bccEnv(t)
		bccDocker(t, bccComposeGoodScript)
		bccExec(t, "CREATE TRIGGER bcc_running BEFORE UPDATE ON jobs WHEN NEW.step='校验并启动 Compose' BEGIN SELECT RAISE(FAIL, 'blocked'); END")
		status, body := bccBegin(t, composeRequest{Name: "runfail", YAML: "services: {}"})
		if status != http.StatusAccepted {
			t.Fatalf("status = %d", status)
		}
		id := bccStartJob(t, body)
		bccWaitDeployGone(t, id)
		item, ok := getJob(id)
		if !ok || item.Status != "queued" {
			t.Fatalf("job = %+v, %v", item, ok)
		}
	})
	t.Run("deploy failure new project", func(t *testing.T) {
		bccEnv(t)
		bccDocker(t, `case " $* " in
  *' config --format json '*) echo '{"services":{"app":{"image":"nginx:alpine"}}}' ;;
  *' up -d '*) echo deployfail >&2; exit 1 ;;
esac
exit 0
`)
		status, body := bccBegin(t, composeRequest{Name: "failnew", YAML: "services: {}"})
		if status != http.StatusAccepted {
			t.Fatalf("status = %d", status)
		}
		id := bccStartJob(t, body)
		item := bccWaitJobStatus(t, id, "failed")
		if item.Step != "部署失败" {
			t.Fatalf("job = %+v", item)
		}
		if exists, err := managedProjectExists("failnew"); err != nil || exists {
			t.Fatalf("project should not be saved: %v %v", exists, err)
		}
	})
	t.Run("deploy failure restores previous project", func(t *testing.T) {
		bccEnv(t)
		if err := saveProject("keepold", "services:\n  app:\n    image: old"); err != nil {
			t.Fatal(err)
		}
		bccDocker(t, `case " $* " in
  *' config --format json '*) echo '{"services":{"app":{"image":"nginx:alpine"}}}'; exit 0 ;;
  *' ps --all --format json '*) echo '{"Service":"app","State":"running"}'; exit 0 ;;
esac
prev=""
for a in "$@"; do
  if [ "$prev" = "-f" ] && [ -f "$a" ] && grep -q newbad "$a"; then
    case " $* " in
      *' up '*) echo deployfail >&2; exit 1 ;;
    esac
  fi
  prev="$a"
done
exit 0
`)
		status, body := bccBegin(t, composeRequest{Name: "keepold", YAML: "services:\n  app:\n    image: newbad", Confirm: true, Replace: true})
		if status != http.StatusAccepted {
			t.Fatalf("status = %d", status)
		}
		id := bccStartJob(t, body)
		item := bccWaitJobStatus(t, id, "failed")
		if item.Step != "部署失败" || item.Error == "" {
			t.Fatalf("job = %+v", item)
		}
		yaml, err := projectYAML("keepold")
		if err != nil || !strings.Contains(yaml, "image: old") {
			t.Fatalf("previous project changed: %q, %v", yaml, err)
		}
	})
	t.Run("deploy failure and persist failure", func(t *testing.T) {
		bccEnv(t)
		bccDocker(t, `case " $* " in
  *' config --format json '*) echo '{"services":{"app":{"image":"nginx:alpine"}}}' ;;
  *' up -d '*) exit 1 ;;
esac
exit 0
`)
		bccExec(t, "CREATE TRIGGER bcc_fail_step BEFORE UPDATE ON jobs WHEN NEW.step='部署失败' BEGIN SELECT RAISE(FAIL, 'blocked'); END")
		status, body := bccBegin(t, composeRequest{Name: "failpersist", YAML: "services: {}"})
		if status != http.StatusAccepted {
			t.Fatalf("status = %d", status)
		}
		id := bccStartJob(t, body)
		bccWaitDeployGone(t, id)
	})
	t.Run("log persist failure cancels deployment", func(t *testing.T) {
		bccEnv(t)
		bccDocker(t, bccComposeGoodScript)
		bccExec(t, "CREATE TRIGGER bcc_logs BEFORE UPDATE OF logs ON jobs BEGIN SELECT RAISE(FAIL, 'log blocked'); END")
		status, body := bccBegin(t, composeRequest{Name: "logfail", YAML: "services: {}"})
		if status != http.StatusAccepted {
			t.Fatalf("status = %d", status)
		}
		id := bccStartJob(t, body)
		item := bccWaitJobStatus(t, id, "failed")
		if !strings.Contains(item.Error, "保存部署日志失败") {
			t.Fatalf("job = %+v", item)
		}
	})
	t.Run("save project config failure and persist failure", func(t *testing.T) {
		bccEnv(t)
		bccDocker(t, bccComposeGoodScript)
		bccExec(t, "CREATE TRIGGER bcc_steps BEFORE UPDATE ON jobs WHEN NEW.step IN ('保存项目配置','保存任务状态失败') BEGIN SELECT RAISE(FAIL, 'blocked'); END")
		status, body := bccBegin(t, composeRequest{Name: "stepfail", YAML: "services: {}"})
		if status != http.StatusAccepted {
			t.Fatalf("status = %d", status)
		}
		id := bccStartJob(t, body)
		bccWaitDeployGone(t, id)
		item, _ := getJob(id)
		if item == nil || item.Status != "running" {
			t.Fatalf("job = %+v", item)
		}
	})
	t.Run("finish deployment failure and persist failure", func(t *testing.T) {
		bccEnv(t)
		bccDocker(t, bccComposeGoodScript)
		bccExec(t, "CREATE TRIGGER bcc_projects BEFORE INSERT ON projects BEGIN SELECT RAISE(FAIL, 'blocked'); END")
		bccExec(t, "CREATE TRIGGER bcc_finish BEFORE UPDATE ON jobs WHEN NEW.step='项目保存失败' BEGIN SELECT RAISE(FAIL, 'blocked'); END")
		status, body := bccBegin(t, composeRequest{Name: "finishfail", YAML: "services: {}"})
		if status != http.StatusAccepted {
			t.Fatalf("status = %d", status)
		}
		id := bccStartJob(t, body)
		bccWaitDeployGone(t, id)
	})
}

func TestBCCImportAndDeleteComposeEdges(t *testing.T) {
	t.Run("import invalid name", func(t *testing.T) {
		bccEnv(t)
		if _, status, err := importComposeProject(composeRequest{Name: "../bad", YAML: "services: {}"}); status != http.StatusBadRequest || err == nil {
			t.Fatalf("status = %d err = %v", status, err)
		}
	})
	t.Run("import exists and success", func(t *testing.T) {
		bccEnv(t)
		bccDocker(t, bccComposeGoodScript)
		if err := saveProject("taken", "services: {}"); err != nil {
			t.Fatal(err)
		}
		if _, status, err := importComposeProject(composeRequest{Name: "taken", YAML: "services: {}"}); status != http.StatusConflict || err == nil {
			t.Fatalf("status = %d err = %v", status, err)
		}
		proj, status, err := importComposeProject(composeRequest{Name: "imported", YAML: "services: {app: {image: nginx:alpine}}"})
		if err != nil || status != http.StatusCreated || !proj.ImportedOnly {
			t.Fatalf("proj = %+v status = %d err = %v", proj, status, err)
		}
	})
	t.Run("import database error before normalize", func(t *testing.T) {
		dir := bccEnv(t)
		file := filepath.Join(dir, "blocked")
		bccWriteFileBytes(t, file, []byte("x"))
		t.Setenv("DOCKDOG_DATA_DIR", file)
		if _, status, err := importComposeProject(composeRequest{Name: "app", YAML: "services: {}"}); status != http.StatusInternalServerError || err == nil {
			t.Fatalf("status = %d err = %v", status, err)
		}
	})
	t.Run("import normalize error", func(t *testing.T) {
		bccEnv(t)
		bccDocker(t, "exit 1\n")
		if _, status, err := importComposeProject(composeRequest{Name: "app", YAML: "services: {}"}); status != http.StatusBadRequest || err == nil {
			t.Fatalf("status = %d err = %v", status, err)
		}
	})
	t.Run("import database error after normalize", func(t *testing.T) {
		bccEnv(t)
		bccDocker(t, `mv "$DOCKDOG_DATA_DIR" "$DOCKDOG_DATA_DIR.moved"; printf x > "$DOCKDOG_DATA_DIR"; echo '{"services":{}}'
`)
		if _, status, err := importComposeProject(composeRequest{Name: "app", YAML: "services: {}"}); status != http.StatusInternalServerError || err == nil {
			t.Fatalf("status = %d err = %v", status, err)
		}
	})
	t.Run("import insert error and ignored insert", func(t *testing.T) {
		bccEnv(t)
		bccDocker(t, bccComposeGoodScript)
		bccExec(t, "CREATE TRIGGER bcc_import_fail BEFORE INSERT ON projects BEGIN SELECT RAISE(FAIL, 'blocked'); END")
		if _, status, err := importComposeProject(composeRequest{Name: "failins", YAML: "services: {}"}); status != http.StatusInternalServerError || err == nil {
			t.Fatalf("status = %d err = %v", status, err)
		}
		bccExec(t, "DROP TRIGGER bcc_import_fail; CREATE TRIGGER bcc_import_ignore BEFORE INSERT ON projects BEGIN SELECT RAISE(IGNORE); END")
		if _, status, err := importComposeProject(composeRequest{Name: "ignored", YAML: "services: {}"}); status != http.StatusConflict || err == nil {
			t.Fatalf("status = %d err = %v", status, err)
		}
	})
	t.Run("delete branches", func(t *testing.T) {
		bccEnv(t)
		bccDocker(t, bccComposeGoodScript)
		if status, err := deleteImportedComposeProject("../bad"); status != http.StatusBadRequest || err == nil {
			t.Fatalf("status = %d err = %v", status, err)
		}
		if status, err := deleteImportedComposeProject("missing"); status != http.StatusNotFound || err == nil {
			t.Fatalf("status = %d err = %v", status, err)
		}
		if err := saveProject("deployed", "services: {}"); err != nil {
			t.Fatal(err)
		}
		if status, err := deleteImportedComposeProject("deployed"); status != http.StatusConflict || err == nil {
			t.Fatalf("status = %d err = %v", status, err)
		}
		if _, _, err := importComposeProject(composeRequest{Name: "draft", YAML: "services: {}"}); err != nil {
			t.Fatal(err)
		}
		bccExec(t, "CREATE TRIGGER bcc_del_fail BEFORE DELETE ON projects BEGIN SELECT RAISE(FAIL, 'blocked'); END")
		if status, err := deleteImportedComposeProject("draft"); status != http.StatusInternalServerError || err == nil {
			t.Fatalf("status = %d err = %v", status, err)
		}
		bccExec(t, "DROP TRIGGER bcc_del_fail")
		if status, err := deleteImportedComposeProject("draft"); status != http.StatusOK || err != nil {
			t.Fatalf("status = %d err = %v", status, err)
		}
	})
	t.Run("delete database error", func(t *testing.T) {
		dir := bccEnv(t)
		file := filepath.Join(dir, "blocked")
		bccWriteFileBytes(t, file, []byte("x"))
		t.Setenv("DOCKDOG_DATA_DIR", file)
		if status, err := deleteImportedComposeProject("app"); status != http.StatusInternalServerError || err == nil {
			t.Fatalf("status = %d err = %v", status, err)
		}
	})
	t.Run("previous deployed yaml branches", func(t *testing.T) {
		bccEnv(t)
		if err := saveProject("oldapp", "services:\n  app:\n    image: old"); err != nil {
			t.Fatal(err)
		}
		if yaml, err := previousDeployedYAML("oldapp"); err != nil || !strings.Contains(yaml, "image: old") {
			t.Fatalf("yaml = %q err = %v", yaml, err)
		}
		if _, err := previousDeployedYAML("missing"); err == nil {
			t.Fatal("expected missing row error")
		}
		dir := bccEnv(t)
		file := filepath.Join(dir, "blocked")
		bccWriteFileBytes(t, file, []byte("x"))
		t.Setenv("DOCKDOG_DATA_DIR", file)
		if _, err := previousDeployedYAML("oldapp"); err == nil {
			t.Fatal("expected database error")
		}
	})
}

func TestBCCRemoveComposeProjectEdges(t *testing.T) {
	t.Run("validation and missing project", func(t *testing.T) {
		bccEnv(t)
		if err := removeComposeProject("../bad", false); err == nil || !strings.Contains(err.Error(), "项目名称无效") {
			t.Fatalf("err = %v", err)
		}
		if err := removeComposeProject("missing", false); err == nil || !strings.Contains(err.Error(), "项目不存在") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("config lookup error", func(t *testing.T) {
		bccEnv(t)
		if err := saveProject("cfgapp", "services: {}"); err != nil {
			t.Fatal(err)
		}
		if _, err := database(); err != nil {
			t.Fatal(err)
		}
		db, _ := database()
		if _, err := db.Exec("DROP TABLE projects; CREATE VIEW projects AS SELECT 'cfgapp' AS name, 'services: {}' AS yaml"); err != nil {
			t.Fatal(err)
		}
		if err := removeComposeProject("cfgapp", false); err == nil {
			t.Fatal("expected projectComposeConfig error")
		}
	})
	t.Run("project directory error", func(t *testing.T) {
		dir := bccEnv(t)
		if err := saveProject("direrr", "services: {}"); err != nil {
			t.Fatal(err)
		}
		bccWriteFileBytes(t, filepath.Join(dir, "projects", "direrr"), []byte("file"))
		if err := removeComposeProject("direrr", false); err == nil {
			t.Fatal("expected ensureComposeProjectDir error")
		}
	})
	t.Run("env file write error", func(t *testing.T) {
		dir := bccEnv(t)
		if err := saveProject("enverr", "services: {}"); err != nil {
			t.Fatal(err)
		}
		envDir := filepath.Join(dir, "projects", "enverr", ".env")
		bccWriteFileBytes(t, filepath.Join(envDir, "child"), []byte("x"))
		if err := removeComposeProject("enverr", false); err == nil {
			t.Fatal("expected env write error")
		}
	})
	t.Run("override file write error", func(t *testing.T) {
		dir := bccEnv(t)
		if err := saveProject("ovrerr", "services: {}", "", "services: {}"); err != nil {
			t.Fatal(err)
		}
		ovrDir := filepath.Join(dir, "projects", "ovrerr", "compose.override.yml")
		if err := os.MkdirAll(ovrDir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := removeComposeProject("ovrerr", false); err == nil {
			t.Fatal("expected override write error")
		}
	})
	t.Run("compose file write error", func(t *testing.T) {
		dir := bccEnv(t)
		if err := saveProject("ymlwrite", "services: {}"); err != nil {
			t.Fatal(err)
		}
		bccDocker(t, bccComposeGoodScript)
		ymlDir := filepath.Join(dir, "projects", "ymlwrite", "compose.yml")
		if err := os.MkdirAll(ymlDir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := removeComposeProject("ymlwrite", false); err == nil {
			t.Fatal("expected compose.yml write error")
		}
	})
	t.Run("down failure", func(t *testing.T) {
		bccEnv(t)
		if err := saveProject("downfail", "services: {}"); err != nil {
			t.Fatal(err)
		}
		bccDocker(t, "exit 1\n")
		if err := removeComposeProject("downfail", false); err == nil || !strings.Contains(err.Error(), "停止并移除") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("delete record failure", func(t *testing.T) {
		bccEnv(t)
		if err := saveProject("dbfail", "services: {}"); err != nil {
			t.Fatal(err)
		}
		bccDocker(t, bccComposeGoodScript)
		bccExec(t, "CREATE TRIGGER bcc_del_record BEFORE DELETE ON projects BEGIN SELECT RAISE(FAIL, 'blocked'); END")
		if err := removeComposeProject("dbfail", false); err == nil || !strings.Contains(err.Error(), "删除项目记录失败") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("cleanup file failure", func(t *testing.T) {
		dir := bccEnv(t)
		if err := saveProject("cleanfail", "services: {}"); err != nil {
			t.Fatal(err)
		}
		projectDirPath := filepath.Join(dir, "projects", "cleanfail")
		script := fmt.Sprintf(`if echo " $* " | grep -q " down "; then
  rm -f %q/.env
  mkdir -p %q/.env/sub
  echo x > %q/.env/sub/x
fi
exit 0
`, projectDirPath, projectDirPath, projectDirPath)
		bccDocker(t, script)
		if err := removeComposeProject("cleanfail", false); err == nil || !strings.Contains(err.Error(), "清理配置文件失败") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("success with override and volumes", func(t *testing.T) {
		dir := bccEnv(t)
		if err := saveProject("remok1", "services: {}", "KEY=1", "services: {}"); err != nil {
			t.Fatal(err)
		}
		bccDocker(t, bccComposeGoodScript)
		if err := removeComposeProject("remok1", true); err != nil {
			t.Fatal(err)
		}
		if exists, err := managedProjectExists("remok1"); err != nil || exists {
			t.Fatalf("project still exists: %v %v", exists, err)
		}
		if _, err := os.Stat(filepath.Join(dir, "projects", "remok1")); !os.IsNotExist(err) {
			t.Fatalf("project dir should be removed: %v", err)
		}
		if err := saveProject("remok2", "services: {}"); err != nil {
			t.Fatal(err)
		}
		if err := removeComposeProject("remok2", false); err != nil {
			t.Fatal(err)
		}
	})
}
