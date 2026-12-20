package auth

import (
	"context"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/javicabdev/asam-backend/pkg/constants"
)

// Failed logins from one address must not lock the account for another one.
func TestLoginRateLimiter_LockoutIsPerIP(t *testing.T) {
	limiter := NewLoginRateLimiterWithConfig(zap.NewNop(), 3, time.Hour, time.Hour)

	attacker := context.WithValue(context.Background(), constants.IPContextKey, "198.51.100.9")
	owner := context.WithValue(context.Background(), constants.IPContextKey, "203.0.113.7")

	if allowed, _ := limiter.AllowLogin(attacker, "admin"); !allowed {
		t.Fatal("first attempt should be allowed")
	}

	// Attempts are spaced by a per-key burst limiter, so put the attacker's
	// entry into the locked state the third failed attempt would leave it in.
	limiter.mtx.Lock()
	limiter.attempts["admin:198.51.100.9"].lockedUntil = time.Now().Add(time.Hour)
	limiter.mtx.Unlock()

	if allowed, _ := limiter.AllowLogin(attacker, "admin"); allowed {
		t.Error("attacker address should be denied while locked out")
	}
	if allowed, _ := limiter.AllowLogin(owner, "admin"); !allowed {
		t.Error("a different address must still be allowed to log in")
	}
}

func TestLoginRateLimiter_KeyWithoutIP(t *testing.T) {
	limiter := NewLoginRateLimiterWithConfig(zap.NewNop(), 3, time.Hour, time.Hour)

	if got := limiter.getKey(context.Background(), "admin"); got != "admin:unknown" {
		t.Errorf("getKey() = %q, want %q", got, "admin:unknown")
	}
}
