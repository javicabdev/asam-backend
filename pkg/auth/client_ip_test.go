package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestClientIP(t *testing.T) {
	tests := []struct {
		name       string
		forwarded  []string
		remoteAddr string
		want       string
	}{
		{name: "no header uses the peer address", remoteAddr: "192.0.2.10:51234", want: "192.0.2.10"},
		{name: "peer address without port", remoteAddr: "192.0.2.10", want: "192.0.2.10"},
		{name: "single entry", forwarded: []string{"203.0.113.7"}, remoteAddr: "10.0.0.1:1", want: "203.0.113.7"},
		{
			name:       "client supplied entries are ignored",
			forwarded:  []string{"1.2.3.4, 5.6.7.8, 203.0.113.7"},
			remoteAddr: "10.0.0.1:1",
			want:       "203.0.113.7",
		},
		{
			name:       "last header line wins",
			forwarded:  []string{"1.2.3.4", "5.6.7.8, 203.0.113.7"},
			remoteAddr: "10.0.0.1:1",
			want:       "203.0.113.7",
		},
		{name: "empty last entry falls back to the peer", forwarded: []string{"1.2.3.4, "}, remoteAddr: "192.0.2.10:1", want: "192.0.2.10"},
		{name: "ipv6 peer", remoteAddr: "[2001:db8::1]:443", want: "2001:db8::1"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/graphql", nil)
			r.RemoteAddr = tt.remoteAddr
			for _, v := range tt.forwarded {
				r.Header.Add("X-Forwarded-For", v)
			}

			if got := ClientIP(r); got != tt.want {
				t.Errorf("ClientIP() = %q, want %q", got, tt.want)
			}
		})
	}
}
