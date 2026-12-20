package auth

import (
	"net"
	"net/http"
	"strings"
)

// ClientIP returns the address rate limits and audit logs should attribute a
// request to.
//
// Behind Cloud Run the front end appends the address it accepted the
// connection from to X-Forwarded-For, so the last entry is the only one the
// caller cannot choose. Everything before it is sent by the client and must
// not be used as an identity. Without the header (local runs) the peer
// address of the connection is used.
func ClientIP(r *http.Request) string {
	if values := r.Header.Values("X-Forwarded-For"); len(values) > 0 {
		entries := strings.Split(values[len(values)-1], ",")
		if ip := strings.TrimSpace(entries[len(entries)-1]); ip != "" {
			return ip
		}
	}

	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return strings.TrimSpace(r.RemoteAddr)
	}
	return host
}
