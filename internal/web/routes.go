package web

// The BROWSER mux: sessions, cross-origin protection, RequireAuth (D-40).
// Its twin, the bearer-only /api/v1 mux, lives in apimux.go; nothing in this
// file registers an /api/ path and nothing in that file reads a cookie.

import (
	"net/http"
	"strings"
	"time"

	"github.com/S95F/gameVPSmanager/internal/auth"
	"github.com/S95F/gameVPSmanager/internal/instance"
)

// browserRoute is one row of the browser route table. The table exists as
// data — not just mux registrations — so tests can walk it:
// TestBrowserRoutesRequireSession hits every non-public row anonymously, and
// TestSSERoutesLiveUnderStreamPrefix holds every SSE row under /stream/.
type browserRoute struct {
	// method is the one HTTP method the route answers; empty means any, which
	// only the catch-all uses.
	method  string
	pattern string
	// public routes are reachable without a session: the login and enrolment
	// pages, and the catch-all 404, which reads nothing (web-dashboard-3).
	// /healthz and /static are registered outside this mux, in Handler.
	public bool
	// sse routes serve text/event-stream and must live under /stream/ so the
	// Caddy stream matcher can never drift (D-38).
	sse     bool
	handler func(s *Server, w http.ResponseWriter, r *http.Request)
}

var browserRoutes = []browserRoute{
	// ── Public: login, enrolment and the 404 ────────────────────────────────
	{method: "GET", pattern: "/login", public: true, handler: (*Server).handleLoginForm},
	{method: "POST", pattern: "/login", public: true, handler: (*Server).handleLoginSubmit},
	{method: "GET", pattern: "/login/totp", public: true, handler: (*Server).handleTOTPForm},
	{method: "POST", pattern: "/login/totp", public: true, handler: (*Server).handleTOTPSubmit},
	// Enrolment is reached by a single-use invite URL: anonymous by nature,
	// authenticated by the token itself (web-dashboard-6).
	{method: "GET", pattern: "/enrol", public: true, handler: (*Server).handleEnrolForm},
	{method: "POST", pattern: "/enrol", public: true, handler: (*Server).handleEnrolSubmit},
	// The catch-all: an address nothing else serves gets the 404 page rather
	// than the mux's bare line of text. Every real route is a more specific
	// pattern and wins; this one touches no backend, so it tells an anonymous
	// visitor exactly what the bare 404 did — nothing. It answers every
	// method: registered for GET alone, the mux met a POST to an unknown
	// address with "405, try GET", and GET there is a 404.
	{pattern: "/", public: true, handler: (*Server).handleNotFound},

	// ── Session required ────────────────────────────────────────────────────
	{method: "POST", pattern: "/logout", handler: (*Server).handleLogout},
	{method: "GET", pattern: "/{$}", handler: (*Server).handleRoot},
	{method: "GET", pattern: "/instances", handler: (*Server).handleInstanceList},
	{method: "GET", pattern: "/i/{name}", handler: (*Server).handleInstanceDetail},
	{method: "GET", pattern: "/i/{name}/console", handler: (*Server).handleConsoleView},
	// The send box: an ordinary form POST, so CSRF, RBAC and the audit path
	// apply through exactly the same middleware as every other mutation —
	// never a WebSocket (§16.5, §16.6).
	{method: "POST", pattern: "/i/{name}/console", handler: (*Server).handleConsoleSend},
	{method: "GET", pattern: "/stream/i/{name}/console", sse: true, handler: (*Server).handleConsoleStream},

	// Form POSTs are answered with 303 and a flash; nothing dispatches in
	// this build (U3 — see handleFormLifecycle).
	{method: "POST", pattern: "/i/{name}/start", handler: (*Server).handleFormStart},
	{method: "POST", pattern: "/i/{name}/stop", handler: (*Server).handleFormStop},
	{method: "POST", pattern: "/i/{name}/restart", handler: (*Server).handleFormRestart},
}

// buildBrowserMux assembles the browser handler chain, outermost first:
// LoadSession → CrossOriginProtection → (per-route) RequireAuth → handler
// (§16.2). CrossOriginProtection replaces per-form CSRF tokens: it compares
// Origin against Host, which works unchanged behind Caddy and needs
// cfg.TrustedOrigins behind a proxy that rewrites Host (§17.3).
func buildBrowserMux(s *Server) http.Handler {
	mux := http.NewServeMux()
	for _, rt := range browserRoutes {
		rt := rt
		var h http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rt.handler(s, w, r)
		})
		if strings.Contains(rt.pattern, "{name}") {
			// Inside RequireAuth: an anonymous visitor is still sent to sign
			// in and learns nothing about which names are legal.
			h = instanceNamed(h, renderInstanceNotFound)
		}
		if !rt.public {
			h = auth.RequireAuth(h)
			if rt.method == "POST" && rt.pattern != "/logout" {
				h = noteSignedOut(h)
			}
		}
		pattern := rt.pattern
		if rt.method != "" {
			pattern = rt.method + " " + pattern
		}
		mux.Handle(pattern, h)
	}

	protection := http.NewCrossOriginProtection()
	for _, origin := range s.cfg.TrustedOrigins {
		// Validated in New; an error here would be a programming error.
		_ = protection.AddTrustedOrigin(origin)
	}
	return s.sessions.LoadSession(protection.Handler(mux))
}

// instanceNamed wraps a route whose pattern carries {name}. A name that
// cannot be an instance — "A", "Bad_Name", "../../etc" — is answered as the
// missing server it is, before any backend sees it. The backends derive a
// socket path or a unit name from the name, and that derivation panics on a
// bad one (instance.MustValidName): in this process that was a stack trace
// per request, and through console.send it was gvmd itself going down.
func instanceNamed(next http.Handler, notFound func(http.ResponseWriter, *http.Request, string)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if name := r.PathValue("name"); instance.ValidateName(name) != nil {
			notFound(w, r, name)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// signedOutNotice is what someone reads after signing back in when a button
// press met an expired session: the press itself was dropped.
const signedOutNotice = "You were signed out before that went through, so nothing was changed. Try it again."

// signedOutNoticeTTL has to cover a password and an authenticator code being
// typed; the pending-login step allows five minutes on its own.
const signedOutNoticeTTL = 10 * time.Minute

// noteSignedOut wraps a mutation route. RequireAuth sends an anonymous POST
// to the login page and then back to the page the form was on — it cannot
// replay the POST — so without a word the person lands there with no sign of
// whether their Restart happened. This queues that word. Signing out is the
// one mutation left alone: an expired session there needs no apology.
func noteSignedOut(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := auth.FromContext(r.Context()); !ok {
			setFlashFor(w, signedOutNotice, signedOutNoticeTTL)
		}
		next.ServeHTTP(w, r)
	})
}

// handleRoot redirects / to the instance list.
func (s *Server) handleRoot(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, "/instances", http.StatusFound)
}
