package web

import (
	"net"
	"net/http"
	"time"
)

// NewServer returns an http.Server for h with timeouts that stop slow or idle
// clients from holding connections open. It sets no read or write timeout,
// so large uploads and downloads aren't cut off.
func NewServer(h http.Handler) *http.Server {
	return &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
}

// HTTPSRedirect returns a handler that redirects every request to the same
// path over HTTPS on host. Passing the full MagicDNS name sends visitors who
// typed a short name (http://docs/) to the name the TLS certificate is valid
// for. If host is empty, the request's own host is used.
func HTTPSRedirect(host string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		target := host
		if target == "" {
			target = r.Host
			if h, _, err := net.SplitHostPort(target); err == nil {
				target = h
			}
		}
		http.Redirect(w, r, "https://"+target+r.URL.RequestURI(), http.StatusPermanentRedirect)
	})
}
