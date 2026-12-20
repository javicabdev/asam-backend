package services

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/javicabdev/asam-backend/pkg/logger"
)

// BackupService handles automatic database backups
type BackupService struct {
	dbHost       string
	dbPort       string
	dbUser       string
	dbPassword   string
	dbName       string
	storage      BackupStorage
	maxRetention int
	environment  string
	logger       logger.Logger
	interval     time.Duration
	timer        *time.Timer
	done         chan bool
	mu           sync.Mutex // Protects timer
}

// NewBackupService creates a new backup service
func NewBackupService(
	dbHost string,
	dbPort string,
	dbUser string,
	dbPassword string,
	dbName string,
	storage BackupStorage,
	maxRetention int,
	environment string,
	logger logger.Logger,
	interval time.Duration,
) *BackupService {
	// Trim whitespace and newlines from all string parameters to handle
	// issues with secrets that may contain trailing characters
	return &BackupService{
		dbHost:       strings.TrimSpace(dbHost),
		dbPort:       strings.TrimSpace(dbPort),
		dbUser:       strings.TrimSpace(dbUser),
		dbPassword:   strings.TrimSpace(dbPassword),
		dbName:       strings.TrimSpace(dbName),
		storage:      storage,
		maxRetention: maxRetention,
		environment:  strings.TrimSpace(environment),
		logger:       logger,
		interval:     interval,
		done:         make(chan bool),
	}
}

// Start begins the backup service.
//
// It does not back up unconditionally: every Cloud Run cold start creates a new
// instance, and a pg_dump on each one loads the database for no benefit. The
// first backup runs when the newest stored one is older than the interval.
func (s *BackupService) Start(ctx context.Context) {
	wait := s.untilNextBackup(ctx, time.Now())

	s.logger.Info("Starting database backup service",
		zap.Duration("interval", s.interval),
		zap.Duration("first_backup_in", wait),
		zap.Int("max_retention", s.maxRetention),
		zap.String("environment", s.environment),
	)

	s.mu.Lock()
	s.timer = time.NewTimer(wait)
	timer := s.timer
	s.mu.Unlock()

	go func() {
		for {
			select {
			case <-timer.C:
				if err := s.performBackup(ctx); err != nil {
					s.logger.Error("Database backup failed", zap.Error(err))
				}
				timer.Reset(s.interval)
			case <-s.done:
				s.logger.Info("Database backup service stopped")
				return
			case <-ctx.Done():
				s.logger.Info("Database backup service stopped due to context cancellation")
				return
			}
		}
	}()
}

// untilNextBackup returns how long to wait before the next backup is due,
// based on the newest backup in storage. It returns 0 when a backup is due now:
// there is none yet, the newest one is older than the interval, or storage
// cannot be listed (better one backup too many than none).
func (s *BackupService) untilNextBackup(ctx context.Context, now time.Time) time.Duration {
	backups, err := s.storage.List(ctx, s.environment)
	if err != nil {
		s.logger.Warn("Could not list existing backups, backing up now", zap.Error(err))
		return 0
	}
	if len(backups) == 0 {
		return 0
	}

	// List returns backups sorted newest first
	age := now.Sub(backups[0].ModTime)
	if age >= s.interval {
		return 0
	}
	if age < 0 {
		// Clock skew between this instance and storage: treat it as just taken
		return s.interval
	}

	s.logger.Info("Recent backup found, skipping backup on startup",
		zap.String("latest_backup", backups[0].Name),
		zap.Duration("age", age),
	)
	return s.interval - age
}

// Stop stops the backup service
func (s *BackupService) Stop() {
	s.mu.Lock()
	if s.timer != nil {
		s.timer.Stop()
	}
	s.mu.Unlock()

	close(s.done)

	// Close storage connection
	if err := s.storage.Close(); err != nil {
		s.logger.Error("Failed to close storage connection", zap.Error(err))
	}
}

// performBackup creates a backup, uploads it to storage and applies retention.
// It returns an error when no backup was stored.
func (s *BackupService) performBackup(ctx context.Context) error {
	s.logger.Info("Starting database backup...")
	startTime := time.Now()

	// Generate backup filename
	timestamp := time.Now().Format("20060102_150405")
	filename := fmt.Sprintf("backup_%s_%s.dump", s.environment, timestamp)

	// Create backup in temporary directory
	tmpDir, err := os.MkdirTemp("", "asam-backup-*")
	if err != nil {
		return fmt.Errorf("create temporary directory: %w", err)
	}
	defer func() {
		if err := os.RemoveAll(tmpDir); err != nil {
			s.logger.Warn("Failed to remove temporary directory", zap.Error(err))
		}
	}()

	backupPath := filepath.Join(tmpDir, filename)

	// Create backup using pg_dump
	if err := s.createBackup(ctx, backupPath); err != nil {
		return fmt.Errorf("create backup: %w", err)
	}

	// Upload to storage
	if err := s.storage.Upload(ctx, backupPath, filename); err != nil {
		return fmt.Errorf("upload backup to storage: %w", err)
	}

	duration := time.Since(startTime)
	s.logger.Info("Backup created and uploaded successfully",
		zap.String("filename", filename),
		zap.Duration("duration", duration),
	)

	// Cleanup old backups (only if maxRetention > 0)
	// Si maxRetention es 0, usa GCS lifecycle policies en su lugar
	if s.maxRetention > 0 {
		if err := s.cleanupOldBackups(ctx); err != nil {
			// The backup itself is stored: a failed cleanup is not a failed backup
			s.logger.Error("Failed to cleanup old backups", zap.Error(err))
		}
	} else {
		s.logger.Debug("Backup retention disabled - using storage lifecycle policies")
	}

	return nil
}

// createBackup creates a database backup using pg_dump
func (s *BackupService) createBackup(ctx context.Context, backupPath string) error {
	// Build the pg_dump command args
	args := []string{
		"-h", s.dbHost,
		"-p", s.dbPort,
		"-U", s.dbUser,
		"-d", s.dbName,
		"--no-owner",
		"--no-acl",
		"-F", "c",
		"-f", backupPath,
	}

	// Execute backup with PGPASSWORD environment variable
	// #nosec G204 -- args are constructed safely from validated config
	cmd := exec.CommandContext(ctx, "pg_dump", args...)
	cmd.Env = append(os.Environ(), fmt.Sprintf("PGPASSWORD=%s", s.dbPassword))

	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("pg_dump failed: %w (output: %s)", err, string(output))
	}

	// Verify backup file was created
	if _, err := os.Stat(backupPath); err != nil {
		return fmt.Errorf("backup file not created: %w", err)
	}

	// Get file size for logging
	fileInfo, err := os.Stat(backupPath)
	if err == nil {
		s.logger.Info("Backup file created locally",
			zap.String("path", backupPath),
			zap.Int64("size_bytes", fileInfo.Size()),
		)
	}

	return nil
}

// cleanupOldBackups removes old backups keeping only the most recent ones
func (s *BackupService) cleanupOldBackups(ctx context.Context) error {
	s.logger.Info("Cleaning up old backups",
		zap.Int("max_retention", s.maxRetention),
	)

	// Get list of backup files from storage
	backups, err := s.storage.List(ctx, s.environment)
	if err != nil {
		return fmt.Errorf("failed to list backups: %w", err)
	}

	// No cleanup needed if we have fewer backups than the max retention
	if len(backups) <= s.maxRetention {
		s.logger.Info("No cleanup needed",
			zap.Int("current_backups", len(backups)),
			zap.Int("max_retention", s.maxRetention),
		)
		return nil
	}

	// Backups are already sorted by modification time (newest first)
	// Remove old backups (keep only maxRetention)
	removed := 0
	for i := s.maxRetention; i < len(backups); i++ {
		if err := s.storage.Delete(ctx, backups[i].Name); err != nil {
			s.logger.Error("Failed to remove old backup",
				zap.String("file", backups[i].Name),
				zap.Error(err),
			)
			continue
		}
		removed++
		s.logger.Info("Removed old backup",
			zap.String("file", backups[i].Name),
			zap.Time("modified", backups[i].ModTime),
		)
	}

	s.logger.Info("Cleanup completed",
		zap.Int("removed", removed),
		zap.Int("remaining", len(backups)-removed),
	)

	return nil
}

// BackupNow performs an immediate backup and reports whether it was stored.
// The scheduled backup job runs it once and exits with its result.
func (s *BackupService) BackupNow(ctx context.Context) error {
	s.logger.Info("Manual backup triggered")
	return s.performBackup(ctx)
}

// GetBackupInfo returns information about existing backups
func (s *BackupService) GetBackupInfo(ctx context.Context) ([]BackupFileInfo, error) {
	return s.storage.List(ctx, s.environment)
}
