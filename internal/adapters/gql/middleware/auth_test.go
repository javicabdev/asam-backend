package middleware

import (
	"io"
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

// What decides whether a request needs a session is the fields it selects,
// never the operation name the client chose.
func TestAuthMiddleware_PublicAccessIsDecidedByRequestedFields(t *testing.T) {
	tests := []struct {
		name          string
		body          string
		wantStatus    int
		wantReachNext bool
	}{
		{
			name:          "login mutation",
			body:          `{"operationName":"Login","query":"mutation Login($i: LoginInput!) { login(input: $i) { accessToken } }"}`,
			wantStatus:    http.StatusOK,
			wantReachNext: true,
		},
		{
			name:          "public field under any operation name",
			body:          `{"operationName":"Renew","query":"mutation Renew($i: RefreshTokenInput!) { refreshToken(input: $i) { accessToken } }"}`,
			wantStatus:    http.StatusOK,
			wantReachNext: true,
		},
		{
			name:          "anonymous public query",
			body:          `{"query":"{ health ping }"}`,
			wantStatus:    http.StatusOK,
			wantReachNext: true,
		},
		{
			name:          "public field behind an alias and fragments",
			body:          `{"query":"query { ...F ... on Query { p: ping } } fragment F on Query { health __typename }"}`,
			wantStatus:    http.StatusOK,
			wantReachNext: true,
		},
		{
			name:       "private field under a public operation name",
			body:       `{"operationName":"Login","query":"query Login { listMembers { nodes { id } } }"}`,
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "private field aliased to a public name",
			body:       `{"query":"query Login { login: listMembers { nodes { id } } }"}`,
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "public and private fields together",
			body:       `{"operationName":"Health","query":"query Health { health listMembers { nodes { id } } }"}`,
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "private field hidden in a fragment",
			body:       `{"query":"query Ping { ping ...F } fragment F on Query { listMembers { nodes { id } } }"}`,
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "private field hidden in an inline fragment",
			body:       `{"query":"query Ping { ... on Query { listMembers { nodes { id } } } }"}`,
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "operationName selects the private operation of two",
			body:       `{"operationName":"B","query":"query Login { health } query B { listMembers { nodes { id } } }"}`,
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "unknown fragment",
			body:       `{"query":"query Login { ...Missing }"}`,
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "fragment cycle",
			body:       `{"query":"query Login { ...A } fragment A on Query { ...B } fragment B on Query { ...A }"}`,
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "subscription",
			body:       `{"query":"subscription Login { health }"}`,
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "operationName not in the document",
			body:       `{"operationName":"Login","query":"query Other { health }"}`,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "several operations and no operationName",
			body:       `{"query":"query A { health } query B { ping }"}`,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "unparsable query",
			body:       `{"operationName":"Login","query":"mutation Login { login("}`,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "no query",
			body:       `{"operationName":"Login"}`,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "body is not JSON",
			body:       `mutation Login { login }`,
			wantStatus: http.StatusBadRequest,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reached := false
			next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				reached = true
				w.WriteHeader(http.StatusOK)
			})

			// No Authorization header is sent, so private operations are
			// rejected before the auth service is ever used.
			handler := AuthMiddleware(nil, zap.NewNop())(next)

			r := httptest.NewRequest(http.MethodPost, "/graphql", strings.NewReader(tt.body))
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)

			if w.Code != tt.wantStatus {
				t.Errorf("status = %d, want %d (body: %s)", w.Code, tt.wantStatus, w.Body.String())
			}
			if reached != tt.wantReachNext {
				t.Errorf("next handler reached = %v, want %v", reached, tt.wantReachNext)
			}
		})
	}
}

// The handlers after the middleware must still be able to read the body.
func TestAuthMiddleware_LeavesBodyReadable(t *testing.T) {
	const body = `{"query":"{ health }"}`

	var got string
	next := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = string(b)
	})

	r := httptest.NewRequest(http.MethodPost, "/graphql", strings.NewReader(body))
	AuthMiddleware(nil, zap.NewNop())(next).ServeHTTP(httptest.NewRecorder(), r)

	if got != body {
		t.Errorf("body seen by next handler = %q, want %q", got, body)
	}
}
