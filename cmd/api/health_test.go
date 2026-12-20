package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

type fakePinger struct {
	ping func(ctx context.Context) error
}

func (f fakePinger) PingContext(ctx context.Context) error { return f.ping(ctx) }

func TestHealthReadyHandler(t *testing.T) {
	tests := []struct {
		name       string
		source     func() (dbPinger, error)
		wantStatus int
		wantBody   string
	}{
		{
			name:       "initialization not finished",
			source:     func() (dbPinger, error) { return nil, errNotInitialized },
			wantStatus: http.StatusServiceUnavailable,
			wantBody:   "Database not ready",
		},
		{
			name: "database answers the ping",
			source: func() (dbPinger, error) {
				return fakePinger{ping: func(context.Context) error { return nil }}, nil
			},
			wantStatus: http.StatusOK,
			wantBody:   "Ready",
		},
		{
			name: "database ping fails",
			source: func() (dbPinger, error) {
				return fakePinger{ping: func(context.Context) error { return errors.New("connection refused") }}, nil
			},
			wantStatus: http.StatusServiceUnavailable,
			wantBody:   "Database not ready",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/health/ready", nil)

			healthReadyHandler(tt.source)(rec, req)

			if rec.Code != tt.wantStatus {
				t.Errorf("status = %d, want %d", rec.Code, tt.wantStatus)
			}
			if got := rec.Body.String(); got != tt.wantBody {
				t.Errorf("body = %q, want %q", got, tt.wantBody)
			}
		})
	}
}

func TestHealthReadyHandlerBoundsThePing(t *testing.T) {
	var deadline time.Time
	var hasDeadline bool
	source := func() (dbPinger, error) {
		return fakePinger{ping: func(ctx context.Context) error {
			deadline, hasDeadline = ctx.Deadline()
			return nil
		}}, nil
	}

	start := time.Now()
	healthReadyHandler(source)(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/health/ready", nil))

	if !hasDeadline {
		t.Fatal("ping context has no deadline")
	}
	if limit := start.Add(readinessPingTimeout + time.Second); deadline.After(limit) {
		t.Errorf("ping deadline %v is later than %v", deadline, limit)
	}
}

func TestReadinessPingerBeforeInitialization(t *testing.T) {
	state := &appState{}

	if _, err := state.readinessPinger(); !errors.Is(err, errNotInitialized) {
		t.Errorf("err = %v, want %v", err, errNotInitialized)
	}
}

func TestHealthLiveHandlerDoesNotNeedDatabase(t *testing.T) {
	rec := httptest.NewRecorder()

	healthLiveHandler(rec, httptest.NewRequest(http.MethodGet, "/health/live", nil))

	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want %d", rec.Code, http.StatusOK)
	}
}
