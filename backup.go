package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

type volumeBackup struct {
	ID        string    `json:"id"`
	Kind      string    `json:"kind"`
	Volume    string    `json:"volume"`
	Size      int64     `json:"size"`
	SHA256    string    `json:"sha256"`
	Encrypted bool      `json:"encrypted"`
	CreatedAt time.Time `json:"createdAt"`
}

func backupsDir() string { return filepath.Join(dataDir(), "backups") }

var volumeNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)
var backupTargetLocks sync.Map

var backupCipherMagic = []byte("DDBAK001")

const backupCipherChunkSize = 64 * 1024

func lockBackupTarget(kind, target string) func() {
	value, _ := backupTargetLocks.LoadOrStore(kind+"\x00"+target, &sync.Mutex{})
	lock := value.(*sync.Mutex)
	lock.Lock()
	return lock.Unlock
}

func pruneBackups(kind, target string, keep int) error {
	if keep < 1 || keep > 100 {
		return fmt.Errorf("备份保留份数无效")
	}
	db, err := database()
	if err != nil {
		return err
	}
	rows, err := db.Query(`SELECT id FROM volume_backups WHERE kind=? AND volume=? ORDER BY created_at DESC, rowid DESC LIMIT -1 OFFSET ?`, kind, target, keep)
	if err != nil {
		return err
	}
	var old []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		old = append(old, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, id := range old {
		if !validResourceID(id) {
			return fmt.Errorf("备份标识无效: %q", id)
		}
		item, err := getVolumeBackup(id)
		if err != nil {
			return err
		}
		path := backupArchivePath(item)
		stageDir, err := os.MkdirTemp(backupsDir(), ".prune-*")
		if err != nil {
			return err
		}
		stagedPath := filepath.Join(stageDir, filepath.Base(path))
		moved := false
		if err := os.Rename(path, stagedPath); err == nil {
			moved = true
		} else if !os.IsNotExist(err) {
			_ = os.Remove(stageDir)
			return fmt.Errorf("暂存旧备份 %s: %w", id, err)
		}

		restore := func(cause error) error {
			if moved {
				if err := os.Rename(stagedPath, path); err != nil {
					return fmt.Errorf("%v; 恢复旧备份 %s 失败: %w", cause, id, err)
				}
			}
			_ = os.Remove(stageDir)
			return cause
		}
		tx, err := db.Begin()
		if err != nil {
			return restore(err)
		}
		result, err := tx.Exec(`DELETE FROM volume_backups WHERE id=? AND kind=? AND volume=?`, id, kind, target)
		if err == nil {
			var affected int64
			affected, err = result.RowsAffected()
			if err == nil && affected != 1 {
				err = fmt.Errorf("旧备份记录已变化: %s", id)
			}
		}
		if err != nil {
			_ = tx.Rollback()
			return restore(err)
		}
		if err := tx.Commit(); err != nil {
			return restore(err)
		}
		if moved {
			if err := os.Remove(stagedPath); err != nil {
				return restore(fmt.Errorf("删除旧备份 %s: %w", id, err))
			}
		}
		if err := os.Remove(stageDir); err != nil {
			return fmt.Errorf("清理旧备份暂存目录失败: %w", err)
		}
	}
	return nil
}

func verifyBackupArchive(path string) (int64, string, error) {
	file, err := os.Open(path)
	if err != nil {
		return 0, "", err
	}
	defer file.Close()
	hash := sha256.New()
	reader := io.TeeReader(file, hash)
	archive, err := gzip.NewReader(reader)
	if err != nil {
		return 0, "", err
	}
	entries := 0
	for tarReader := tar.NewReader(archive); ; {
		_, err := tarReader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return 0, "", err
		}
		entries++
		if _, err := io.Copy(io.Discard, tarReader); err != nil {
			return 0, "", err
		}
	}
	if entries == 0 {
		return 0, "", fmt.Errorf("备份归档为空")
	}
	if _, err := io.Copy(io.Discard, archive); err != nil {
		return 0, "", err
	}
	if err := archive.Close(); err != nil {
		return 0, "", err
	}
	if _, err := io.Copy(io.Discard, reader); err != nil {
		return 0, "", err
	}
	info, err := file.Stat()
	if err != nil {
		return 0, "", err
	}
	return info.Size(), hex.EncodeToString(hash.Sum(nil)), nil
}

func backupEncryptionKey() []byte {
	secret := strings.TrimSpace(os.Getenv("DOCKDOG_BACKUP_KEY"))
	if secret == "" {
		return nil
	}
	key := sha256.Sum256([]byte(secret))
	return key[:]
}

func backupAEAD(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func backupNonce(prefix []byte, counter uint32) []byte {
	nonce := make([]byte, 12)
	copy(nonce, prefix)
	binary.BigEndian.PutUint32(nonce[8:], counter)
	return nonce
}

func writeBackupFrame(destination io.Writer, aead cipher.AEAD, prefix []byte, counter uint32, final bool, content []byte) error {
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
	if _, err := destination.Write(header[:]); err != nil {
		return err
	}
	_, err := destination.Write(sealed)
	return err
}

func encryptBackupArchive(source io.Reader, destination io.Writer, key []byte) error {
	aead, err := backupAEAD(key)
	if err != nil {
		return err
	}
	prefix := make([]byte, 8)
	if _, err := rand.Read(prefix); err != nil {
		return err
	}
	if _, err := destination.Write(backupCipherMagic); err != nil {
		return err
	}
	if _, err := destination.Write(prefix); err != nil {
		return err
	}
	chunk := make([]byte, backupCipherChunkSize)
	var counter uint32
	for {
		n, readErr := io.ReadFull(source, chunk)
		if n > 0 {
			if err := writeBackupFrame(destination, aead, prefix, counter, false, chunk[:n]); err != nil {
				return err
			}
			counter++
		}
		if readErr == io.EOF || readErr == io.ErrUnexpectedEOF {
			return writeBackupFrame(destination, aead, prefix, counter, true, nil)
		}
		if readErr != nil {
			return readErr
		}
		if counter == 0 {
			return fmt.Errorf("备份归档超出加密分块上限")
		}
	}
}

type backupDecryptReader struct {
	source  io.Reader
	aead    cipher.AEAD
	prefix  []byte
	counter uint32
	buffer  []byte
	done    bool
}

func newBackupDecryptReader(source io.Reader, key []byte) (*backupDecryptReader, error) {
	aead, err := backupAEAD(key)
	if err != nil {
		return nil, err
	}
	header := make([]byte, len(backupCipherMagic)+8)
	if _, err := io.ReadFull(source, header); err != nil || !bytes.Equal(header[:len(backupCipherMagic)], backupCipherMagic) {
		return nil, fmt.Errorf("备份加密头无效")
	}
	return &backupDecryptReader{source: source, aead: aead, prefix: header[len(backupCipherMagic):]}, nil
}

func (r *backupDecryptReader) Read(destination []byte) (int, error) {
	if len(destination) == 0 {
		return 0, nil
	}
	for len(r.buffer) == 0 {
		if r.done {
			return 0, io.EOF
		}
		var frame [4]byte
		if _, err := io.ReadFull(r.source, frame[:]); err != nil {
			return 0, fmt.Errorf("备份加密数据不完整")
		}
		encodedLength := binary.BigEndian.Uint32(frame[:])
		final := encodedLength&(1<<31) != 0
		length := encodedLength &^ (1 << 31)
		if length < uint32(r.aead.Overhead()) || length > backupCipherChunkSize+uint32(r.aead.Overhead()) || final && length != uint32(r.aead.Overhead()) {
			return 0, fmt.Errorf("备份加密分块无效")
		}
		sealed := make([]byte, int(length))
		if _, err := io.ReadFull(r.source, sealed); err != nil {
			return 0, fmt.Errorf("备份加密数据不完整")
		}
		additional := make([]byte, 5)
		binary.BigEndian.PutUint32(additional, r.counter)
		if final {
			additional[4] = 1
		}
		plain, err := r.aead.Open(nil, backupNonce(r.prefix, r.counter), sealed, additional)
		if err != nil {
			return 0, fmt.Errorf("备份解密校验失败")
		}
		if final {
			if len(plain) != 0 {
				return 0, fmt.Errorf("备份结束标记无效")
			}
			var trailing [1]byte
			if n, err := io.ReadFull(r.source, trailing[:]); n != 0 || err != io.EOF {
				return 0, fmt.Errorf("备份加密数据含有多余内容")
			}
			r.done = true
			return 0, io.EOF
		}
		if len(plain) == 0 || r.counter == ^uint32(0) {
			return 0, fmt.Errorf("备份加密分块序号无效")
		}
		r.counter++
		r.buffer = plain
	}
	n := copy(destination, r.buffer)
	r.buffer = r.buffer[n:]
	return n, nil
}

func decryptBackupArchive(source io.Reader, destination io.Writer, key []byte) error {
	reader, err := newBackupDecryptReader(source, key)
	if err != nil {
		return err
	}
	_, err = io.Copy(destination, reader)
	return err
}

func backupArchivePath(item volumeBackup) string {
	extension := ".tar.gz"
	if item.Encrypted {
		extension += ".enc"
	}
	return filepath.Join(backupsDir(), item.ID+extension)
}

func hashBackupFile(filePath string) (int64, string, error) {
	file, err := os.Open(filePath)
	if err != nil {
		return 0, "", err
	}
	defer file.Close()
	hash := sha256.New()
	size, err := io.Copy(hash, file)
	return size, hex.EncodeToString(hash.Sum(nil)), err
}

func storeBackupArchive(plainPath string, item volumeBackup) (volumeBackup, error) {
	storedPath := plainPath
	if key := backupEncryptionKey(); len(key) != 0 {
		encrypted, err := os.CreateTemp(backupsDir(), ".encrypted-*.enc")
		if err != nil {
			return volumeBackup{}, err
		}
		storedPath = encrypted.Name()
		defer os.Remove(storedPath)
		source, err := os.Open(plainPath)
		if err != nil {
			_ = encrypted.Close()
			return volumeBackup{}, err
		}
		if err := encryptBackupArchive(source, encrypted, key); err != nil {
			_ = source.Close()
			_ = encrypted.Close()
			return volumeBackup{}, err
		}
		if err := source.Close(); err != nil {
			_ = encrypted.Close()
			return volumeBackup{}, err
		}
		if err := encrypted.Close(); err != nil {
			return volumeBackup{}, err
		}
		item.Encrypted = true
	}
	var err error
	item.Size, item.SHA256, err = hashBackupFile(storedPath)
	if err != nil {
		return volumeBackup{}, fmt.Errorf("读取备份归档失败: %w", err)
	}
	finalPath := backupArchivePath(item)
	if err := os.Rename(storedPath, finalPath); err != nil {
		return volumeBackup{}, err
	}
	if err := insertVolumeBackup(item); err != nil {
		_ = os.Remove(finalPath)
		return volumeBackup{}, err
	}
	return item, nil
}

func openVerifiedBackup(item volumeBackup) (string, func(), error) {
	archivePath := backupArchivePath(item)
	size, checksum, err := hashBackupFile(archivePath)
	if err != nil || size != item.Size || checksum != item.SHA256 {
		return "", func() {}, fmt.Errorf("备份校验失败")
	}
	if !item.Encrypted {
		if _, _, err := verifyBackupArchive(archivePath); err != nil {
			return "", func() {}, fmt.Errorf("备份归档无效: %w", err)
		}
		return archivePath, func() {}, nil
	}
	key := backupEncryptionKey()
	if len(key) == 0 {
		return "", func() {}, fmt.Errorf("恢复加密备份需要配置 DOCKDOG_BACKUP_KEY")
	}
	source, err := os.Open(archivePath)
	if err != nil {
		return "", func() {}, err
	}
	plain, err := os.CreateTemp(backupsDir(), ".restore-*.tar.gz")
	if err != nil {
		_ = source.Close()
		return "", func() {}, err
	}
	plainPath := plain.Name()
	cleanup := func() { _ = os.Remove(plainPath) }
	if err := decryptBackupArchive(source, plain, key); err != nil {
		_ = source.Close()
		_ = plain.Close()
		cleanup()
		return "", func() {}, err
	}
	if err := source.Close(); err != nil {
		_ = plain.Close()
		cleanup()
		return "", func() {}, err
	}
	if err := plain.Close(); err != nil {
		cleanup()
		return "", func() {}, err
	}
	if _, _, err := verifyBackupArchive(plainPath); err != nil {
		cleanup()
		return "", func() {}, fmt.Errorf("解密后的备份归档无效: %w", err)
	}
	return plainPath, cleanup, nil
}

func validateBackupArchiveForRestore(filePath string) error {
	file, err := os.Open(filePath)
	if err != nil {
		return err
	}
	defer file.Close()
	gz, err := gzip.NewReader(file)
	if err != nil {
		return err
	}
	defer gz.Close()
	links := map[string]bool{}
	for reader := tar.NewReader(gz); ; {
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		name := strings.TrimSuffix(strings.ReplaceAll(header.Name, "\\", "/"), "/")
		clean := path.Clean(name)
		if path.IsAbs(name) || clean == ".." || strings.HasPrefix(clean, "../") {
			return fmt.Errorf("备份包含不安全的路径: %q", header.Name)
		}
		for parent := path.Dir(clean); parent != "." && parent != "/"; parent = path.Dir(parent) {
			if links[parent] {
				return fmt.Errorf("备份在符号链接下包含文件: %q", header.Name)
			}
		}
		switch header.Typeflag {
		case tar.TypeReg, tar.TypeRegA, tar.TypeDir:
		case tar.TypeSymlink:
			link := strings.ReplaceAll(header.Linkname, "\\", "/")
			resolved := path.Clean(path.Join(path.Dir(clean), link))
			if path.IsAbs(link) || resolved == ".." || strings.HasPrefix(resolved, "../") {
				return fmt.Errorf("备份包含不安全的符号链接: %q", header.Name)
			}
			links[clean] = true
		case tar.TypeLink:
			link := path.Clean(strings.ReplaceAll(header.Linkname, "\\", "/"))
			if path.IsAbs(header.Linkname) || link == ".." || strings.HasPrefix(link, "../") || links[link] {
				return fmt.Errorf("备份包含不安全的硬链接: %q", header.Name)
			}
		default:
			return fmt.Errorf("备份包含不支持的文件类型: %q", header.Name)
		}
		if _, err := io.Copy(io.Discard, reader); err != nil {
			return err
		}
	}
	return nil
}

type limitedBuffer struct {
	data []byte
	max  int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	original := len(p)
	remaining := b.max - len(b.data)
	if remaining > 0 {
		if len(p) > remaining {
			p = p[:remaining]
		}
		b.data = append(b.data, p...)
	}
	return original, nil
}

func restoreBackup(id, target string) error {
	if !validResourceID(id) {
		return fmt.Errorf("备份标识无效")
	}
	item, err := getVolumeBackup(id)
	if err != nil {
		return fmt.Errorf("备份不存在")
	}
	archivePath, cleanup, err := openVerifiedBackup(item)
	if err != nil {
		return err
	}
	defer cleanup()
	if err := validateBackupArchiveForRestore(archivePath); err != nil {
		return fmt.Errorf("备份安全校验失败: %w", err)
	}
	switch item.Kind {
	case "volume":
		args := []string{"run", "--rm", "--network", "none", "-i"}
		if target == "" {
			target = item.Volume
		}
		if !volumeNamePattern.MatchString(target) {
			return fmt.Errorf("目标数据卷名称无效")
		}
		if _, err := docker("volume", "inspect", target); err != nil {
			return fmt.Errorf("目标数据卷不存在: %w", err)
		}
		args = append(args, "--mount", "type=volume,source="+target+",target=/target")
		args = append(args, "busybox:1.36", "tar", "-xz", "-C", "/target")
		return streamBackupIntoVolume(archivePath, args)
	case "directory":
		if err := validateBackupDirectory(target); err != nil {
			return err
		}
		resolved, err := filepath.EvalSymlinks(target)
		if err != nil {
			return err
		}
		entries, err := os.ReadDir(resolved)
		if err != nil {
			return err
		}
		if len(entries) != 0 {
			return fmt.Errorf("目录恢复目标必须为空")
		}
		return restoreDirectoryArchive(archivePath, resolved)
	default:
		return fmt.Errorf("备份类型不支持恢复")
	}
}

func streamBackupIntoVolume(archivePath string, args []string) error {
	configDir, cleanup, err := temporaryDockerConfig()
	if err != nil {
		return err
	}
	defer cleanup()
	file, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer file.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Env = append(os.Environ(), "DOCKER_CONFIG="+configDir)
	cmd.Stdin = file
	cmd.Stdout = io.Discard
	stderr := &limitedBuffer{max: 4096}
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("恢复超时")
		}
		return fmt.Errorf("恢复失败: %s", strings.TrimSpace(string(stderr.data)))
	}
	return nil
}

func restoreDirectoryArchive(archivePath, target string) error {
	stage, err := os.MkdirTemp(filepath.Dir(target), ".dockdog-restore-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	file, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer file.Close()
	gz, err := gzip.NewReader(file)
	if err != nil {
		return err
	}
	defer gz.Close()
	directories := map[string]os.FileMode{}
	for reader := tar.NewReader(gz); ; {
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		name := path.Clean(strings.ReplaceAll(header.Name, "\\", "/"))
		if name == "." {
			continue
		}
		archivePath := filepath.Join(stage, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(archivePath), 0700); err != nil {
			return err
		}
		switch header.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(archivePath, 0700); err != nil {
				return err
			}
			directories[archivePath] = os.FileMode(header.Mode & 0777)
		case tar.TypeReg, tar.TypeRegA:
			if header.Size < 0 {
				return fmt.Errorf("归档文件大小无效")
			}
			out, err := os.OpenFile(archivePath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, os.FileMode(header.Mode&0777))
			if err != nil {
				return err
			}
			_, copyErr := io.CopyN(out, reader, header.Size)
			closeErr := out.Close()
			if copyErr != nil {
				return copyErr
			}
			if closeErr != nil {
				return closeErr
			}
		case tar.TypeSymlink:
			if err := os.Symlink(header.Linkname, archivePath); err != nil {
				return err
			}
		case tar.TypeLink:
			link := filepath.Join(stage, filepath.FromSlash(path.Clean(header.Linkname)))
			info, err := os.Lstat(link)
			if err != nil || !info.Mode().IsRegular() {
				return fmt.Errorf("硬链接目标无效: %s", header.Linkname)
			}
			if err := os.Link(link, archivePath); err != nil {
				return err
			}
		}
		if _, err := io.Copy(io.Discard, reader); err != nil {
			return err
		}
	}
	dirs := make([]string, 0, len(directories))
	for name := range directories {
		dirs = append(dirs, name)
	}
	sort.Slice(dirs, func(i, j int) bool { return len(dirs[i]) > len(dirs[j]) })
	for _, name := range dirs {
		if err := os.Chmod(name, directories[name]); err != nil {
			return err
		}
	}
	entries, err := os.ReadDir(stage)
	if err != nil {
		return err
	}
	var moved []string
	for _, entry := range entries {
		from := filepath.Join(stage, entry.Name())
		to := filepath.Join(target, entry.Name())
		if err := os.Rename(from, to); err != nil {
			for _, movedPath := range moved {
				_ = os.Rename(filepath.Join(target, filepath.Base(movedPath)), movedPath)
			}
			return err
		}
		moved = append(moved, from)
	}
	return nil
}

func backupVolume(name string) (volumeBackup, error) {
	if !volumeNamePattern.MatchString(name) {
		return volumeBackup{}, fmt.Errorf("数据卷名称无效")
	}
	if _, err := docker("volume", "inspect", name); err != nil {
		return volumeBackup{}, fmt.Errorf("数据卷不存在: %w", err)
	}
	if err := os.MkdirAll(backupsDir(), 0700); err != nil {
		return volumeBackup{}, err
	}
	if err := os.Chmod(backupsDir(), 0700); err != nil {
		return volumeBackup{}, err
	}
	tmp, err := os.CreateTemp(backupsDir(), ".backup-*.tar.gz")
	if err != nil {
		return volumeBackup{}, err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	configDir, cleanup, err := temporaryDockerConfig()
	if err != nil {
		_ = tmp.Close()
		return volumeBackup{}, err
	}
	defer cleanup()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", "run", "--rm", "--network", "none", "--mount", "type=volume,source="+name+",target=/source,readonly", "busybox:1.36", "tar", "-C", "/source", "-czf", "-", ".")
	cmd.Env = append(os.Environ(), "DOCKER_CONFIG="+configDir)
	cmd.Stdout = tmp
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		_ = tmp.Close()
		return volumeBackup{}, fmt.Errorf("数据卷打包失败: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	if err := tmp.Close(); err != nil {
		return volumeBackup{}, err
	}
	size, checksum, err := verifyBackupArchive(tmpPath)
	if err != nil {
		return volumeBackup{}, fmt.Errorf("备份归档校验失败: %w", err)
	}
	item := volumeBackup{ID: newSession(), Kind: "volume", Volume: name, Size: size, SHA256: checksum, CreatedAt: time.Now().UTC()}
	return storeBackupArchive(tmpPath, item)
}

func validateBackupDirectory(path string) error {
	clean := filepath.Clean(strings.TrimSpace(path))
	if !filepath.IsAbs(clean) || clean != path {
		return fmt.Errorf("目录必须是规范绝对路径")
	}
	info, err := os.Lstat(clean)
	if err != nil || !info.IsDir() {
		return fmt.Errorf("备份目录不存在或不是目录")
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("备份目录不能是符号链接")
	}
	resolved, err := filepath.EvalSymlinks(clean)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(backupsDir(), 0700); err != nil {
		return err
	}
	dataRoot, err := filepath.EvalSymlinks(dataDir())
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(resolved, filepath.Join(dataRoot, "backups"))
	if err != nil {
		return err
	}
	if rel == "." || rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return fmt.Errorf("备份目录不能包含备份输出目录")
	}
	return nil
}

func backupDirectory(path string) (volumeBackup, error) {
	if err := validateBackupDirectory(path); err != nil {
		return volumeBackup{}, err
	}
	clean := path
	tmp, err := os.CreateTemp(backupsDir(), ".backup-*.tar.gz")
	if err != nil {
		return volumeBackup{}, err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	gz := gzip.NewWriter(tmp)
	tarWriter := tar.NewWriter(gz)
	err = filepath.Walk(clean, func(name string, entry os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(clean, name)
		if err != nil {
			return err
		}
		if rel == "." {
			rel = "./"
		}
		link := ""
		if entry.Mode()&os.ModeSymlink != 0 {
			link, err = os.Readlink(name)
			if err != nil {
				return err
			}
		}
		header, err := tar.FileInfoHeader(entry, link)
		if err != nil {
			return err
		}
		header.Name = filepath.ToSlash(rel)
		if err := tarWriter.WriteHeader(header); err != nil {
			return err
		}
		if !entry.Mode().IsRegular() {
			return nil
		}
		file, err := os.Open(name)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(tarWriter, file)
		closeErr := file.Close()
		if copyErr != nil {
			return copyErr
		}
		return closeErr
	})
	if err == nil {
		err = tarWriter.Close()
	}
	if err == nil {
		err = gz.Close()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return volumeBackup{}, fmt.Errorf("目录打包失败: %w", err)
	}
	size, checksum, err := verifyBackupArchive(tmpPath)
	if err != nil {
		return volumeBackup{}, fmt.Errorf("备份归档校验失败: %w", err)
	}
	item := volumeBackup{ID: newSession(), Kind: "directory", Volume: clean, Size: size, SHA256: checksum, CreatedAt: time.Now().UTC()}
	return storeBackupArchive(tmpPath, item)
}
