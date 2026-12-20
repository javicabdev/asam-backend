// Package main is the entry point for the ASAM backend API server.
// It handles server initialization, configuration, and graceful shutdown.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.uber.org/zap"
	"golang.org/x/time/rate"
	"gorm.io/gorm"

	"github.com/javicabdev/asam-backend/internal/adapters/db"
	"github.com/javicabdev/asam-backend/internal/adapters/email"
	"github.com/javicabdev/asam-backend/internal/adapters/gql"
	"github.com/javicabdev/asam-backend/internal/adapters/gql/middleware"
	"github.com/javicabdev/asam-backend/internal/adapters/gql/resolvers"
	"github.com/javicabdev/asam-backend/internal/config"
	"github.com/javicabdev/asam-backend/internal/domain/models"
	"github.com/javicabdev/asam-backend/internal/domain/services"

	"github.com/javicabdev/asam-backend/internal/ports/input"
	"github.com/javicabdev/asam-backend/pkg/auth"
	"github.com/javicabdev/asam-backend/pkg/constants"
	"github.com/javicabdev/asam-backend/pkg/logger"
	"github.com/javicabdev/asam-backend/pkg/logger/audit"
	"github.com/javicabdev/asam-backend/pkg/metrics"
	"github.com/javicabdev/asam-backend/pkg/monitoring"
)

var (
	// Version is the application version (set by build flags)
	Version = "unknown"
	// Commit is the git commit hash (set by build flags)
	Commit = "unknown"
	// BuildTime is the build timestamp (set by build flags)
	BuildTime = "unknown"

	// Metrics
	httpDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name: "http_duration_seconds",
		Help: "Duration of HTTP requests.",
	}, []string{"path", "method", "status"})

	httpRequests = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "http_requests_total",
		Help: "Total number of HTTP requests.",
	}, []string{"path", "method", "status"})

	// Database connection metrics
	dbConnectionAttempts = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "db_connection_attempts_total",
		Help: "Total number of database connection attempts",
	}, []string{"result"})

	initializationDuration = prometheus.NewHistogram(prometheus.HistogramOpts{
		Name: "initialization_duration_seconds",
		Help: "Time taken to fully initialize the service",
	})
)

// registerCustomMetrics registers all custom application metrics
func registerCustomMetrics() {
	prometheus.MustRegister(httpDuration)
	prometheus.MustRegister(httpRequests)
	prometheus.MustRegister(dbConnectionAttempts)
	prometheus.MustRegister(initializationDuration)
}

// HealthStatus represents the health status of the service
type HealthStatus struct {
	Status      string            `json:"status"`
	Version     string            `json:"version"`
	Commit      string            `json:"commit"`
	BuildTime   string            `json:"build_time"`
	Timestamp   time.Time         `json:"timestamp"`
	Database    string            `json:"database"`
	Services    map[string]string `json:"services"`
	Environment string            `json:"environment"`
	Memory      MemoryStats       `json:"memory"`
}

// MemoryStats represents memory usage statistics
type MemoryStats struct {
	Allocated      uint64 `json:"allocated_mb"`
	TotalAllocated uint64 `json:"total_allocated_mb"`
	System         uint64 `json:"system_mb"`
	NumGC          uint32 `json:"num_gc"`
}

// ServiceStatus tracks the availability of different services
type ServiceStatus struct {
	Database atomic.Bool
	Auth     atomic.Bool
}

// appDependencies holds all major dependencies for the application.
type appDependencies struct {
	memberService            input.MemberService
	familyService            input.FamilyService
	paymentService           input.PaymentService
	cashFlowService          input.CashFlowService
	authService              input.AuthService
	userService              input.UserService
	emailVerificationService input.EmailVerificationService
	emailNotificationService input.EmailNotificationService
	dashboardService         input.DashboardService
	reportService            input.ReportService
	// Monitoring components
	queryMonitor    *monitoring.QueryMonitor
	gqlTracer       *middleware.GraphQLTracer
	memoryMonitor   *monitoring.MemoryMonitor
	profilingServer *monitoring.ProfilingServer
	// Maintenance services
	tokenCleanupService *services.TokenCleanupService
	backupService       *services.BackupService
	// Service status
	serviceStatus *ServiceStatus
}

// appState holds the mutable state of the application
type appState struct {
	mu             sync.RWMutex
	database       *gorm.DB
	deps           *appDependencies
	isReady        bool
	graphqlHandler http.Handler
	dbError        error
	dbRetrying     bool
}

// dbCircuitBreaker implements circuit breaker pattern for database connections
type dbCircuitBreaker struct {
	mu           sync.RWMutex
	failures     int
	lastFailTime time.Time
	maxFailures  int
	resetTimeout time.Duration
}

func newDBCircuitBreaker() *dbCircuitBreaker {
	return &dbCircuitBreaker{
		maxFailures:  5,
		resetTimeout: 30 * time.Second,
	}
}

func (cb *dbCircuitBreaker) recordFailure() {
	cb.mu.Lock()
	defer cb.mu.Unlock()
	cb.failures++
	cb.lastFailTime = time.Now()
}

func (cb *dbCircuitBreaker) recordSuccess() {
	cb.mu.Lock()
	defer cb.mu.Unlock()
	cb.failures = 0
}

func (cb *dbCircuitBreaker) shouldAttempt() bool {
	cb.mu.RLock()
	defer cb.mu.RUnlock()

	if cb.failures < cb.maxFailures {
		return true
	}

	return time.Since(cb.lastFailTime) > cb.resetTimeout
}

// initLogging initializes the application and audit loggers.
func initLogging() (appLogger logger.Logger, auditLogger audit.Logger, err error) {
	logDir := "logs"
	if err = os.MkdirAll(logDir, 0750); err != nil {
		return nil, nil, fmt.Errorf("failed to create log directory: %w", err)
	}

	cfg := logger.DefaultConfig()
	// Configure logger for development environment
	if os.Getenv("GO_ENV") == constants.EnvDevelopment {
		cfg.Development = true
		cfg.Level = logger.DebugLevel
		cfg.MaxSize = 10   // 10 MB
		cfg.MaxAge = 7     // 7 days
		cfg.MaxBackups = 3 // 3 backups
	} else {
		// Production logging
		cfg.Development = false
		cfg.Level = logger.InfoLevel
		cfg.MaxSize = 100   // 100 MB
		cfg.MaxAge = 30     // 30 days
		cfg.MaxBackups = 10 // 10 backups
		cfg.Compress = true // Compress log files
	}

	appLogger, err = logger.InitLogger(cfg)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to initialize app logger: %w", err)
	}

	auditLogger = audit.NewLogger(appLogger)
	return appLogger, auditLogger, nil
}

// generateRequestID generates a unique request ID
func generateRequestID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// requestIDMiddleware adds a request ID to each request
func requestIDMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestID := r.Header.Get("X-Request-ID")
		if requestID == "" {
			requestID = generateRequestID()
		}

		ctx := context.WithValue(r.Context(), constants.RequestIDContextKey, requestID)
		w.Header().Set("X-Request-ID", requestID)

		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// securityHeadersMiddleware adds security headers to responses
func securityHeadersMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Content Security Policy - permite GraphQL Playground y conexiones necesarias
		csp := "default-src 'self'; " +
			"script-src 'self' 'unsafe-inline' 'unsafe-eval' https://cdn.jsdelivr.net https://unpkg.com; " +
			"style-src 'self' 'unsafe-inline' https://fonts.googleapis.com; " +
			"font-src 'self' https://fonts.gstatic.com; " +
			"img-src 'self' data: https:; " +
			"connect-src 'self'; " +
			"frame-src 'none'; " +
			"object-src 'none'; " +
			"base-uri 'self';"
		w.Header().Set("Content-Security-Policy", csp)

		// Headers de seguridad básicos
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("X-XSS-Protection", "1; mode=block")
		w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")

		// Permissions Policy - restringe características del navegador no necesarias
		w.Header().Set("Permissions-Policy", "geolocation=(), microphone=(), camera=()")

		// Cache-Control - prevent caching of API responses
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate, proxy-revalidate")
		w.Header().Set("Pragma", "no-cache")
		w.Header().Set("Expires", "0")

		// HSTS - always enabled (Cloud Run always uses HTTPS, and setting it on HTTP is harmless)
		// The header instructs browsers to always use HTTPS for future connections
		w.Header().Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")

		next.ServeHTTP(w, r)
	})
}

// rateLimitMiddleware implements rate limiting
func rateLimitMiddleware(rps float64) func(http.Handler) http.Handler {
	limiter := rate.NewLimiter(rate.Limit(rps), int(rps*2))

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !limiter.Allow() {
				http.Error(w, "Too Many Requests", http.StatusTooManyRequests)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// prometheusMiddleware records metrics for HTTP requests
func prometheusMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()

		// Wrap response writer to capture status code
		wrapped := &responseWriter{ResponseWriter: w, statusCode: http.StatusOK}

		next.ServeHTTP(wrapped, r)

		duration := time.Since(start).Seconds()
		status := fmt.Sprintf("%d", wrapped.statusCode)

		httpDuration.WithLabelValues(r.URL.Path, r.Method, status).Observe(duration)
		httpRequests.WithLabelValues(r.URL.Path, r.Method, status).Inc()
	})
}

// responseWriter wraps http.ResponseWriter to capture status code
type responseWriter struct {
	http.ResponseWriter
	statusCode int
}

func (rw *responseWriter) WriteHeader(code int) {
	rw.statusCode = code
	rw.ResponseWriter.WriteHeader(code)
}

// updateBusinessMetrics retrieves and updates various business-related metrics.
func updateBusinessMetrics(ctx context.Context, memberService input.MemberService, paymentService input.PaymentService, cashFlowService input.CashFlowService) error {
	// Update member metrics
	members, _, err := memberService.ListMembers(ctx, input.MemberFilters{})
	if err != nil {
		return fmt.Errorf("error getting members metrics: %w", err)
	}

	var active, inactive, individualActive, familyActive int
	for _, m := range members {
		if m.State == models.EstadoActivo {
			active++
			if m.MembershipType == models.TipoMembresiaPIndividual {
				individualActive++
			} else {
				familyActive++
			}
		} else {
			inactive++
		}
	}
	metrics.UpdateMemberMetrics(active, inactive, individualActive, familyActive)

	// Update defaulter metrics
	defaulters, err := paymentService.GetDefaulters(ctx)
	if err != nil {
		return fmt.Errorf("error getting defaulters metrics: %w", err)
	}

	defaultersByDays := make(map[int]int)
	for _, d := range defaulters {
		days := d.DefaultDays
		bucket := (days / 30) * 30 // Group by 30-day buckets
		if bucket > 90 {
			bucket = 90 // Cap at 90+ days
		}
		defaultersByDays[bucket]++
	}
	for days, count := range defaultersByDays {
		metrics.UpdateDefaulterMetrics(days, count)
	}

	// Update cash flow metrics
	balance, err := cashFlowService.GetCurrentBalance(ctx)
	if err != nil {
		return fmt.Errorf("error getting cash flow metrics: %w", err)
	}
	metrics.UpdateCashFlowMetrics(balance.CurrentBalance, balance.TotalIncome, balance.TotalExpenses)
	return nil
}

// updateMetricsPeriodically runs a ticker to periodically update business metrics.
func updateMetricsPeriodically(ctx context.Context, log logger.Logger, deps *appDependencies) {
	ticker := time.NewTicker(1 * time.Minute) // Period for metrics update
	defer ticker.Stop()

	// Perform an initial update immediately
	if err := updateBusinessMetrics(ctx, deps.memberService, deps.paymentService, deps.cashFlowService); err != nil {
		log.Error("Error updating business metrics on initial run", zap.Error(err))
	}

	for {
		select {
		case <-ctx.Done(): // Context cancelled, stop the ticker
			log.Info("Stopping periodic metrics updater due to context cancellation.")
			return
		case <-ticker.C: // Triggered by the ticker
			log.Info("Updating business metrics...")
			if err := updateBusinessMetrics(ctx, deps.memberService, deps.paymentService, deps.cashFlowService); err != nil {
				log.Error("Error updating business metrics", zap.Error(err))
			}
		}
	}
}

// setupConfigurationAndLogger initializes logging and loads application configuration.
// It returns the loaded configuration, application logger, audit logger, or an error.
func setupConfigurationAndLogger() (cfg *config.Config, appLogger logger.Logger, auditLogger audit.Logger, err error) {
	appLogger, auditLogger, err = initLogging()
	if err != nil {
		// Logging initialization failed, cannot use appLogger here.
		return nil, nil, nil, fmt.Errorf("error initializing logging: %w", err)
	}

	cfg, err = config.LoadConfig()
	if err != nil {
		// Log configuration loading failure if logger is available
		appLogger.Error("Failed to load configuration", zap.Error(err))
		return nil, nil, nil, fmt.Errorf("failed to load configuration: %w", err)
	}

	// Apply Cloud Run optimizations if detected
	if os.Getenv("K_SERVICE") != "" {
		appLogger.Info("Running on Cloud Run",
			zap.String("service", os.Getenv("K_SERVICE")),
			zap.String("revision", os.Getenv("K_REVISION")),
			zap.String("configuration", os.Getenv("K_CONFIGURATION")),
		)

		// Optimize for Cloud Run
		cfg.DBMaxIdleConns = 2 // Reduce idle connections
		cfg.DBConnMaxLifetime = 5 * time.Minute
		cfg.RateLimitRPS = 50 // Higher rate limit for Cloud Run
	}

	return cfg, appLogger, auditLogger, nil
}

// setupDatabase initializes and returns the database connection (gorm.DB).
// It logs success or failure.
func setupDatabase(cfg *config.Config, appLogger logger.Logger) (*gorm.DB, error) {
	// Use our improved DB initialization function that adds query monitoring
	database, err := db.InitDB(cfg, appLogger) // Modified to take Logger
	if err != nil {
		appLogger.Error("Failed to initialize database", zap.Error(err))
		return nil, fmt.Errorf("failed to initialize database: %w", err)
	}
	appLogger.Info("Successfully connected to database!")
	return database, nil
}

// setupDatabaseWithRetry sets up database with retry logic and circuit breaker
func setupDatabaseWithRetry(cfg *config.Config, appLogger logger.Logger, maxRetries int, circuitBreaker *dbCircuitBreaker) (*gorm.DB, error) {
	var database *gorm.DB
	var err error

	for i := 0; i < maxRetries; i++ {
		// Check circuit breaker
		if circuitBreaker != nil && !circuitBreaker.shouldAttempt() {
			appLogger.Warn("Circuit breaker is open, skipping database connection attempt",
				zap.Int("failures", circuitBreaker.failures),
			)
			dbConnectionAttempts.WithLabelValues("circuit_breaker_open").Inc()
			return nil, fmt.Errorf("circuit breaker is open after %d failures", circuitBreaker.failures)
		}

		database, err = setupDatabase(cfg, appLogger)
		if err == nil {
			dbConnectionAttempts.WithLabelValues("success").Inc()
			if circuitBreaker != nil {
				circuitBreaker.recordSuccess()
			}
			return database, nil
		}

		dbConnectionAttempts.WithLabelValues("failure").Inc()
		if circuitBreaker != nil {
			circuitBreaker.recordFailure()
		}

		appLogger.Warn("Database connection failed, retrying...",
			zap.Error(err),
			zap.Int("attempt", i+1),
			zap.Int("max_attempts", maxRetries),
		)

		// Exponential backoff
		backoff := time.Duration(i+1) * time.Second
		if backoff > 10*time.Second {
			backoff = 10 * time.Second
		}
		time.Sleep(backoff)
	}

	return nil, fmt.Errorf("failed to connect to database after %d attempts: %w", maxRetries, err)
}

// initializeServicesAndDependencies sets up repositories, services, JWT utility,
// and other core application components, returning them in an appDependencies struct.
func initializeServicesAndDependencies(ctx context.Context, cfg *config.Config, database *gorm.DB, appLogger logger.Logger, auditLogger audit.Logger) *appDependencies {
	// Initialize service status
	serviceStatus := &ServiceStatus{}
	serviceStatus.Database.Store(true)

	// Initialize repositories
	memberRepo := db.NewMemberRepository(database)
	familyRepo := db.NewFamilyRepository(database)
	paymentRepo := db.NewPaymentRepository(database)
	membershipFeeRepo := db.NewMembershipFeeRepository(database)
	cashFlowRepo := db.NewCashFlowRepository(database)
	userRepo := db.NewUserRepository(database)
	tokenRepo := db.NewTokenRepository(database)
	verificationTokenRepo := db.NewVerificationTokenRepository(database)
	reportRepo := db.NewReportRepository(database)

	// Initialize JWT utility
	jwtUtil := auth.NewJWTUtil(cfg.JWTAccessSecret, cfg.JWTRefreshSecret, cfg.JWTAccessTTL, cfg.JWTRefreshTTL)

	// Initialize email notification service with MailerSend.
	mailersendConfig := email.MailerSendConfig{
		APIKey:    cfg.MailerSendAPIKey,
		FromEmail: cfg.MailerSendFromEmail,
		FromName:  cfg.MailerSendFromName,
	}
	emailNotificationService := email.NewMailerSendAdapter(mailersendConfig, appLogger)
	appLogger.Info("Email service configured with MailerSend",
		zap.String("from_email", cfg.MailerSendFromEmail),
		zap.String("from_name", cfg.MailerSendFromName),
	)

	// Initialize domain services
	memberService := services.NewMemberService(memberRepo, paymentRepo, membershipFeeRepo, appLogger, auditLogger)
	familyService := services.NewFamilyService(familyRepo, memberRepo, paymentRepo, membershipFeeRepo)

	// Initialize email verification service (always available now)
	emailVerificationService := services.NewEmailVerificationService(
		appLogger,
		emailNotificationService,
		verificationTokenRepo,
		userRepo,
		cfg.BaseURL+"/verify-email",
		cfg.BaseURL+"/reset-password",
	)

	// Initialize user service with all required dependencies
	// Create adapter to satisfy the output.EmailService interface
	emailService := &emailServiceAdapter{emailNotificationService}
	userService := services.NewUserService(
		userRepo,
		memberRepo,
		verificationTokenRepo,
		emailService,
		appLogger,
		cfg.BaseURL,
	)

	// Initialize fee calculator (consider moving magic numbers to config)
	feeCalculator := services.NewFeeCalculator(30.0, 10.0, 1.0, 1.0)
	paymentService := services.NewPaymentService(paymentRepo, membershipFeeRepo, memberRepo, familyRepo, cashFlowRepo, feeCalculator)
	cashFlowService := services.NewCashFlowService(cashFlowRepo)
	authService := services.NewAuthService(
		userRepo,
		memberRepo,
		jwtUtil,
		tokenRepo,
		verificationTokenRepo,
		emailVerificationService,
		appLogger,
		cfg.TokenSlidingExpiration,
		cfg.TokenSlidingWindow,
		cfg.TokenAbsoluteMaxLifetime,
		cfg.TokenInactivityTimeout,
		cfg.MaxTokensPerUser,
	)
	serviceStatus.Auth.Store(true)

	// Initialize dashboard service
	dashboardService := services.NewDashboardService(memberRepo, paymentRepo, cashFlowRepo, familyRepo, appLogger)

	// Initialize report service
	reportService := services.NewReportService(reportRepo, memberRepo, familyRepo)

	// Initialize monitoring components
	// 1. Setup query monitor for tracking slow queries
	var slowThreshold time.Duration
	if cfg.Environment == constants.EnvDevelopment {
		slowThreshold = 200 * time.Millisecond
	} else {
		slowThreshold = 100 * time.Millisecond
	}
	queryMonitor := monitoring.SetupQueryMonitoring(database, appLogger, slowThreshold)

	// 2. Setup GraphQL tracer for tracking resolver performance
	gqlTracer := middleware.NewGraphQLTracer(appLogger, slowThreshold)

	// 3. Setup memory monitor for tracking memory usage
	memoryMonitor := monitoring.NewMemoryMonitor(
		appLogger,
		200,                    // Alert threshold (MB)
		500,                    // Critical threshold (MB)
		30*time.Second,         // Check interval
		"logs/memory-profiles", // Output directory
	)
	memoryMonitor.Start()

	// 4. Setup profiling server
	profilingServer := monitoring.NewProfilingServer(
		":6060", // Profiling port
		appLogger,
		gqlTracer,
		queryMonitor,
		memoryMonitor,
		database,
	)

	// Only start the profiling server in development or when explicitly enabled
	if cfg.Environment == constants.EnvDevelopment || cfg.EnableProfiling {
		profilingServer.Start()
	}

	// 5. Initialize token cleanup service if enabled
	var tokenCleanupService *services.TokenCleanupService
	if cfg.TokenCleanupEnabled {
		tokenCleanupService = services.NewTokenCleanupService(
			tokenRepo,
			verificationTokenRepo,
			appLogger,
			cfg.TokenCleanupInterval,
			cfg.MaxTokensPerUser,
		)

		// Start the cleanup service with the application context
		go tokenCleanupService.Start(ctx)

		appLogger.Info("Token cleanup service started",
			zap.Duration("interval", cfg.TokenCleanupInterval),
			zap.Int("max_tokens_per_user", cfg.MaxTokensPerUser),
		)
	} else {
		appLogger.Info("Token cleanup service is disabled")
	}

	// 6. Initialize backup service if enabled
	var backupService *services.BackupService
	if cfg.BackupEnabled {
		// Initialize storage backend based on configuration
		var storage services.BackupStorage
		var storageErr error

		switch cfg.BackupStorageType {
		case "gcs":
			storage, storageErr = services.NewGCSStorage(
				ctx,
				cfg.BackupGCSBucket,
				cfg.BackupGCSPrefix,
				appLogger,
			)
			if storageErr != nil {
				appLogger.Error("Failed to initialize GCS storage",
					zap.Error(storageErr),
					zap.String("bucket", cfg.BackupGCSBucket),
				)
			} else {
				appLogger.Info("Using Google Cloud Storage for backups",
					zap.String("bucket", cfg.BackupGCSBucket),
					zap.String("prefix", cfg.BackupGCSPrefix),
				)
			}
		case "filesystem":
			storage, storageErr = services.NewFilesystemStorage(cfg.BackupDir, appLogger)
			if storageErr != nil {
				appLogger.Error("Failed to initialize filesystem storage",
					zap.Error(storageErr),
					zap.String("backup_dir", cfg.BackupDir),
				)
			} else {
				appLogger.Info("Using filesystem storage for backups",
					zap.String("backup_dir", cfg.BackupDir),
				)
			}
		default:
			appLogger.Error("Invalid backup storage type",
				zap.String("type", cfg.BackupStorageType),
			)
			storageErr = fmt.Errorf("invalid backup storage type: %s", cfg.BackupStorageType)
		}

		if storageErr == nil && storage != nil {
			backupService = services.NewBackupService(
				cfg.DBHost,
				cfg.DBPort,
				cfg.DBUser,
				cfg.DBPassword,
				cfg.DBName,
				storage,
				cfg.BackupMaxRetention,
				cfg.BackupEnvironment,
				appLogger,
				cfg.BackupInterval,
			)

			// Start the backup service with the application context
			go backupService.Start(ctx)

			appLogger.Info("Database backup service started",
				zap.Duration("interval", cfg.BackupInterval),
				zap.String("storage_type", cfg.BackupStorageType),
				zap.Int("max_retention", cfg.BackupMaxRetention),
			)
		} else {
			appLogger.Error("Database backup service could not be started due to storage initialization failure")
		}
	} else {
		appLogger.Info("Database backup service is disabled")
	}

	return &appDependencies{
		memberService:            memberService,
		familyService:            familyService,
		paymentService:           paymentService,
		cashFlowService:          cashFlowService,
		authService:              authService,
		userService:              userService,
		emailVerificationService: emailVerificationService,
		emailNotificationService: emailNotificationService,
		dashboardService:         dashboardService,
		reportService:            reportService,
		queryMonitor:             queryMonitor,
		gqlTracer:                gqlTracer,
		memoryMonitor:            memoryMonitor,
		profilingServer:          profilingServer,
		tokenCleanupService:      tokenCleanupService,
		backupService:            backupService,
		serviceStatus:            serviceStatus,
	}
}

// setupAndRegisterMetrics configures and registers Prometheus metrics collectors.
func setupAndRegisterMetrics(appLogger logger.Logger) {
	// Register custom application metrics
	registerCustomMetrics()

	// Register Go runtime metrics collector
	if err := prometheus.Register(collectors.NewGoCollector()); err != nil {
		appLogger.Warn("Could not register Go metrics collector", zap.Error(err))
	}
	// Register process metrics collector
	if err := prometheus.Register(collectors.NewProcessCollector(collectors.ProcessCollectorOpts{})); err != nil {
		appLogger.Warn("Could not register process metrics collector", zap.Error(err))
	}
}

// getMemoryStats returns current memory statistics
func getMemoryStats() MemoryStats {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)

	return MemoryStats{
		Allocated:      m.Alloc / 1024 / 1024,
		TotalAllocated: m.TotalAlloc / 1024 / 1024,
		System:         m.Sys / 1024 / 1024,
		NumGC:          m.NumGC,
	}
}

// healthHandler creates an enhanced health check handler
func healthHandler(cfg *config.Config, state *appState) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		health := HealthStatus{
			Status:      constants.HealthStatusUp,
			Version:     Version,
			Commit:      Commit,
			BuildTime:   BuildTime,
			Timestamp:   time.Now(),
			Environment: cfg.Environment,
			Services:    make(map[string]string),
			Memory:      getMemoryStats(),
		}

		// Check database
		state.mu.RLock()
		database := state.database
		deps := state.deps
		dbError := state.dbError
		dbRetrying := state.dbRetrying
		state.mu.RUnlock()

		switch {
		case database != nil:
			sqlDB, err := database.DB()
			if err == nil {
				// Reduced timeout from 2s to 1s for faster response
				ctx, cancel := context.WithTimeout(r.Context(), 1*time.Second)
				defer cancel()

				if err := sqlDB.PingContext(ctx); err == nil {
					health.Database = constants.HealthStatusHealthy
				} else {
					health.Database = constants.HealthStatusUnhealthy
					health.Status = constants.HealthStatusDegraded
				}
			} else {
				health.Database = "error"
				health.Status = constants.HealthStatusDegraded
			}
		case dbError != nil:
			health.Database = "failed"
			health.Status = constants.HealthStatusDegraded
			if dbRetrying {
				health.Database = "retrying"
			}
		default:
			health.Database = "connecting"
		}

		// Check services status
		if deps != nil && deps.serviceStatus != nil {
			if deps.serviceStatus.Auth.Load() {
				health.Services["auth"] = constants.HealthStatusHealthy
			} else {
				health.Services["auth"] = constants.HealthStatusUnhealthy
			}
		}

		statusCode := http.StatusOK
		if health.Status != constants.HealthStatusUp {
			statusCode = http.StatusServiceUnavailable
		}

		w.WriteHeader(statusCode)
		_ = json.NewEncoder(w).Encode(health)
	}
}

// pendingGraphQLHandler returns a handler that indicates GraphQL is not ready yet
func pendingGraphQLHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "POST, GET, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Accept, Content-Type, Content-Length, Accept-Encoding, authorization")

		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusOK)
			return
		}

		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"error":  "GraphQL endpoint is not ready yet. Database is still connecting.",
			"status": "initializing",
		})
	}
}

// dynamicGraphQLHandler returns a handler that routes to the appropriate GraphQL handler based on state
func dynamicGraphQLHandler(state *appState) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		state.mu.RLock()
		handler := state.graphqlHandler
		state.mu.RUnlock()

		if handler == nil {
			pendingGraphQLHandler()(w, r)
			return
		}

		handler.ServeHTTP(w, r)
	}
}

// setupHTTPHandler configures all HTTP routes and middleware
func setupHTTPHandler(cfg *config.Config, state *appState) http.Handler {
	// Create the main mux
	mux := http.NewServeMux()

	// Register routes
	registerRoutes(mux, cfg, state)

	// Apply global middlewares
	return requestIDMiddleware(
		securityHeadersMiddleware(
			rateLimitMiddleware(cfg.RateLimitRPS)(
				prometheusMiddleware(mux),
			),
		),
	)
}

// registerRoutes registers all HTTP routes
func registerRoutes(mux *http.ServeMux, cfg *config.Config, state *appState) {
	// Root endpoint for basic connectivity test
	mux.HandleFunc("/", rootHandler())

	// Health endpoints
	mux.Handle("/health/live", http.HandlerFunc(healthLiveHandler))
	mux.Handle("/health/ready", healthReadyHandler(state.readinessPinger))
	mux.Handle("/health", healthHandler(cfg, state))

	// Prometheus metrics endpoint (always available)
	mux.Handle("/metrics", promhttp.Handler())

	// GraphQL endpoints with dynamic handlers
	mux.Handle("/playground", playgroundHandler(state))
	mux.Handle("/graphql", dynamicGraphQLHandler(state))
}

// rootHandler returns the root endpoint handler
func rootHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"service": "asam-backend",
			"version": Version,
			"status":  "running",
		})
	}
}

// healthLiveHandler handles liveness checks
func healthLiveHandler(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("OK"))
}

// readinessPingTimeout bounds the database ping of a readiness check. It must
// stay below the startup probe's timeoutSeconds in cloud-run-deploy.yml.
const readinessPingTimeout = 2 * time.Second

// errNotInitialized reports that the asynchronous initialization has not finished.
var errNotInitialized = errors.New("service initialization not finished")

// dbPinger is the part of *sql.DB a readiness check needs.
type dbPinger interface {
	PingContext(ctx context.Context) error
}

// readinessPinger returns the database to ping once initialization has finished.
func (s *appState) readinessPinger() (dbPinger, error) {
	s.mu.RLock()
	isReady := s.isReady
	database := s.database
	s.mu.RUnlock()

	if !isReady || database == nil {
		return nil, errNotInitialized
	}
	return database.DB()
}

// healthReadyHandler returns the readiness check handler. Cloud Run uses it as
// the startup probe, so it only answers 200 when the database answers a ping.
func healthReadyHandler(pingerSource func() (dbPinger, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		pinger, err := pingerSource()
		if err == nil {
			ctx, cancel := context.WithTimeout(r.Context(), readinessPingTimeout)
			defer cancel()
			err = pinger.PingContext(ctx)
		}

		if err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("Database not ready"))
			return
		}

		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("Ready"))
	}
}

// initializeServicesAsync handles the asynchronous initialization of database and services
func initializeServicesAsync(ctx context.Context, state *appState, cfg *config.Config, appLogger logger.Logger, auditLogger audit.Logger, circuitBreaker *dbCircuitBreaker, initStart time.Time) {
	initTimeout := time.NewTimer(5 * time.Minute)
	defer initTimeout.Stop()
	initComplete := make(chan bool, 1)

	// Start initialization in goroutine
	go performInitialization(ctx, state, cfg, appLogger, auditLogger, circuitBreaker, initStart, initComplete)

	// Monitor initialization timeout
	select {
	case <-initComplete:
		appLogger.Info("Service initialization completed successfully")
	case <-initTimeout.C:
		appLogger.Error("Service initialization timeout - operating in degraded mode")
		state.mu.Lock()
		if !state.isReady {
			state.dbError = fmt.Errorf("initialization timeout after 5 minutes")
		}
		state.mu.Unlock()
	}
}

// performInitialization performs the actual service initialization
func performInitialization(ctx context.Context, state *appState, cfg *config.Config, appLogger logger.Logger, auditLogger audit.Logger, circuitBreaker *dbCircuitBreaker, initStart time.Time, initComplete chan bool) {
	appLogger.Info("Initializing database connection asynchronously...")

	// Setup database connection with retries
	database, dbErr := setupDatabaseWithRetry(cfg, appLogger, 30, circuitBreaker)
	if dbErr != nil {
		appLogger.Error("Failed to setup database after retries", zap.Error(dbErr))

		// Update state to reflect error
		state.mu.Lock()
		state.dbError = dbErr
		state.mu.Unlock()

		// Start automatic retry mechanism
		go retryDatabaseConnection(ctx, state, cfg, appLogger, auditLogger, circuitBreaker)
		return
	}

	// Initialize all components
	setupApplicationComponents(ctx, state, cfg, database, appLogger, auditLogger, initStart)

	// Start periodic metrics updates
	go updateMetricsPeriodically(ctx, appLogger, state.deps)

	// Signal initialization complete
	initComplete <- true
}

// setupApplicationComponents initializes all application components
func setupApplicationComponents(ctx context.Context, state *appState, cfg *config.Config, database *gorm.DB, appLogger logger.Logger, auditLogger audit.Logger, initStart time.Time) {
	// Initialize services and other dependencies
	deps := initializeServicesAndDependencies(ctx, cfg, database, appLogger, auditLogger)

	// Initialize login rate limiter
	loginRateLimiter := auth.NewLoginRateLimiterWithConfig(
		appLogger,
		cfg.LoginMaxAttempts,
		cfg.LoginLockoutDuration,
		cfg.LoginWindowDuration,
	)

	// Initialize GraphQL resolver
	resolver := resolvers.NewResolver(
		deps.memberService,
		deps.familyService,
		deps.paymentService,
		deps.cashFlowService,
		deps.authService,
		deps.userService,
		deps.emailVerificationService,
		deps.emailNotificationService,
		deps.dashboardService,
		deps.reportService,
		loginRateLimiter,
		appLogger,
	)

	// Initialize GraphQL handler
	graphqlHandler := gql.NewHandler(deps.authService, resolver, cfg, appLogger, database)

	// Update state
	state.mu.Lock()
	state.database = database
	state.deps = deps
	state.graphqlHandler = graphqlHandler
	state.isReady = true
	state.mu.Unlock()

	// Record initialization duration
	initDuration := time.Since(initStart).Seconds()
	initializationDuration.Observe(initDuration)

	appLogger.Info("Database ready, GraphQL endpoints activated",
		zap.Float64("initialization_duration_seconds", initDuration),
	)
}

// playgroundHandler returns the GraphQL playground handler
func playgroundHandler(state *appState) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Handle CORS for playground
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Accept, Content-Type, Content-Length, Accept-Encoding, Authorization")

		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusOK)
			return
		}

		state.mu.RLock()
		isReady := state.isReady
		state.mu.RUnlock()

		if !isReady {
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`
             <html>
             <head><title>GraphQL Playground - Initializing</title></head>
             <body>
                <h1>GraphQL Playground is initializing...</h1>
                <p>The database connection is being established. Please refresh in a few seconds.</p>
             </body>
             </html>
          `))
			return
		}

		gql.NewPlaygroundHandler().ServeHTTP(w, r)
	}
}

// cleanupResources performs cleanup of application resources
func cleanupResources(state *appState, appLogger logger.Logger) {
	state.mu.RLock()
	database := state.database
	deps := state.deps
	state.mu.RUnlock()

	if database != nil {
		sqlDB, err := database.DB()
		if err == nil {
			appLogger.Info("Closing database connection...")
			if errDBClose := sqlDB.Close(); errDBClose != nil {
				appLogger.Error("Error closing database connection", zap.Error(errDBClose))
			}
		}
	}

	if deps != nil {
		if deps.tokenCleanupService != nil {
			appLogger.Info("Stopping token cleanup service...")
			deps.tokenCleanupService.Stop()
		}
		if deps.backupService != nil {
			appLogger.Info("Stopping database backup service...")
			deps.backupService.Stop()
		}
		if deps.memoryMonitor != nil {
			appLogger.Info("Stopping memory monitor...")
			deps.memoryMonitor.Stop()
		}
		if deps.profilingServer != nil {
			appLogger.Info("Stopping profiling server...")
			if err := deps.profilingServer.Stop(); err != nil {
				appLogger.Error("Error stopping profiling server", zap.Error(err))
			}
		}
	}
}

// retryDatabaseConnection implements automatic database reconnection with backoff
func retryDatabaseConnection(ctx context.Context, state *appState, cfg *config.Config, appLogger logger.Logger, auditLogger audit.Logger, circuitBreaker *dbCircuitBreaker) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			appLogger.Info("Stopping database retry due to context cancellation")
			return
		case <-ticker.C:
			// Check if we should attempt
			if !circuitBreaker.shouldAttempt() {
				appLogger.Debug("Circuit breaker is open, skipping retry")
				continue
			}

			state.mu.Lock()
			state.dbRetrying = true
			state.mu.Unlock()

			appLogger.Info("Attempting to reconnect to database...")
			database, err := setupDatabaseWithRetry(cfg, appLogger, 5, circuitBreaker)
			if err != nil {
				appLogger.Error("Database reconnection failed", zap.Error(err))
				state.mu.Lock()
				state.dbError = err
				state.mu.Unlock()
				continue
			}

			// Initialize services and dependencies
			deps := initializeServicesAndDependencies(ctx, cfg, database, appLogger, auditLogger)

			// Initialize login rate limiter
			loginRateLimiter := auth.NewLoginRateLimiterWithConfig(
				appLogger,
				cfg.LoginMaxAttempts,
				cfg.LoginLockoutDuration,
				cfg.LoginWindowDuration,
			)

			// Initialize GraphQL resolver
			resolver := resolvers.NewResolver(
				deps.memberService,
				deps.familyService,
				deps.paymentService,
				deps.cashFlowService,
				deps.authService,
				deps.userService,
				deps.emailVerificationService,
				deps.emailNotificationService,
				deps.dashboardService,
				deps.reportService,
				loginRateLimiter,
				appLogger,
			)

			// Initialize GraphQL handler
			graphqlHandler := gql.NewHandler(deps.authService, resolver, cfg, appLogger, database)

			// Update state
			state.mu.Lock()
			state.database = database
			state.deps = deps
			state.graphqlHandler = graphqlHandler
			state.isReady = true
			state.dbError = nil
			state.dbRetrying = false
			state.mu.Unlock()

			appLogger.Info("Database reconnection successful")
			return
		}
	}
}

// run is the main application logic function. It sets up all components,
// starts the server, and handles graceful shutdown.
func run(ctx context.Context) error {
	// Main application context
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	// Step 1: Setup configuration and logging.
	cfg, appLogger, auditLogger, err := setupConfigurationAndLogger()
	if err != nil {
		return err // Error is already contextualized or is about logger init itself.
	}
	appLogger.Info("ASAM Backend starting...",
		zap.String("version", Version),
		zap.String("commit", Commit),
		zap.String("build_time", BuildTime),
	)

	// Log current log level for debugging
	logLevel := "INFO"
	if cfg.Environment == constants.EnvDevelopment {
		logLevel = "DEBUG"
	}
	appLogger.Info("[PASSWORD-RESET] Logger initialized",
		zap.String("logLevel", logLevel),
		zap.String("environment", cfg.Environment),
		zap.String("GO_ENV", os.Getenv("GO_ENV")),
	)

	appLogger.Info("Environment configuration",
		zap.String("PORT", cfg.Port),
		zap.String("ENVIRONMENT", cfg.Environment))

	appLogger.Info("Validating critical configurations...")
	if cfg.MailerSendAPIKey == "" {
		// Este error detendrá la ejecución de la aplicación si MailerSend no está configurado,
		// independientemente del entorno.
		return fmt.Errorf("FATAL: MAILERSEND_API_KEY must be configured. The application cannot start without it")
	}

	// Step 2: Setup and register Prometheus metrics early.
	setupAndRegisterMetrics(appLogger)

	// Step 3: Create application state
	state := &appState{}

	// Step 4: Start HTTP server immediately with dynamic handlers
	appLogger.Info("Starting HTTP server immediately for Cloud Run...")

	// Setup HTTP routes and middleware
	handler := setupHTTPHandler(cfg, state)

	// Configure the HTTP server
	listenAddr := fmt.Sprintf(":%s", cfg.Port)
	server := &http.Server{
		Addr:              listenAddr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	// Start server immediately
	serverErrors := make(chan error, 1)
	go func() {
		appLogger.Info("Server starting to listen...", zap.String("address", server.Addr))
		if listenErr := server.ListenAndServe(); listenErr != nil && !errors.Is(listenErr, http.ErrServerClosed) {
			serverErrors <- fmt.Errorf("http.ListenAndServe failed: %w", listenErr)
		}
	}()

	// Give the server a moment to start
	time.Sleep(100 * time.Millisecond)
	appLogger.Info("HTTP server should now be accepting connections", zap.String("port", cfg.Port))

	// Step 5: Initialize database and services asynchronously with timeout
	circuitBreaker := newDBCircuitBreaker()
	initStart := time.Now()
	go initializeServicesAsync(ctx, state, cfg, appLogger, auditLogger, circuitBreaker, initStart)

	// Step 6: Handle shutdown signals
	shutdownSignal := make(chan os.Signal, 1)
	signal.Notify(shutdownSignal, syscall.SIGINT, syscall.SIGTERM)

	// Block until a shutdown signal or a server error is received
	select {
	case errFromListenAndServe := <-serverErrors:
		appLogger.Error("Server error", zap.Error(errFromListenAndServe))
		return errFromListenAndServe

	case sig := <-shutdownSignal:
		appLogger.Info("Shutdown signal received.", zap.String("signal", sig.String()))

		// Graceful shutdown
		shutdownTimeout := 30 * time.Second
		if cfg.Environment == constants.EnvDevelopment {
			shutdownTimeout = 5 * time.Second
		}

		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer shutdownCancel()

		appLogger.Info("Attempting graceful server shutdown...")
		if shutdownErr := server.Shutdown(shutdownCtx); shutdownErr != nil {
			appLogger.Error("Graceful server shutdown failed.", zap.Error(shutdownErr))
			if closeErr := server.Close(); closeErr != nil {
				appLogger.Error("Forceful server close also failed.", zap.Error(closeErr))
				return fmt.Errorf("graceful shutdown failed: %w; forceful close also failed: %w", shutdownErr, closeErr)
			}
			return fmt.Errorf("graceful shutdown failed (fallback close attempted): %w", shutdownErr)
		}
		appLogger.Info("Server shutdown gracefully.")
	}

	// Cleanup resources
	cleanupResources(state, appLogger)

	appLogger.Info("Application run cleanup finished.")
	return nil
}

// main is the entry point of the application.
// It calls the run function and handles the final exit status.
func main() {
	// Version information
	if len(os.Args) > 1 && os.Args[1] == "version" {
		fmt.Printf("ASAM Backend %s (commit: %s, built: %s)\n", Version, Commit, BuildTime)
		return
	}

	// Print immediate startup message
	fmt.Println("ASAM Backend process starting...")
	fmt.Printf("Version: %s, Commit: %s, Built: %s\n", Version, Commit, BuildTime)
	fmt.Printf("PORT environment variable: %s\n", os.Getenv("PORT"))

	// Track exit code
	exitCode := 0

	// Run with proper signal handling
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer func() {
		cancel()
		if exitCode != 0 {
			os.Exit(exitCode)
		}
	}()

	if err := run(ctx); err != nil {
		// Use fmt.Fprintln for critical errors, as logger might not be available
		// or the error occurred before logger was fully set up.
		_, _ = fmt.Fprintln(os.Stderr, "Application run failed:", err)
		exitCode = 1
		return
	}
	fmt.Println("Application exited successfully.")
}

// emailServiceAdapter adapts EmailNotificationService to output.EmailService interface
type emailServiceAdapter struct {
	notificationService input.EmailNotificationService
}

// SendEmail implements output.EmailService
func (a *emailServiceAdapter) SendEmail(_ context.Context, _, _, _ string) error {
	// Since the EmailNotificationService doesn't have a generic SendEmail method,
	// we'll return an error indicating this should use specific methods
	return fmt.Errorf("please use specific email methods (SendVerificationEmail, SendPasswordResetEmail, etc.)")
}

// SendHTMLEmail implements output.EmailService
func (a *emailServiceAdapter) SendHTMLEmail(_ context.Context, _, _, _ string) error {
	// Since the EmailNotificationService doesn't have a generic SendHTMLEmail method,
	// we'll return an error indicating this should use specific methods
	return fmt.Errorf("please use specific email methods (SendVerificationEmail, SendPasswordResetEmail, etc.)")
}

// SendVerificationEmail implements output.EmailService
func (a *emailServiceAdapter) SendVerificationEmail(ctx context.Context, to, userName, verificationURL string) error {
	// Create a temporary user object with the necessary fields
	user := &models.User{
		Username: userName,
		Email:    to,
	}
	return a.notificationService.SendVerificationEmail(ctx, user, verificationURL)
}

// SendPasswordResetEmail implements output.EmailService
func (a *emailServiceAdapter) SendPasswordResetEmail(ctx context.Context, to, userName, resetURL string) error {
	// Create a temporary user object with the necessary fields
	user := &models.User{
		Username: userName,
		Email:    to,
	}
	return a.notificationService.SendPasswordResetEmail(ctx, user, resetURL)
}

// SendPasswordChangedEmail implements output.EmailService
func (a *emailServiceAdapter) SendPasswordChangedEmail(ctx context.Context, to, userName string) error {
	// Create a temporary user object with the necessary fields
	user := &models.User{
		Username: userName,
		Email:    to,
	}
	return a.notificationService.SendPasswordChangedEmail(ctx, user)
}
