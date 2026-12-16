package db

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	// DefaultBackupKeep is the number of daily automatic SQLite snapshots retained in DATA_DIR/backups.
	DefaultBackupKeep = 14
	// DefaultBackupInterval is how often automatic backups run.
	DefaultBackupInterval = 24 * time.Hour
	backupPrefix          = "finn-kirjanpito-"
	backupSuffix          = ".db"
)

// BackupFile describes a snapshot stored in DATA_DIR/backups.
type BackupFile struct {
	Name    string
	Path    string
	Size    int64
	ModTime time.Time
}

type backupManifest struct {
	CreatedAt  string              `json:"created_at"`
	AppVersion string              `json:"app_version"`
	Database   string              `json:"database"`
	Files      []backupManifestRef `json:"files"`
}

type backupManifestRef struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// BackupSnapshot creates a consistent, WAL-safe SQLite snapshot at destPath using VACUUM INTO.
func BackupSnapshot(ctx context.Context, sqlDB *sql.DB, destPath string) error {
	if strings.TrimSpace(destPath) == "" {
		return errors.New("destination path is required")
	}
	absDest, err := filepath.Abs(destPath)
	if err != nil {
		return fmt.Errorf("resolve backup destination: %w", err)
	}
	dir := filepath.Dir(absDest)
	if mkErr := os.MkdirAll(dir, 0o750); mkErr != nil {
		return fmt.Errorf("create backup directory: %w", mkErr)
	}

	// VACUUM INTO requires a nonexistent target file.
	tmpFile, err := os.CreateTemp(dir, ".vacuum-tmp-*.db")
	if err != nil {
		return fmt.Errorf("reserve temp backup path: %w", err)
	}
	tmpPath := tmpFile.Name()
	_ = tmpFile.Close()
	_ = os.Remove(tmpPath)

	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, vacErr := sqlDB.ExecContext(ctx, `VACUUM INTO ?`, tmpPath); vacErr != nil {
		return fmt.Errorf("vacuum into snapshot: %w", vacErr)
	}

	if chmodErr := os.Chmod(tmpPath, 0o600); chmodErr != nil {
		return fmt.Errorf("chmod backup snapshot: %w", chmodErr)
	}
	if renErr := os.Rename(tmpPath, absDest); renErr != nil {
		return fmt.Errorf("finalize backup snapshot: %w", renErr)
	}
	cleanup = false
	return nil
}

// VerifyIntegrity opens a SQLite database file read-only and verifies PRAGMA integrity_check returns "ok".
func VerifyIntegrity(ctx context.Context, dbPath string) error {
	q := url.Values{}
	q.Add("mode", "ro")
	dsn := (&url.URL{
		Scheme:   "file",
		Path:     dbPath,
		RawQuery: q.Encode(),
	}).String()

	checkDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		return fmt.Errorf("open backup for integrity check: %w", err)
	}
	defer func() { _ = checkDB.Close() }()

	var res string
	if err := checkDB.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&res); err != nil {
		return fmt.Errorf("run integrity_check: %w", err)
	}
	if res != "ok" {
		return fmt.Errorf("sqlite integrity_check failed: %s", res)
	}
	return nil
}

// WriteBackupZip writes a ZIP archive containing a consistent SQLite snapshot (finn-kirjanpito.db),
// uploaded files, assistant memory and attachments, and a manifest.json index.
// The settings encryption key is deliberately excluded.
func WriteBackupZip(ctx context.Context, sqlDB *sql.DB, dataDir, appVersion string, w io.Writer) (retErr error) {
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		return fmt.Errorf("create data directory for backup: %w", err)
	}
	tmpDir, err := os.MkdirTemp(dataDir, ".fk-backup-zip-*")
	if err != nil {
		return fmt.Errorf("create temp zip dir: %w", err)
	}
	defer func() {
		if cleanupErr := os.RemoveAll(tmpDir); cleanupErr != nil && retErr == nil {
			retErr = fmt.Errorf("remove temporary backup directory: %w", cleanupErr)
		}
	}()

	snapPath := filepath.Join(tmpDir, "finn-kirjanpito.db")
	if snapErr := BackupSnapshot(ctx, sqlDB, snapPath); snapErr != nil {
		return snapErr
	}

	zw := zip.NewWriter(w)
	if addErr := addFileToZip(zw, snapPath, "finn-kirjanpito.db"); addErr != nil {
		_ = zw.Close()
		return addErr
	}

	manifest := backupManifest{
		CreatedAt:  time.Now().UTC().Format(time.RFC3339),
		AppVersion: appVersion,
		Database:   "finn-kirjanpito.db",
	}

	for _, directory := range []string{"files", "memory", "agent_files"} {
		filesRoot := filepath.Join(dataDir, directory)
		info, statErr := os.Lstat(filesRoot)
		if errors.Is(statErr, os.ErrNotExist) {
			continue
		}
		if statErr != nil {
			_ = zw.Close()
			return fmt.Errorf("stat backup directory %s: %w", directory, statErr)
		}
		if !info.IsDir() {
			_ = zw.Close()
			return fmt.Errorf("invalid backup directory %s", directory)
		}
		var relPaths []string
		err = filepath.WalkDir(filesRoot, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if directory != "files" && strings.HasPrefix(d.Name(), ".") {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				return nil
			}
			if !d.Type().IsRegular() {
				return fmt.Errorf("unsupported file type: %s", path)
			}
			rel, relErr := filepath.Rel(filesRoot, path)
			if relErr != nil {
				return relErr
			}
			relPaths = append(relPaths, rel)
			return nil
		})
		if err != nil {
			_ = zw.Close()
			return fmt.Errorf("walk files dir: %w", err)
		}
		sort.Strings(relPaths)
		for _, rel := range relPaths {
			src := filepath.Join(filesRoot, rel)
			zipName := filepath.ToSlash(filepath.Join(directory, rel))
			ref, addErr := addFileWithHashToZip(zw, src, zipName)
			if addErr != nil {
				_ = zw.Close()
				return addErr
			}
			manifest.Files = append(manifest.Files, ref)
		}
	}

	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		_ = zw.Close()
		return fmt.Errorf("marshal backup manifest: %w", err)
	}
	mw, err := zw.Create("manifest.json")
	if err != nil {
		_ = zw.Close()
		return fmt.Errorf("create manifest entry: %w", err)
	}
	if _, err := mw.Write(manifestBytes); err != nil {
		_ = zw.Close()
		return fmt.Errorf("write manifest entry: %w", err)
	}

	if err := zw.Close(); err != nil {
		return fmt.Errorf("close backup zip: %w", err)
	}
	return nil
}

func addFileToZip(zw *zip.Writer, srcPath, zipName string) error {
	f, err := os.Open(srcPath)
	if err != nil {
		return fmt.Errorf("open %s: %w", srcPath, err)
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("stat %s: %w", srcPath, err)
	}
	hdr, err := zip.FileInfoHeader(info)
	if err != nil {
		return fmt.Errorf("zip header %s: %w", zipName, err)
	}
	hdr.Name = zipName
	hdr.Method = zip.Deflate

	entryW, err := zw.CreateHeader(hdr)
	if err != nil {
		return fmt.Errorf("create zip entry %s: %w", zipName, err)
	}
	if _, err := io.Copy(entryW, f); err != nil {
		return fmt.Errorf("copy zip entry %s: %w", zipName, err)
	}
	return nil
}

func addFileWithHashToZip(zw *zip.Writer, srcPath, zipName string) (backupManifestRef, error) {
	f, err := os.Open(srcPath)
	if err != nil {
		return backupManifestRef{}, fmt.Errorf("open %s: %w", srcPath, err)
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return backupManifestRef{}, fmt.Errorf("stat %s: %w", srcPath, err)
	}
	hdr, err := zip.FileInfoHeader(info)
	if err != nil {
		return backupManifestRef{}, fmt.Errorf("zip header %s: %w", zipName, err)
	}
	hdr.Name = zipName
	hdr.Method = zip.Deflate

	entryW, err := zw.CreateHeader(hdr)
	if err != nil {
		return backupManifestRef{}, fmt.Errorf("create zip entry %s: %w", zipName, err)
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(entryW, h), f)
	if err != nil {
		return backupManifestRef{}, fmt.Errorf("copy zip entry %s: %w", zipName, err)
	}
	return backupManifestRef{
		Path:   zipName,
		Size:   n,
		SHA256: hex.EncodeToString(h.Sum(nil)),
	}, nil
}

// ListBackups returns all automatic backup files in backupsDir sorted newest first.
func ListBackups(backupsDir string) ([]BackupFile, error) {
	entries, err := os.ReadDir(backupsDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read backups dir: %w", err)
	}

	var out []BackupFile
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasPrefix(name, backupPrefix) || !strings.HasSuffix(name, backupSuffix) {
			continue
		}
		info, infoErr := e.Info()
		if infoErr != nil {
			continue
		}
		out = append(out, BackupFile{
			Name:    name,
			Path:    filepath.Join(backupsDir, name),
			Size:    info.Size(),
			ModTime: info.ModTime().UTC(),
		})
	}

	sort.Slice(out, func(i, j int) bool {
		if !out[i].ModTime.Equal(out[j].ModTime) {
			return out[i].ModTime.After(out[j].ModTime)
		}
		return out[i].Name > out[j].Name
	})
	return out, nil
}

// PruneBackups deletes the oldest automatic backups in backupsDir so at most keep remain.
func PruneBackups(backupsDir string, keep int) error {
	if keep <= 0 {
		return nil
	}
	files, err := ListBackups(backupsDir)
	if err != nil {
		return err
	}
	for i := keep; i < len(files); i++ {
		if rmErr := os.Remove(files[i].Path); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			return fmt.Errorf("prune old backup %s: %w", files[i].Name, rmErr)
		}
	}
	return nil
}

// RunBackupNow creates a new timestamped snapshot in DATA_DIR/backups and prunes old snapshots.
func RunBackupNow(ctx context.Context, sqlDB *sql.DB, dataDir string, keep int, now time.Time) (string, error) {
	backupsDir := filepath.Join(dataDir, "backups")
	filename := fmt.Sprintf("%s%s%s", backupPrefix, now.UTC().Format("20060102-150405"), backupSuffix)
	dest := filepath.Join(backupsDir, filename)
	if _, err := os.Stat(dest); err == nil {
		// Avoid collision if called twice in the same second.
		dest = filepath.Join(backupsDir, fmt.Sprintf("%s%s-%09d%s", backupPrefix, now.UTC().Format("20060102-150405"), now.UTC().Nanosecond(), backupSuffix))
	}
	if err := BackupSnapshot(ctx, sqlDB, dest); err != nil {
		return "", err
	}
	if err := PruneBackups(backupsDir, keep); err != nil {
		return dest, err
	}
	return dest, nil
}

// RunBackupIfDue creates a new snapshot in DATA_DIR/backups if none exists or the newest is at least maxAge old.
func RunBackupIfDue(ctx context.Context, sqlDB *sql.DB, dataDir string, maxAge time.Duration, keep int, now time.Time) (bool, string, error) {
	backupsDir := filepath.Join(dataDir, "backups")
	existing, err := ListBackups(backupsDir)
	if err != nil {
		return false, "", err
	}
	if len(existing) > 0 && now.Sub(existing[0].ModTime) < maxAge {
		return false, "", nil
	}
	path, err := RunBackupNow(ctx, sqlDB, dataDir, keep, now)
	if err != nil {
		return false, "", err
	}
	return true, path, nil
}

// StartDailyBackupLoop runs an immediate backup check (creating one if missing or >24h old)
// and launches a background goroutine that repeats every 24h until ctx is cancelled.
func StartDailyBackupLoop(ctx context.Context, sqlDB *sql.DB, dataDir string) {
	runCheck := func() {
		bctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		created, path, err := RunBackupIfDue(bctx, sqlDB, dataDir, DefaultBackupInterval, DefaultBackupKeep, time.Now().UTC())
		if err != nil {
			slog.Error("automatic backup failed", "error", err)
			return
		}
		if created {
			slog.Info("automatic backup created", "path", filepath.Base(path))
		}
	}

	runCheck()

	go func() {
		ticker := time.NewTicker(DefaultBackupInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				runCheck()
			}
		}
	}()
}
