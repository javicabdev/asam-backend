// Package config proporciona funcionalidades para cargar y gestionar la configuración de la aplicación
// desde variables de entorno o archivos .env.
package config

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/joho/godotenv"
	envconfigpkg "github.com/sethvargo/go-envconfig"

	"github.com/javicabdev/asam-backend/pkg/errors"
)

// Config define las variables de entorno que tu aplicación necesita.
type Config struct {
	// Configuración general
	Environment string `env:"ENVIRONMENT,default=development"`
	Port        string `env:"PORT,default=8080"`

	// Configuración de la base de datos
	DBHost     string `env:"DB_HOST,default=localhost"`
	DBPort     string `env:"DB_PORT,default=5432"`
	DBUser     string `env:"DB_USER,default=postgres"`
	DBPassword string `env:"DB_PASSWORD,default=postgres"`
	DBName     string `env:"DB_NAME,default=asam_db"`
	DBSSLMode  string `env:"DB_SSL_MODE,default=disable"`

	// Pool de conexiones
	DBMaxIdleConns    int           `env:"DB_MAX_IDLE_CONNS,default=10"`
	DBMaxOpenConns    int           `env:"DB_MAX_OPEN_CONNS,default=100"`
	DBConnMaxLifetime time.Duration `env:"DB_CONN_MAX_LIFETIME,default=1h"`

	// Configuración JWT
	JWTAccessSecret  string        `env:"JWT_ACCESS_SECRET,required"`
	JWTRefreshSecret string        `env:"JWT_REFRESH_SECRET,required"`
	JWTAccessTTL     time.Duration `env:"JWT_ACCESS_TTL,default=15m"`
	JWTRefreshTTL    time.Duration `env:"JWT_REFRESH_TTL,default=168h"`

	// Límites de tasa
	RateLimitRPS     float64       `env:"RATE_LIMIT_RPS,default=10"`
	RateLimitBurst   int           `env:"RATE_LIMIT_BURST,default=20"`
	RateLimitCleanup time.Duration `env:"RATE_LIMIT_CLEANUP,default=1h"`

	// Login Rate Limiting
	LoginMaxAttempts     int           `env:"LOGIN_MAX_ATTEMPTS,default=5"`
	LoginLockoutDuration time.Duration `env:"LOGIN_LOCKOUT_DURATION,default=15m"`
	LoginWindowDuration  time.Duration `env:"LOGIN_WINDOW_DURATION,default=5m"`

	// Configuraciones de MailerSend (nuevo servicio de email)
	MailerSendAPIKey    string `env:"MAILERSEND_API_KEY,required"`
	MailerSendFromEmail string `env:"MAILERSEND_FROM_EMAIL,default=noreply@asam.org"`
	MailerSendFromName  string `env:"MAILERSEND_FROM_NAME,default=ASAM"`

	// Configuraciones de monitoreo y rendimiento
	EnableProfiling       bool          `env:"ENABLE_PROFILING,default=false"`
	ProfilingPort         string        `env:"PROFILING_PORT,default=6060"`
	LogSlowQueries        bool          `env:"LOG_SLOW_QUERIES,default=true"`
	SlowQueryThreshold    time.Duration `env:"SLOW_QUERY_THRESHOLD,default=100ms"`
	LogSlowResolvers      bool          `env:"LOG_SLOW_RESOLVERS,default=true"`
	SlowResolverThreshold time.Duration `env:"SLOW_RESOLVER_THRESHOLD,default=100ms"`
	MemProfileDir         string        `env:"MEM_PROFILE_DIR,default=logs/memory-profiles"`
	MemAlertThreshold     uint64        `env:"MEM_ALERT_THRESHOLD,default=200"`    // MB
	MemCriticalThreshold  uint64        `env:"MEM_CRITICAL_THRESHOLD,default=500"` // MB
	// MetricsToken is the bearer token required by /metrics. Empty disables the endpoint.
	MetricsToken string `env:"METRICS_TOKEN"`

	// Configuración de GraphQL
	GQLComplexityLimit     int `env:"GQL_COMPLEXITY_LIMIT,default=1000"`
	GQLConcurrentResolvers int `env:"GQL_CONCURRENT_RESOLVERS,default=10"`

	// Configuración de tokens
	MaxTokensPerUser     int           `env:"MAX_TOKENS_PER_USER,default=5"`
	TokenCleanupEnabled  bool          `env:"TOKEN_CLEANUP_ENABLED,default=true"`
	TokenCleanupInterval time.Duration `env:"TOKEN_CLEANUP_INTERVAL,default=24h"`

	// Sliding Expiration Configuration
	TokenSlidingExpiration   bool          `env:"TOKEN_SLIDING_EXPIRATION,default=true"`
	TokenSlidingWindow       time.Duration `env:"TOKEN_SLIDING_WINDOW,default=24h"`         // Tiempo para extender el token
	TokenAbsoluteMaxLifetime time.Duration `env:"TOKEN_ABSOLUTE_MAX_LIFETIME,default=720h"` // 30 días límite absoluto
	TokenInactivityTimeout   time.Duration `env:"TOKEN_INACTIVITY_TIMEOUT,default=168h"`    // 7 días sin uso = expiración

	// URL base de la aplicación
	BaseURL string `env:"BASE_URL,default=http://localhost:5173"`

	// Extra browser origins allowed to call the API, comma separated.
	// BASE_URL is always allowed.
	CORSAllowedOrigins string `env:"CORS_ALLOWED_ORIGINS"`

	// Configuración de backups automáticos
	BackupEnabled      bool          `env:"BACKUP_ENABLED,default=false"`
	BackupInterval     time.Duration `env:"BACKUP_INTERVAL,default=24h"`            // Backup diario recomendado
	BackupStorageType  string        `env:"BACKUP_STORAGE_TYPE,default=filesystem"` // filesystem or gcs
	BackupDir          string        `env:"BACKUP_DIR,default=./var/asam-backups"`
	BackupGCSBucket    string        `env:"BACKUP_GCS_BUCKET,default=asam-db-backups"`
	BackupGCSPrefix    string        `env:"BACKUP_GCS_PREFIX,default="`
	BackupMaxRetention int           `env:"BACKUP_MAX_RETENTION,default=0"` // 0 = no eliminar (usar GCS lifecycle)
	BackupEnvironment  string        `env:"BACKUP_ENVIRONMENT,default=production"`
}

// BackupJobConfig is the configuration of the one-shot backup command.
// It is a subset of Config on purpose: the job needs neither JWT secrets nor
// the mail API key, so it does not have to be given them.
type BackupJobConfig struct {
	DBHost     string `env:"DB_HOST,default=localhost"`
	DBPort     string `env:"DB_PORT,default=5432"`
	DBUser     string `env:"DB_USER,default=postgres"`
	DBPassword string `env:"DB_PASSWORD,default=postgres"`
	DBName     string `env:"DB_NAME,default=asam_db"`

	BackupStorageType  string `env:"BACKUP_STORAGE_TYPE,default=filesystem"`
	BackupDir          string `env:"BACKUP_DIR,default=./var/asam-backups"`
	BackupGCSBucket    string `env:"BACKUP_GCS_BUCKET,default=asam-db-backups"`
	BackupGCSPrefix    string `env:"BACKUP_GCS_PREFIX,default="`
	BackupMaxRetention int    `env:"BACKUP_MAX_RETENTION,default=0"`
	BackupEnvironment  string `env:"BACKUP_ENVIRONMENT,default=production"`
}

// LoadBackupJobConfig loads the configuration of the one-shot backup command.
func LoadBackupJobConfig() (*BackupJobConfig, error) {
	_ = godotenv.Load()

	var c BackupJobConfig
	if err := envconfigpkg.Process(context.Background(), &c); err != nil {
		return nil, errors.InternalError("failed to parse backup env config", err)
	}
	return &c, nil
}

// LoadConfig carga las variables de entorno y las mapea a la estructura Config.
// Sigue el patrón 12-Factor App:
// - En desarrollo local: lee de .env (si existe) vía godotenv
// - En Docker: las variables vienen del .env cargado por Docker Compose
// - En producción: lee directamente de las variables de entorno del sistema
func LoadConfig() (*Config, error) {
	// Intentar cargar .env si existe (principalmente para desarrollo local)
	// godotenv.Load() busca .env por defecto y falla silenciosamente si no existe
	_ = godotenv.Load()

	ctx := context.Background()
	var c Config
	if err := envconfigpkg.Process(ctx, &c); err != nil {
		return nil, errors.InternalError("failed to parse env config", err)
	}

	// Validar la configuración para producción
	if c.Environment == "production" {
		if c.JWTAccessSecret == "your-access-secret" || c.JWTRefreshSecret == "your-refresh-secret" {
			return nil, errors.InternalError("JWT secrets must be changed for production", nil)
		}

		if c.MailerSendAPIKey == "" {
			return nil, errors.InternalError("MailerSend API key must be set for production", nil)
		}
	}

	return &c, nil
}

// AllowedOrigins returns the browser origins that may call the API with
// credentials: the frontend (BASE_URL) plus CORS_ALLOWED_ORIGINS.
func (c *Config) AllowedOrigins() []string {
	candidates := append([]string{c.BaseURL}, strings.Split(c.CORSAllowedOrigins, ",")...)

	origins := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		origin := strings.TrimRight(strings.TrimSpace(candidate), "/")
		if origin != "" && !slices.Contains(origins, origin) {
			origins = append(origins, origin)
		}
	}
	return origins
}
