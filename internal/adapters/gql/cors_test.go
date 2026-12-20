package gql

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCORSMiddleware(t *testing.T) {
	const frontend = "https://mutuaasam.org"

	tests := []struct {
		name        string
		method      string
		origin      string
		wantAllowed bool
		wantReached bool
	}{
		{name: "allowed origin", method: http.MethodPost, origin: frontend, wantAllowed: true, wantReached: true},
		{name: "allowed origin preflight", method: http.MethodOptions, origin: frontend, wantAllowed: true},
		{name: "unknown origin", method: http.MethodPost, origin: "https://evil.example", wantReached: true},
		{name: "unknown origin preflight", method: http.MethodOptions, origin: "https://evil.example"},
		{name: "lookalike origin", method: http.MethodPost, origin: "https://mutuaasam.org.evil.example", wantReached: true},
		{name: "null origin", method: http.MethodPost, origin: "null", wantReached: true},
		{name: "no origin", method: http.MethodPost, wantReached: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reached := false
			handler := corsMiddleware([]string{frontend})(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				reached = true
			}))

			r := httptest.NewRequest(tt.method, "/graphql", nil)
			if tt.origin != "" {
				r.Header.Set("Origin", tt.origin)
			}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)

			wantOrigin, wantCredentials := "", ""
			if tt.wantAllowed {
				wantOrigin, wantCredentials = tt.origin, "true"
			}
			if got := w.Header().Get("Access-Control-Allow-Origin"); got != wantOrigin {
				t.Errorf("Access-Control-Allow-Origin = %q, want %q", got, wantOrigin)
			}
			if got := w.Header().Get("Access-Control-Allow-Credentials"); got != wantCredentials {
				t.Errorf("Access-Control-Allow-Credentials = %q, want %q", got, wantCredentials)
			}
			if got := w.Header().Get("Vary"); got != "Origin" {
				t.Errorf("Vary = %q, want %q", got, "Origin")
			}
			if reached != tt.wantReached {
				t.Errorf("next handler reached = %v, want %v", reached, tt.wantReached)
			}
		})
	}
}
