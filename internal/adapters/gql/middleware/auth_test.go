package middleware

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.uber.org/zap"

	"github.com/javicabdev/asam-backend/pkg/constants"
)

// The login mutation is public, and the login rate limiter keys on the
// client address, so public operations must carry it in the context too.
func TestAuthMiddleware_PublicOperationCarriesClientInfo(t *testing.T) {
	var gotIP, gotUserAgent any
	next := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		gotIP = r.Context().Value(constants.IPContextKey)
		gotUserAgent = r.Context().Value(constants.UserAgentContextKey)
	})

	// Public operations never reach the auth service, so none is needed.
	handler := AuthMiddleware(nil, zap.NewNop())(next)

	body := `{"operationName":"Login","query":"mutation Login { login(input: {}) { accessToken } }"}`
	r := httptest.NewRequest(http.MethodPost, "/graphql", strings.NewReader(body))
	r.Header.Set("X-Forwarded-For", "1.2.3.4, 203.0.113.7")
	r.Header.Set("User-Agent", "test-agent")
	handler.ServeHTTP(httptest.NewRecorder(), r)

	if gotIP != "203.0.113.7" {
		t.Errorf("client IP in context = %v, want %q", gotIP, "203.0.113.7")
	}
	if gotUserAgent != "test-agent" {
		t.Errorf("user agent in context = %v, want %q", gotUserAgent, "test-agent")
	}
}
