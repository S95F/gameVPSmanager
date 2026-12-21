package web

// What a person actually meets on the pages: a refusal shown where it was
// earned, a button that is not offered to a role that cannot use it, an error
// that is still a page, a status that can be read at a glance and stays
// current, and a session that ran out mid-click.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/S95F/gameVPSmanager/internal/auth"
	consolepkg "github.com/S95F/gameVPSmanager/internal/console"
	"github.com/S95F/gameVPSmanager/internal/lifecycle"
)

// phasedInstances is an InstanceQuerier whose fixtures carry phases.
type phasedInstances []InstanceSummary

func (p phasedInstances) ListInstances(context.Context) ([]InstanceSummary, error) {
	return append([]InstanceSummary(nil), p...), nil
}

func (p phasedInstances) GetInstance(_ context.Context, name string) (*InstanceDetail, error) {
	for _, inst := range p {
		if inst.Name == name {
			return &InstanceDetail{Name: inst.Name, Game: inst.Game, Status: inst.Status, Phase: inst.Phase}, nil
		}
	}
	return nil, ErrInstanceNotFound
}

// failingInstances is a backend that answers every read with one error.
type failingInstances struct{ err error }

func (f failingInstances) ListInstances(context.Context) ([]InstanceSummary, error) {
	return nil, f.err
}

func (f failingInstances) GetInstance(context.Context, string) (*InstanceDetail, error) {
	return nil, f.err
}

// downSessions is a session store that is not answering.
type downSessions struct{}

func (downSessions) LookupSession(context.Context, string) (*auth.Session, error) {
	return nil, auth.ErrStoreUnavailable
}

func get(h http.Handler, target, sessionID string, mutate func(*http.Request)) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", target, nil)
	if sessionID != "" {
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: sessionID})
	}
	if mutate != nil {
		mutate(req)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// flashCookieOf returns the flash cookie a response queued, for replaying.
func flashCookieOf(rec *httptest.ResponseRecorder) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == flashCookie && c.MaxAge >= 0 && c.Value != "" {
			return c
		}
	}
	return nil
}

// ── The console answers on the console page ──────────────────────────────────

// TestConsolePageShowsItsFlash: a refused `quit` used to reload the console
// with no word, and the refusal surfaced later on whichever page was opened
// next. It must be shown on the page it was typed into, once.
func TestConsolePageShowsItsFlash(t *testing.T) {
	h := consoleServer(t, &stubStreamer{}, &recordingDispatcher{})

	sent := postConsole(h, "s1", "quit")
	flash := flashCookieOf(sent)
	if flash == nil {
		t.Fatal("the refused send queued no flash")
	}

	page := get(h, "/i/pz-main/console", "s1", func(r *http.Request) { r.AddCookie(flash) })
	if page.Code != http.StatusOK {
		t.Fatalf("console page = %d, want 200", page.Code)
	}
	body := page.Body.String()
	if !strings.Contains(body, "Stop button") {
		t.Error("the console page did not show the refusal it was redirected with")
	}
	if !strings.Contains(body, `href="/i/pz-main"`) {
		t.Error("the refusal points at the Stop button, so the page needs the link to where it lives")
	}
	cleared := false
	for _, c := range page.Result().Cookies() {
		if c.Name == flashCookie && c.MaxAge < 0 {
			cleared = true
		}
	}
	if !cleared {
		t.Error("the flash was shown but not cleared; it would repeat on the next page")
	}
}

// TestPollLeavesTheFlashAlone: live.js re-fetches the page in the background.
// That request must not eat a message meant for the tab that pressed a button.
func TestPollLeavesTheFlashAlone(t *testing.T) {
	s, _ := newTestServer(t, nil)
	h := s.Handler()

	rec := httptest.NewRecorder()
	setFlash(rec, "Restart requested.")
	flash := flashCookieOf(rec)

	poll := get(h, "/instances", "s1", func(r *http.Request) {
		r.AddCookie(flash)
		r.Header.Set(pollHeader, "1")
	})
	if strings.Contains(poll.Body.String(), "Restart requested.") {
		t.Error("a background poll rendered the flash")
	}
	for _, c := range poll.Result().Cookies() {
		if c.Name == flashCookie {
			t.Error("a background poll cleared the flash cookie")
		}
	}
}

// ── A role is shown what it can do ───────────────────────────────────────────

// TestViewerSeesDisabledButtonsWithTheReason: a viewer was drawn three live
// buttons that each answered a bare 403. They are drawn disabled, with why.
func TestViewerSeesDisabledButtonsWithTheReason(t *testing.T) {
	s, _ := newTestServer(t, func(c *Config) { c.Dispatcher = &recordingDispatcher{} })
	h := s.Handler()

	viewer := get(h, "/i/pz-main", "s2", nil).Body.String()
	for _, verb := range lifecycleVerbs {
		if strings.Contains(viewer, `action="/i/pz-main/`+verb+`"`) {
			t.Errorf("a viewer is offered a live %s form", verb)
		}
	}
	if !strings.Contains(viewer, "disabled") {
		t.Error("a viewer should see the buttons disabled, not missing")
	}
	if !strings.Contains(viewer, "Your role (viewer) may not start, stop or restart this server") {
		t.Errorf("a viewer is not told why the buttons are disabled:\n%s", viewer)
	}

	operator := get(h, "/i/pz-main", "s1", nil).Body.String()
	for _, verb := range lifecycleVerbs {
		if !strings.Contains(operator, `action="/i/pz-main/`+verb+`"`) {
			t.Errorf("an operator lost the %s form", verb)
		}
	}
	if strings.Contains(operator, "Your role") || strings.Contains(operator, "disabled") {
		t.Error("an operator is shown a restriction that does not apply")
	}
}

// TestViewerConsoleHasNoSendBox: the same rule for the console's send box.
func TestViewerConsoleHasNoSendBox(t *testing.T) {
	h := consoleServer(t, &stubStreamer{}, &recordingDispatcher{})

	viewer := get(h, "/i/pz-main/console", "s2", nil).Body.String()
	if strings.Contains(viewer, `class="console-send"`) {
		t.Error("a viewer is offered the send box")
	}
	if !strings.Contains(viewer, "may not type into it") {
		t.Error("a viewer is not told the console is read-only for them")
	}
	if operator := get(h, "/i/pz-main/console", "s1", nil).Body.String(); !strings.Contains(operator, `class="console-send"`) {
		t.Error("an operator lost the send box")
	}
}

// ── An error is still a page ─────────────────────────────────────────────────

func isHTMLPage(rec *httptest.ResponseRecorder) bool {
	return strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") &&
		strings.Contains(rec.Body.String(), "<main>")
}

// TestRefusalsAndMissingPagesAreNavigable: 403 and 404 used to be one line of
// plain text with no way back.
func TestRefusalsAndMissingPagesAreNavigable(t *testing.T) {
	s, _ := newTestServer(t, func(c *Config) { c.Dispatcher = &recordingDispatcher{} })
	h := s.Handler()

	forbidden := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/i/pz-main/stop", nil)
	req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "s2"})
	h.ServeHTTP(forbidden, req)
	if forbidden.Code != http.StatusForbidden || !isHTMLPage(forbidden) {
		t.Errorf("viewer stop = %d %q, want a 403 page", forbidden.Code, forbidden.Header().Get("Content-Type"))
	}

	for _, target := range []string{"/i/typo", "/i/typo/console", "/no/such/page", "/i/pz-main/restart"} {
		rec := get(h, target, "s1", nil)
		if rec.Code != http.StatusNotFound || !isHTMLPage(rec) {
			t.Errorf("GET %s = %d %q, want a 404 page", target, rec.Code, rec.Header().Get("Content-Type"))
			continue
		}
		body := rec.Body.String()
		if !strings.Contains(body, `href="/instances"`) {
			t.Errorf("GET %s: the 404 page offers no way back", target)
		}
		if id := rec.Header().Get("X-Request-Id"); id == "" || !strings.Contains(body, id) {
			t.Errorf("GET %s: the 404 page should show the request id %q", target, id)
		}
	}

	// Signed out, an unknown address is still a plain 404 — no redirect, no
	// nav, nothing about the host.
	anon := get(h, "/no/such/page", "", nil)
	if anon.Code != http.StatusNotFound {
		t.Fatalf("anonymous unknown path = %d, want 404", anon.Code)
	}
	if strings.Contains(anon.Body.String(), "<nav>") || strings.Contains(anon.Body.String(), "pz-main") {
		t.Error("the anonymous 404 leaks the signed-in chrome or an instance name")
	}
}

// TestOnlyAMissingServerIsNotFound: every failed read of one instance used to
// be answered "Server not found — it may have been renamed or removed", which
// is false when gvmd merely errored or timed out, and which also ends the
// page's own refresh (live.js treats a 404 as final). And the old test for "a
// backend is down" matched on the error's words, so an unknown server whose
// name contained "store" got the datastore-down page.
func TestOnlyAMissingServerIsNotFound(t *testing.T) {
	serve := func(err error, target string) *httptest.ResponseRecorder {
		s, _ := newTestServer(t, func(c *Config) { c.InstanceQuerier = failingInstances{err: err} })
		return get(s.Handler(), target, "s1", nil)
	}

	sweepFailed := errors.New("gvmd: reading unit state: dbus timeout")
	for _, target := range []string{"/i/pz-main", "/i/pz-main/console", "/instances"} {
		rec := serve(sweepFailed, target)
		body := rec.Body.String()
		if rec.Code != http.StatusInternalServerError || !isHTMLPage(rec) {
			t.Errorf("GET %s with gvmd erroring = %d %q, want a 500 page",
				target, rec.Code, rec.Header().Get("Content-Type"))
		}
		if strings.Contains(body, "Server not found") || strings.Contains(body, "renamed or removed") {
			t.Errorf("GET %s: a failed read was reported as a server that does not exist", target)
		}
		if !strings.Contains(body, "could not read the server status") || !strings.Contains(body, "not affected") {
			t.Errorf("GET %s: the page should say the status could not be read and the servers are fine:\n%s", target, body)
		}
		if strings.Contains(body, "dbus") {
			t.Errorf("GET %s: the backend's own error text reached the page", target)
		}
	}

	// gvmd's refusal quotes the name. It is still a 404, whatever the name.
	missing := fmt.Errorf("%w: gvmd: no instance %q on this host", ErrInstanceNotFound, "restore-unavailable")
	for _, target := range []string{"/i/restore-unavailable", "/i/restore-unavailable/console"} {
		rec := serve(missing, target)
		if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "Server not found") {
			t.Errorf("GET %s = %d, want the 404 page", target, rec.Code)
		}
	}

	// And gvmd not answering at all is still the degraded page.
	if rec := serve(fmt.Errorf("%w: dial unix", ErrControlUnavailable), "/i/pz-main"); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("gvmd down = %d, want 503", rec.Code)
	}
}

// TestAPIStatusIs404OnlyForAMissingInstance: the same rule for the API, so a
// client never reads a gvmd failure as "deleted".
func TestAPIStatusIs404OnlyForAMissingInstance(t *testing.T) {
	status := func(err error) int {
		s, _ := newTestServer(t, func(c *Config) { c.InstanceQuerier = failingInstances{err: err} })
		req := httptest.NewRequest("GET", "/api/v1/instances/pz-main/status", nil)
		req.Header.Set("Authorization", "Bearer "+testToken)
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		return rec.Code
	}
	if got := status(errors.New("gvmd: read: i/o timeout")); got != http.StatusInternalServerError {
		t.Errorf("gvmd erroring = %d, want 500", got)
	}
	if got := status(fmt.Errorf("%w: %q", ErrInstanceNotFound, "pz-main")); got != http.StatusNotFound {
		t.Errorf("missing instance = %d, want 404", got)
	}
	if got := status(fmt.Errorf("%w: dial unix", ErrControlUnavailable)); got != http.StatusServiceUnavailable {
		t.Errorf("gvmd down = %d, want 503", got)
	}
}

// panickyStreamer stands in for the real console feed, which derives a socket
// path from the name and panics on one that is not legal.
type panickyStreamer struct{ asked []string }

func (p *panickyStreamer) Stream(_ context.Context, name string, _ uint64, _ int, _ func(consolepkg.Event)) error {
	p.asked = append(p.asked, name)
	panic("instance: invalid name reached a backend: " + name)
}

// TestIllegalInstanceNameNeverReachesABackend: the name in the URL went to
// the backends unchecked. The console feed panicked on it in this process,
// and the send box forwarded it to gvmd, where the same panic took the root
// daemon down — one POST from any operator. A name that cannot be an instance
// is a missing server, answered before anything is asked.
func TestIllegalInstanceNameNeverReachesABackend(t *testing.T) {
	streamer := &panickyStreamer{}
	dispatcher := &recordingDispatcher{}
	h := consoleServer(t, streamer, dispatcher)

	// PathValue decodes %2F, so a traversal arrives as one segment.
	for _, name := range []string{"A", "Bad_Name", "a", "pz--main", "-pz", "..%2F..%2Fetc"} {
		for _, rt := range browserRoutes {
			if !strings.Contains(rt.pattern, "{name}") {
				continue
			}
			target := strings.ReplaceAll(rt.pattern, "{name}", name)
			req := withSession(httptest.NewRequest(rt.method, target, strings.NewReader("line=say+hi")))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "Server not found") {
				t.Errorf("%s %s = %d, want the 404 page", rt.method, target, rec.Code)
			}

			// Signed out it is still the login redirect: nothing about which
			// names are legal leaks to an anonymous visitor.
			anon := httptest.NewRecorder()
			h.ServeHTTP(anon, httptest.NewRequest(rt.method, target, nil))
			if anon.Code != http.StatusSeeOther {
				t.Errorf("anonymous %s %s = %d, want 303 to the login page", rt.method, target, anon.Code)
			}
		}
		for _, rt := range apiRoutes {
			if !strings.Contains(rt.pattern, "{name}") {
				continue
			}
			target := strings.ReplaceAll(rt.pattern, "{name}", name)
			req := httptest.NewRequest(rt.method, target, nil)
			req.Header.Set("Authorization", "Bearer "+testToken)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), `"not_found"`) {
				t.Errorf("%s %s = %d %s, want the 404 envelope", rt.method, target, rec.Code, rec.Body.String())
			}
		}
	}
	if len(streamer.asked) != 0 {
		t.Errorf("the console feed was asked for %q", streamer.asked)
	}
	if len(dispatcher.calls) != 0 {
		t.Errorf("gvmd was sent %q", dispatcher.calls)
	}
}

// TestUnknownAddressIs404ForEveryMethod: with the catch-all registered for GET
// alone, the mux answered a POST to an unknown address "405, try GET" — and
// GET there is a 404.
func TestUnknownAddressIs404ForEveryMethod(t *testing.T) {
	s, _ := newTestServer(t, nil)
	h := s.Handler()

	for _, method := range []string{"POST", "PUT", "DELETE"} {
		for _, session := range []string{"s1", ""} {
			req := httptest.NewRequest(method, "/no/such/page", nil)
			if session != "" {
				req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: session})
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusNotFound || !isHTMLPage(rec) {
				t.Errorf("%s /no/such/page (session %q) = %d %q, want the 404 page",
					method, session, rec.Code, rec.Header().Get("Content-Type"))
			}
			if flash := flashValue(rec); flash != "" {
				t.Errorf("%s to an unknown address queued a flash: %q", method, flash)
			}
		}
	}

	// The catch-all sits behind the same cross-origin check as everything else.
	req := httptest.NewRequest("POST", "/no/such/page", nil)
	req.Host = "dash.example.com"
	req.Header.Set("Origin", "https://evil.example")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Errorf("cross-origin POST to an unknown address = %d, want 403", rec.Code)
	}
}

// ── A session that ran out mid-click ─────────────────────────────────────────

// TestExpiredSessionButtonPressReturnsToItsPage: the redirect used to carry
// the POST-only address as ?next=, so signing back in landed on "Method Not
// Allowed". It carries the page the button was on, and queues a word about
// the press having been dropped.
func TestExpiredSessionButtonPressReturnsToItsPage(t *testing.T) {
	s, _ := newTestServer(t, func(c *Config) { c.Dispatcher = &recordingDispatcher{} })
	h := s.Handler()

	req := httptest.NewRequest("POST", "/i/pz-main/restart", nil)
	req.Header.Set("Referer", "https://dash.example.com/i/pz-main")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", rec.Code)
	}
	loc, err := url.Parse(rec.Header().Get("Location"))
	if err != nil || loc.Path != "/login" {
		t.Fatalf("Location = %q, want the login page", rec.Header().Get("Location"))
	}
	if next := loc.Query().Get("next"); next != "/i/pz-main" {
		t.Errorf("next = %q, want the page the button was on (/i/pz-main)", next)
	}
	if flash := flashValue(rec); !strings.Contains(flash, "nothing was changed") {
		t.Errorf("flash = %q, want the signed-out notice", flash)
	}

	// Signing out with a dead session needs no apology.
	out := httptest.NewRecorder()
	h.ServeHTTP(out, httptest.NewRequest("POST", "/logout", nil))
	if flash := flashValue(out); flash != "" {
		t.Errorf("an anonymous sign-out queued a flash: %q", flash)
	}
}

// ── Status at a glance, kept current ─────────────────────────────────────────

func phasedServer(t *testing.T, instances phasedInstances) http.Handler {
	t.Helper()
	s, _ := newTestServer(t, func(c *Config) {
		c.InstanceQuerier = instances
		c.Dispatcher = &recordingDispatcher{}
	})
	return s.Handler()
}

// TestListShowsPillsAndPutsProblemsFirst: every state used to be the same
// grey sentence, so a crash-looping server read like a running one.
func TestListShowsPillsAndPutsProblemsFirst(t *testing.T) {
	h := phasedServer(t, phasedInstances{
		{Name: "alpha", Game: "valheim", Phase: lifecycle.PhaseRunning, Status: DashboardStatusText(lifecycle.RuleReady)},
		{Name: "bravo", Game: "rust", Phase: lifecycle.PhaseStopped, Status: DashboardStatusText(lifecycle.RuleInactive)},
		{Name: "charlie", Game: "palworld", Phase: lifecycle.PhaseDegraded, Status: DashboardStatusText(lifecycle.RuleCrashLooping)},
	})

	body := get(h, "/instances", "s1", nil).Body.String()
	for _, want := range []string{
		`<span class="pill pill-ok">Running</span>`,
		`<span class="pill pill-off">Stopped</span>`,
		`<span class="pill pill-bad">Needs attention</span>`,
		"keeps crashing", // a problem keeps its sentence beside the pill
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the list is missing %q", want)
		}
	}
	// "Running." beside a pill that says Running is noise.
	if strings.Contains(body, ">Running.<") || strings.Contains(body, ">Stopped.<") {
		t.Error("a sentence that only repeats its pill should be dropped")
	}
	a, b, c := strings.Index(body, "/i/alpha"), strings.Index(body, "/i/bravo"), strings.Index(body, "/i/charlie")
	if !(c < a && a < b) {
		t.Errorf("order: charlie=%d alpha=%d bravo=%d; the server that needs attention goes first, the rest keep their order", c, a, b)
	}
	if !strings.Contains(body, `id="live" data-live="15"`) {
		t.Error("with nothing in flight the list should refresh at the slow interval")
	}
	if !strings.Contains(body, "/static/live.js") {
		t.Error("the list does not load live.js")
	}
}

// TestRefreshIsFastWhileSomethingIsMoving: a phase that changes on its own,
// or a button that was just pressed, is watched closely.
func TestRefreshIsFastWhileSomethingIsMoving(t *testing.T) {
	h := phasedServer(t, phasedInstances{
		{Name: "alpha", Game: "valheim", Phase: lifecycle.PhaseStarting, Status: DashboardStatusText(lifecycle.RuleBooting)},
		{Name: "bravo", Game: "rust", Phase: lifecycle.PhaseRunning, Status: DashboardStatusText(lifecycle.RuleReady)},
	})

	if body := get(h, "/instances", "s1", nil).Body.String(); !strings.Contains(body, `id="live" data-live="3"`) {
		t.Error("a starting server should put the list on the fast interval")
	}
	if body := get(h, "/i/alpha", "s1", nil).Body.String(); !strings.Contains(body, `id="live" data-live="3"`) {
		t.Error("a starting server's own page should be on the fast interval")
	}

	settled := get(h, "/i/bravo", "s1", nil).Body.String()
	if !strings.Contains(settled, `id="live" data-live="15"`) || strings.Contains(settled, "data-live-boost") {
		t.Error("a running server's page should refresh slowly, unboosted")
	}

	// Straight after a button press the phase has not moved yet; the flash is
	// what says it is about to.
	rec := httptest.NewRecorder()
	setFlash(rec, dispatchedMessage("restart", "op_test"))
	pressed := get(h, "/i/bravo", "s1", func(r *http.Request) { r.AddCookie(flashCookieOf(rec)) }).Body.String()
	if !strings.Contains(pressed, "data-live-boost") {
		t.Error("the page after a button press should be boosted")
	}
	if !strings.Contains(pressed, "the world is saved first") {
		t.Error("the restart flash should say the world is saved first")
	}
}

// TestUnknownPhaseDrawsNoPill: a backend that did not say gets the sentence
// alone, and is not counted as a problem.
func TestUnknownPhaseDrawsNoPill(t *testing.T) {
	h := phasedServer(t, phasedInstances{
		{Name: "alpha", Game: "valheim", Status: "Running."},
		{Name: "bravo", Game: "rust", Phase: lifecycle.PhaseRunning, Status: "Running."},
	})
	body := get(h, "/instances", "s1", nil).Body.String()
	if strings.Count(body, `class="pill `) != 1 {
		t.Errorf("want exactly one pill (bravo's):\n%s", body)
	}
	if strings.Index(body, "/i/alpha") > strings.Index(body, "/i/bravo") {
		t.Error("an instance with no phase was reordered as if it were a problem")
	}
}

// TestStatusDropsAnEmptySentence: a phase with nothing to add draws the pill
// alone, not the pill and an empty box beside it.
func TestStatusDropsAnEmptySentence(t *testing.T) {
	for _, sentence := range []string{"", "   ", "Running.", "running…"} {
		got := statusHTML(lifecycle.PhaseRunning, sentence)
		if want := `<span class="status"><span class="pill pill-ok">Running</span></span>`; got != want {
			t.Errorf("statusHTML(running, %q) = %s\nwant %s", sentence, got, want)
		}
	}
	if got := statusHTML(lifecycle.PhaseRunning, "Running, 3 players online."); !strings.Contains(got, "3 players") {
		t.Errorf("a sentence that adds something was dropped: %s", got)
	}
}

// ── The datastore-down page is styled ────────────────────────────────────────

// TestDegradedPageGetsItsStylesheet: the 503 page's inline <style> was blocked
// by the dashboard's own CSP. It links the stylesheet instead, which therefore
// has to answer even for a signed-in browser while the store is down.
func TestDegradedPageGetsItsStylesheet(t *testing.T) {
	s, _ := newTestServer(t, func(c *Config) { c.SessionQuerier = downSessions{} })
	h := s.Handler()

	page := get(h, "/instances", "s1", nil)
	if page.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", page.Code)
	}
	body := page.Body.String()
	if strings.Contains(body, "<style") || strings.Contains(body, " style=") {
		t.Error("the 503 page carries inline style, which the CSP (style-src 'self') blocks")
	}
	if !strings.Contains(body, `href="/static/gvm.css"`) {
		t.Fatal("the 503 page links no stylesheet")
	}

	css := get(h, "/static/gvm.css", "s1", nil)
	if css.Code != http.StatusOK || !strings.HasPrefix(css.Header().Get("Content-Type"), "text/css") {
		t.Errorf("stylesheet with the store down = %d %q, want 200 text/css",
			css.Code, css.Header().Get("Content-Type"))
	}
}

// TestPagesLinkVersionedAssets: an asset URL changes with its bytes, so an
// upgrade is never drawn with the previous hour's cached stylesheet.
func TestPagesLinkVersionedAssets(t *testing.T) {
	s, _ := newTestServer(t, nil)
	h := s.Handler()

	want := "/static/gvm.css?v=" + staticVersion
	for _, page := range []struct{ target, session string }{
		{"/login", ""}, {"/instances", "s1"}, {"/i/pz-main", "s1"}, {"/no/such/page", "s1"},
	} {
		if body := get(h, page.target, page.session, nil).Body.String(); !strings.Contains(body, want) {
			t.Errorf("%s does not link %s", page.target, want)
		}
	}
	if rec := get(h, want, "", nil); rec.Code != http.StatusOK {
		t.Errorf("GET %s = %d, want 200", want, rec.Code)
	}
}

// TestOnlyAVersionedAssetIsCachedForGood: the version in the URL names exact
// bytes, so that spelling can be kept indefinitely. The bare URL cannot be —
// it is what the datastore-down page links, and an hour's cache on it drew
// that page with the previous build's stylesheet after an upgrade. Nor can a
// version this build did not issue.
func TestOnlyAVersionedAssetIsCachedForGood(t *testing.T) {
	s, _ := newTestServer(t, nil)
	h := s.Handler()

	for _, file := range []string{"gvm.css", "console.js", "live.js"} {
		cases := map[string]bool{ // target → cached for good?
			assetURL(file):                    true,
			"/static/" + file:                 false,
			"/static/" + file + "?v=deadbeef": false,
			"/static/" + file + "?v=":         false,
		}
		for target, forGood := range cases {
			rec := get(h, target, "", nil)
			if rec.Code != http.StatusOK {
				t.Errorf("GET %s = %d, want 200", target, rec.Code)
				continue
			}
			cc := rec.Header().Get("Cache-Control")
			if forGood && !strings.Contains(cc, "immutable") {
				t.Errorf("GET %s: Cache-Control = %q, want it kept for good", target, cc)
			}
			if !forGood && cc != "no-cache" {
				t.Errorf("GET %s: Cache-Control = %q, want no-cache", target, cc)
			}
		}
	}
}
