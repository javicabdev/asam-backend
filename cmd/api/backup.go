package main

import (
	"context"
	"fmt"

	"go.uber.org/zap"

	"github.com/javicabdev/asam-backend/internal/config"
	"github.com/javicabdev/asam-backend/internal/domain/services"
	"github.com/javicabdev/asam-backend/pkg/logger"
)

// newBackupStorage builds the storage backend selected by BACKUP_STORAGE_TYPE.
func newBackupStorage(ctx context.Context, storageType, dir, gcsBucket, gcsPrefix string, appLogger logger.Logger) (services.BackupStorage, error) {
	switch storageType {
	case "gcs":
		storage, err := services.NewGCSStorage(ctx, gcsBucket, gcsPrefix, appLogger)
		if err != nil {
			return nil, fmt.Errorf("initialize GCS storage (bucket %s): %w", gcsBucket, err)
		}
		return storage, nil
	case "filesystem":
		storage, err := services.NewFilesystemStorage(dir, appLogger)
		if err != nil {
			return nil, fmt.Errorf("initialize filesystem storage (%s): %w", dir, err)
		}
		return storage, nil
	default:
		return nil, fmt.Errorf("invalid backup storage type: %q", storageType)
	}
}

// runBackup takes a single database backup and returns its result. It backs
// the "backup" command, which a scheduler runs as a Cloud Run Job so that the
// daily backup does not depend on the API receiving traffic.
func runBackup(ctx context.Context) error {
	cfg, err := config.LoadBackupJobConfig()
	if err != nil {
		return fmt.Errorf("load configuration: %w", err)
	}

	appLogger, _, err := initLogging()
	if err != nil {
		return fmt.Errorf("initialize logging: %w", err)
	}
	defer func() { _ = appLogger.Sync() }()

	storage, err := newBackupStorage(ctx, cfg.BackupStorageType, cfg.BackupDir, cfg.BackupGCSBucket, cfg.BackupGCSPrefix, appLogger)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := storage.Close(); closeErr != nil {
			appLogger.Warn("Failed to close backup storage", zap.Error(closeErr))
		}
	}()

	// The interval only drives the in-process schedule, which this command does not start
	service := services.NewBackupService(
		cfg.DBHost, cfg.DBPort, cfg.DBUser, cfg.DBPassword, cfg.DBName,
		storage, cfg.BackupMaxRetention, cfg.BackupEnvironment, appLogger, 0,
	)

	return service.BackupNow(ctx)
}
