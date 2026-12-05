package server

import "net/http"

// InsecureNoAuth lets every request through. It exists only so the file API
// can be tried on localhost before M2 adds token and signed-URL checks, and
// is selected solely by the agent's -dev-no-auth flag.
type InsecureNoAuth struct{}

func (InsecureNoAuth) Bearer(next http.Handler) http.Handler { return next }

func (InsecureNoAuth) SignedURL(string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler { return next }
}
