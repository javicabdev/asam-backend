package services

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/javicabdev/asam-backend/pkg/logger"
)

func TestBackupService_CleanupOldBackups(t *testing.T) {
	// Create temporary directory for testing
	tmpDir, err := os.MkdirTemp("", "backup_test_*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer func() {
		_ = os.RemoveAll(tmpDir)
	}()

	// Create test logger
	cfg := logger.DefaultConfig()
	cfg.Development = true
	testLogger, err := logger.InitLogger(cfg)
	if err != nil {
		t.Fatalf("Failed to create logger: %v", err)
	}

	// Create filesystem storage
	storage, err := NewFilesystemStorage(tmpDir, testLogger)
	if err != nil {
		t.Fatalf("Failed to create storage: %v", err)
	}
	defer func() {
		_ = storage.Close()
	}()

	// Create backup service
	service := NewBackupService(
		"localhost",
		"5432",
		"postgres",
		"postgres",
		"test_db",
		storage,
		2, // Keep only 2 backups
		"test",
		testLogger,
		1*time.Hour,
	)

	// Create test backup files
	testFiles := []string{
		"backup_test_20251116_100000.dump",
		"backup_test_20251116_110000.dump",
		"backup_test_20251116_120000.dump",
		"backup_test_20251116_130000.dump",
	}

	for _, filename := range testFiles {
		path := filepath.Join(tmpDir, filename)
		if err := os.WriteFile(path, []byte("test backup data"), 0644); err != nil {
			t.Fatalf("Failed to create test file %s: %v", filename, err)
		}
		// Sleep to ensure different modification times
		time.Sleep(10 * time.Millisecond)
	}

	ctx := context.Background()

	// Run cleanup
	if err := service.cleanupOldBackups(ctx); err != nil {
		t.Fatalf("cleanupOldBackups failed: %v", err)
	}

	// Verify only 2 backups remain
	files, err := filepath.Glob(filepath.Join(tmpDir, "backup_test_*.dump"))
	if err != nil {
		t.Fatalf("Failed to list files: %v", err)
	}

	if len(files) != 2 {
		t.Errorf("Expected 2 backups to remain, got %d", len(files))
	}

	// Verify the newest files were kept
	expectedFiles := map[string]bool{
		"backup_test_20251116_120000.dump": true,
		"backup_test_20251116_130000.dump": true,
	}

	for _, file := range files {
		filename := filepath.Base(file)
		if !expectedFiles[filename] {
			t.Errorf("Unexpected file kept: %s", filename)
		}
	}
}

func TestBackupService_StartStop(t *testing.T) {
	// Create temporary directory for testing
	tmpDir, err := os.MkdirTemp("", "backup_test_*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer func() {
		_ = os.RemoveAll(tmpDir)
	}()

	// Create test logger
	cfg := logger.DefaultConfig()
	cfg.Development = true
	testLogger, err := logger.InitLogger(cfg)
	if err != nil {
		t.Fatalf("Failed to create logger: %v", err)
	}

	// Create filesystem storage
	storage, err := NewFilesystemStorage(tmpDir, testLogger)
	if err != nil {
		t.Fatalf("Failed to create storage: %v", err)
	}
	defer func() {
		_ = storage.Close()
	}()

	// Create backup service with short interval
	service := NewBackupService(
		"localhost",
		"5432",
		"postgres",
		"postgres",
		"test_db",
		storage,
		2,
		"test",
		testLogger,
		100*time.Millisecond, // Very short interval for testing
	)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Start service (but it will fail to create backups since DB doesn't exist)
	// This is OK - we're just testing the start/stop mechanism
	go service.Start(ctx)

	// Wait a bit
	time.Sleep(200 * time.Millisecond)

	// Stop service
	service.Stop()

	// If we get here without panic, the start/stop mechanism works
	t.Log("Service started and stopped successfully")
}

func TestBackupService_GetBackupInfo(t *testing.T) {
	// Create temporary directory for testing
	tmpDir, err := os.MkdirTemp("", "backup_test_*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer func() {
		_ = os.RemoveAll(tmpDir)
	}()

	// Create test logger
	cfg := logger.DefaultConfig()
	cfg.Development = true
	testLogger, err := logger.InitLogger(cfg)
	if err != nil {
		t.Fatalf("Failed to create logger: %v", err)
	}

	// Create filesystem storage
	storage, err := NewFilesystemStorage(tmpDir, testLogger)
	if err != nil {
		t.Fatalf("Failed to create storage: %v", err)
	}
	defer func() {
		_ = storage.Close()
	}()

	// Create backup service
	service := NewBackupService(
		"localhost",
		"5432",
		"postgres",
		"postgres",
		"test_db",
		storage,
		2,
		"test",
		testLogger,
		1*time.Hour,
	)

	// Create test backup files
	testFiles := []string{
		"backup_test_20251116_100000.dump",
		"backup_test_20251116_110000.dump",
	}

	for _, filename := range testFiles {
		path := filepath.Join(tmpDir, filename)
		if err := os.WriteFile(path, []byte("test backup data"), 0644); err != nil {
			t.Fatalf("Failed to create test file %s: %v", filename, err)
		}
		// Sleep to ensure different modification times
		time.Sleep(10 * time.Millisecond)
	}

	ctx := context.Background()

	// Get backup info
	backups, err := service.GetBackupInfo(ctx)
	if err != nil {
		t.Fatalf("GetBackupInfo failed: %v", err)
	}

	if len(backups) != 2 {
		t.Errorf("Expected 2 backups, got %d", len(backups))
	}

	// Verify files are sorted (newest first)
	if len(backups) == 2 {
		if backups[0].Name != "backup_test_20251116_110000.dump" {
			t.Errorf("Expected newest backup first, got %s", backups[0].Name)
		}
	}
}

type fakeBackupStorage struct {
	backups []BackupFileInfo
	listErr error
}

func (f fakeBackupStorage) Upload(context.Context, string, string) error { return nil }
func (f fakeBackupStorage) List(context.Context, string) ([]BackupFileInfo, error) {
	return f.backups, f.listErr
}
func (f fakeBackupStorage) Delete(context.Context, string) error { return nil }
func (f fakeBackupStorage) Close() error                         { return nil }

func TestBackupService_UntilNextBackup(t *testing.T) {
	cfg := logger.DefaultConfig()
	cfg.Development = true
	testLogger, err := logger.InitLogger(cfg)
	if err != nil {
		t.Fatalf("Failed to create logger: %v", err)
	}

	const interval = 24 * time.Hour
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	backupAt := func(age time.Duration) BackupFileInfo {
		return BackupFileInfo{Name: "backup_test.dump", ModTime: now.Add(-age)}
	}

	tests := []struct {
		name    string
		storage fakeBackupStorage
		want    time.Duration
	}{
		{name: "no backups yet", storage: fakeBackupStorage{}, want: 0},
		{name: "storage cannot be listed", storage: fakeBackupStorage{listErr: errors.New("bucket unavailable")}, want: 0},
		{name: "latest backup older than the interval", storage: fakeBackupStorage{backups: []BackupFileInfo{backupAt(25 * time.Hour)}}, want: 0},
		{name: "latest backup exactly one interval old", storage: fakeBackupStorage{backups: []BackupFileInfo{backupAt(interval)}}, want: 0},
		{name: "recent backup waits for the remainder", storage: fakeBackupStorage{backups: []BackupFileInfo{backupAt(6 * time.Hour)}}, want: 18 * time.Hour},
		{name: "only the newest backup counts", storage: fakeBackupStorage{backups: []BackupFileInfo{backupAt(time.Hour), backupAt(48 * time.Hour)}}, want: 23 * time.Hour},
		{name: "backup dated in the future waits a full interval", storage: fakeBackupStorage{backups: []BackupFileInfo{backupAt(-5 * time.Minute)}}, want: interval},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			service := NewBackupService("localhost", "5432", "postgres", "postgres", "test_db",
				tt.storage, 0, "test", testLogger, interval)

			if got := service.untilNextBackup(context.Background(), now); got != tt.want {
				t.Errorf("untilNextBackup() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestBackupService_BackupNowReportsFailure(t *testing.T) {
	cfg := logger.DefaultConfig()
	cfg.Development = true
	testLogger, err := logger.InitLogger(cfg)
	if err != nil {
		t.Fatalf("Failed to create logger: %v", err)
	}

	// With an empty PATH pg_dump cannot be found, so no backup can be created
	t.Setenv("PATH", "")

	service := NewBackupService("localhost", "5432", "postgres", "postgres", "test_db",
		fakeBackupStorage{}, 0, "test", testLogger, time.Hour)

	if err := service.BackupNow(context.Background()); err == nil {
		t.Fatal("BackupNow() = nil, want an error when the backup cannot be created")
	}
}
