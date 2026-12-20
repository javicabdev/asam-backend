package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"go.uber.org/zap"
	"golang.org/x/time/rate"
)

// A caller must not get a fresh bucket by changing the X-Forwarded-For
// entries it controls, and must not spend another caller's bucket either.
func TestRateLimiter_KeysOnTrustedAddress(t *testing.T) {
	limiter := NewRateLimiter(rate.Limit(0.001), 1, time.Hour, zap.NewNop())
	handler := limiter.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	send := func(forwardedFor string) int {
		r := httptest.NewRequest(http.MethodPost, "/graphql", nil)
		r.Header.Set("X-Forwarded-For", forwardedFor)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w.Code
	}

	if got := send("1.1.1.1, 203.0.113.7"); got != http.StatusOK {
		t.Fatalf("first request = %d, want %d", got, http.StatusOK)
	}
	if got := send("2.2.2.2, 203.0.113.7"); got != http.StatusTooManyRequests {
		t.Errorf("same address with a different forged entry = %d, want %d", got, http.StatusTooManyRequests)
	}
	if got := send("1.1.1.1, 198.51.100.9"); got != http.StatusOK {
		t.Errorf("another address reusing the forged entry = %d, want %d", got, http.StatusOK)
	}
}
