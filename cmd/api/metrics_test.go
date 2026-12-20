package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestMetricsHandler(t *testing.T) {
	served := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	tests := []struct {
		name       string
		token      string
		authHeader string
		wantStatus int
	}{
		{name: "no token configured disables the endpoint", token: "", authHeader: "", wantStatus: http.StatusNotFound},
		{name: "blank token disables the endpoint", token: "  \n", authHeader: "Bearer ", wantStatus: http.StatusNotFound},
		{name: "missing header is rejected", token: "s3cret", authHeader: "", wantStatus: http.StatusUnauthorized},
		{name: "wrong token is rejected", token: "s3cret", authHeader: "Bearer other", wantStatus: http.StatusUnauthorized},
		{name: "token without scheme is rejected", token: "s3cret", authHeader: "s3cret", wantStatus: http.StatusUnauthorized},
		{name: "matching token is served", token: "s3cret", authHeader: "Bearer s3cret", wantStatus: http.StatusOK},
		{name: "configured token is trimmed", token: "s3cret\n", authHeader: "Bearer s3cret", wantStatus: http.StatusOK},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
			if tt.authHeader != "" {
				req.Header.Set("Authorization", tt.authHeader)
			}
			rec := httptest.NewRecorder()

			metricsHandler(tt.token, served).ServeHTTP(rec, req)

			if rec.Code != tt.wantStatus {
				t.Errorf("status = %d, want %d", rec.Code, tt.wantStatus)
			}
		})
	}
}
