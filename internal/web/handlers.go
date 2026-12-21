package web

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/S95F/gameVPSmanager/internal/auth"
	"github.com/S95F/gameVPSmanager/internal/authz"
	consolepkg "github.com/S95F/gameVPSmanager/internal/console"
	"github.com/S95F/gameVPSmanager/internal/lifecycle"
	"github.com/S95F/gameVPSmanager/internal/webapi"
)

// sseKeepaliveInterval is how often SSE handlers send a keepalive comment.
const sseKeepaliveInterval = 15 * time.Second

// ── Helpers ──────────────────────────────────────────────────────────────────

// writeJSON encodes v as JSON and writes it with the given status code.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

// storeDown returns true when the failure means "a backend is down, the game
// servers are fine" — the cases that get the single degraded template rather
// than a 500 or a 404.
//
// It goes by the error's type, never its text. Matching on the words "store"
// and "unavailable" used to send an unknown server called "restore-test" to
// the datastore-down page, because gvmd's refusal quotes the name.
func storeDown(err error) bool {
	return errors.Is(err, ErrControlUnavailable) ||
		errors.Is(err, ErrIdentityUnavailable) ||
		errors.Is(err, auth.ErrStoreUnavailable)
}

// serveInstanceError answers a failed read of one instance. Only a definite
// "no such instance" is a 404. gvmd erroring or timing out says nothing about
// whether the server exists, and a page that claimed it was gone would also
// end its own refresh: live.js treats a 404 as final.
func serveInstanceError(w http.ResponseWriter, r *http.Request, name string, err error) {
	switch {
	case errors.Is(err, ErrInstanceNotFound):
		renderInstanceNotFound(w, r, name)
	case storeDown(err):
		webapi.ServeDegraded(w, r)
	default:
		renderStatusUnknown(w, r)
	}
}

// ── Flash messages ───────────────────────────────────────────────────────────

// flashCookie carries a one-shot message across the 303 after a form POST.
const flashCookie = "gvm_flash"

// pollHeader marks live.js's background re-fetch of a page (see liveJS).
const pollHeader = "X-Gvm-Poll"

// setFlash queues msg for the next page render.
func setFlash(w http.ResponseWriter, msg string) {
	setFlashFor(w, msg, time.Minute)
}

// setFlashFor queues msg for a page that may be more than a redirect away:
// the signed-out notice has to outlive a password and a code being typed.
func setFlashFor(w http.ResponseWriter, msg string, ttl time.Duration) {
	http.SetCookie(w, &http.Cookie{
		Name:     flashCookie,
		Value:    base64.RawURLEncoding.EncodeToString([]byte(msg)),
		Path:     "/",
		MaxAge:   int(ttl.Seconds()),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

// takeFlash returns the queued message, if any, and clears it. A background
// poll is not the person the message is for, so it leaves the cookie alone
// and the tab that pressed the button still gets to show it.
func takeFlash(w http.ResponseWriter, r *http.Request) string {
	if r.Header.Get(pollHeader) != "" {
		return ""
	}
	c, err := r.Cookie(flashCookie)
	if err != nil {
		return ""
	}
	http.SetCookie(w, &http.Cookie{Name: flashCookie, Value: "", Path: "/", MaxAge: -1})
	msg, err := decodeFlash(c.Value)
	if err != nil {
		return ""
	}
	return msg
}

// decodeFlash decodes a flash cookie's value.
func decodeFlash(v string) (string, error) {
	b, err := base64.RawURLEncoding.DecodeString(v)
	return string(b), err
}

// ── Health endpoints (no auth) ────────────────────────────────────────────────

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = fmt.Fprint(w, "OK\n")
}

func (s *Server) handleAPIHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// ── Browser pages ─────────────────────────────────────────────────────────────

func (s *Server) handleInstanceList(w http.ResponseWriter, r *http.Request) {
	if s.cfg.InstanceQuerier == nil {
		webapi.ServeDegraded(w, r)
		return
	}
	instances, err := s.cfg.InstanceQuerier.ListInstances(r.Context())
	if err != nil {
		if storeDown(err) {
			webapi.ServeDegraded(w, r)
			return
		}
		renderStatusUnknown(w, r)
		return
	}

	// Servers that need a person come first; the rest keep the order gvmd
	// reported them in.
	sort.SliceStable(instances, func(i, j int) bool {
		return needsAttention(instances[i].Phase) && !needsAttention(instances[j].Phase)
	})

	sess, _ := auth.FromContext(r.Context())
	renderInstanceListPage(w, sess, takeFlash(w, r), instances)
}

// needsAttention reports a phase that will not resolve on its own. An empty
// or unknown phase is not counted: Severity treats those as problems, and a
// backend that simply did not say must not reorder the list.
func needsAttention(p lifecycle.Phase) bool {
	return p.Valid() && p.Severity() == lifecycle.SevProblem
}

func (s *Server) handleInstanceDetail(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if s.cfg.InstanceQuerier == nil {
		webapi.ServeDegraded(w, r)
		return
	}
	inst, err := s.cfg.InstanceQuerier.GetInstance(r.Context(), name)
	if err != nil {
		serveInstanceError(w, r, name, err)
		return
	}

	// The buttons render only when a gvmd client is wired (U3), and act only
	// for a role that holds the permission: the rest are drawn disabled with
	// the reason, never as a live button that answers 403.
	offer := lifecycleOffer{wired: s.cfg.Dispatcher != nil}
	if offer.wired {
		role, err := s.effectiveRole(r, name)
		if err != nil {
			webapi.ServeDegraded(w, r)
			return
		}
		offer.role = role
		for _, verb := range lifecycleVerbs {
			if authz.Check(role, permForVerb(verb)) != nil {
				offer.denied = append(offer.denied, verb)
			}
		}
	}

	sess, _ := auth.FromContext(r.Context())
	renderInstanceDetailPage(w, sess, takeFlash(w, r), inst, offer)
}

// handleConsoleView renders the console page, 404ing an unknown instance so a
// mistyped URL cannot show a live-looking empty console (web-dashboard-3).
func (s *Server) handleConsoleView(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if s.cfg.InstanceQuerier == nil {
		webapi.ServeDegraded(w, r)
		return
	}
	if _, err := s.cfg.InstanceQuerier.GetInstance(r.Context(), name); err != nil {
		serveInstanceError(w, r, name, err)
		return
	}

	// The send box follows the same rule as the lifecycle buttons: wired, and
	// only for a role that may type (console:write is operator and above).
	send := consoleSend{wired: s.cfg.Dispatcher != nil}
	if send.wired {
		role, err := s.effectiveRole(r, name)
		if err != nil {
			webapi.ServeDegraded(w, r)
			return
		}
		send.role = role
		send.allowed = authz.Check(role, authz.PermInstanceConsole) == nil
	}

	sess, _ := auth.FromContext(r.Context())
	renderConsolePage(w, sess, takeFlash(w, r), name, s.cfg.Console != nil, send)
}

// lifecycleVerbs is the order the detail page draws its buttons in.
var lifecycleVerbs = []string{"start", "stop", "restart"}

// lifecycleOffer is what the detail page may offer the person looking at it.
type lifecycleOffer struct {
	wired  bool       // a gvmd client is wired, so a button can act at all
	role   authz.Role // their effective role on this instance
	denied []string   // the verbs that role may not use
}

func (o lifecycleOffer) may(verb string) bool {
	for _, d := range o.denied {
		if d == verb {
			return false
		}
	}
	return true
}

// consoleSend is the same decision for the console's send box.
type consoleSend struct {
	wired   bool
	role    authz.Role
	allowed bool
}

// ── Lifecycle mutations, shared plumbing ─────────────────────────────────────

// permForVerb maps a lifecycle verb to its §15.2 permission.
func permForVerb(verb string) authz.Permission {
	switch verb {
	case "start":
		return authz.PermInstanceStart
	case "stop":
		return authz.PermInstanceStop
	default:
		return authz.PermInstanceRestart
	}
}

// effectiveRole resolves what the actor's base role (a session's global role,
// or a token's ceiling-capped role) becomes for one instance: grants only
// ever add (§15.2), and a token's ceiling caps the result again.
func (s *Server) effectiveRole(r *http.Request, instance string) (authz.Role, error) {
	if sess, ok := auth.FromContext(r.Context()); ok {
		base, err := authz.ParseRole(sess.Role)
		if err != nil {
			return "", err
		}
		if s.cfg.Authorizer == nil {
			return base, nil
		}
		eff, err := s.cfg.Authorizer.EffectiveRole(r.Context(), sess.UserID, instance)
		if err != nil {
			return "", err
		}
		return authz.Greatest(base, eff), nil
	}
	if actor, ok := auth.TokenActorFromContext(r.Context()); ok {
		eff := actor.Role
		if s.cfg.Authorizer != nil {
			granted, err := s.cfg.Authorizer.EffectiveRole(r.Context(), actor.UserID, instance)
			if err != nil {
				return "", err
			}
			// A grant may raise the user, never the token: re-apply the cap.
			if granted.Rank() > eff.Rank() && granted.Rank() <= actor.Ceiling.Rank() {
				eff = granted
			}
		}
		return eff, nil
	}
	return "", fmt.Errorf("web: no authenticated actor in context")
}

// actorLabel is the audit identity handed to gvmd.
func actorLabel(r *http.Request) string {
	if sess, ok := auth.FromContext(r.Context()); ok {
		return "user:" + sess.Email
	}
	if actor, ok := auth.TokenActorFromContext(r.Context()); ok {
		return "api_token:" + actor.TokenName
	}
	return "unknown"
}

// dispatchFor returns the Dispatcher method for verb. Callers have already
// checked that a Dispatcher is wired.
func (s *Server) dispatchFor(verb string) func(context.Context, string, string) (string, error) {
	switch verb {
	case "start":
		return s.cfg.Dispatcher.Start
	case "stop":
		return s.cfg.Dispatcher.Stop
	default:
		return s.cfg.Dispatcher.Restart
	}
}

// ── Browser form POSTs ───────────────────────────────────────────────────────
//
// Answered with 303 and a flash (§16.3 full-page form POST): the refusal, the
// lease line, or the acknowledged dispatch — never a silent success.

func (s *Server) handleFormStart(w http.ResponseWriter, r *http.Request) {
	s.formLifecycle(w, r, "start")
}
func (s *Server) handleFormStop(w http.ResponseWriter, r *http.Request) {
	s.formLifecycle(w, r, "stop")
}
func (s *Server) handleFormRestart(w http.ResponseWriter, r *http.Request) {
	s.formLifecycle(w, r, "restart")
}

func (s *Server) formLifecycle(w http.ResponseWriter, r *http.Request, verb string) {
	name := r.PathValue("name")
	back := "/i/" + url.PathEscape(name)

	// U3: never a 2xx (or a cheerful flash) without a dispatch. With no gvmd
	// client wired, the honest answer is the CLI command.
	if s.cfg.Dispatcher == nil {
		setFlash(w, notImplementedMessage(verb, name))
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}

	role, err := s.effectiveRole(r, name)
	if err != nil {
		webapi.ServeDegraded(w, r)
		return
	}
	if err := authz.Check(role, permForVerb(verb)); err != nil {
		// The page draws this button disabled for the role; reaching here
		// means a stale page or a hand-made request. It still gets a page
		// with a way back, not a bare line of text.
		renderErrorPage(w, r, http.StatusForbidden, "Not allowed",
			fmt.Sprintf("Your role (%s) may not %s this server. The server operator can change that.", role, verb))
		return
	}

	opID, err := s.dispatchFor(verb)(r.Context(), name, actorLabel(r))
	var lease *LeaseHeldError
	switch {
	case err == nil:
		setFlash(w, dispatchedMessage(verb, opID))
	case errors.As(err, &lease):
		setFlash(w, "Refused — a job holds this server: "+lease.Line)
	case errors.Is(err, ErrControlUnavailable):
		setFlash(w, "Refused — the control daemon is not reachable. Your game servers are unaffected.")
	default:
		setFlash(w, "Refused — "+err.Error())
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

// ── API endpoints ─────────────────────────────────────────────────────────────

func (s *Server) handleAPIInstanceList(w http.ResponseWriter, r *http.Request) {
	if s.cfg.InstanceQuerier == nil {
		webapi.ServeDegraded(w, r)
		return
	}
	instances, err := s.cfg.InstanceQuerier.ListInstances(r.Context())
	if err != nil {
		if storeDown(err) {
			webapi.ServeDegraded(w, r)
			return
		}
		webapi.WriteError(w, r, http.StatusInternalServerError, webapi.CodeInternal, "internal error", nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"instances": instances})
}

func (s *Server) handleAPIInstanceStatus(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if s.cfg.InstanceQuerier == nil {
		webapi.ServeDegraded(w, r)
		return
	}
	inst, err := s.cfg.InstanceQuerier.GetInstance(r.Context(), name)
	if err != nil {
		// The same rule as the pages: 404 only for a name the host does not
		// have, so a client never reads a gvmd failure as "deleted".
		switch {
		case errors.Is(err, ErrInstanceNotFound):
			webapi.WriteError(w, r, http.StatusNotFound, webapi.CodeNotFound, "instance not found", nil)
		case storeDown(err):
			webapi.ServeDegraded(w, r)
		default:
			webapi.WriteError(w, r, http.StatusInternalServerError, webapi.CodeInternal, "internal error", nil)
		}
		return
	}
	writeJSON(w, http.StatusOK, inst)
}

// consoleBacklog is §16.6's replay on a fresh attach.
const consoleBacklog = 200

// handleConsoleStream streams one instance's live console as SSE. It serves
// both the browser route (/stream/i/{name}/console) and its API twin
// (/api/v1/stream/instances/{name}/console); each mux has already
// authenticated by its own path.
//
// Reconnects resume: EventSource replays its Last-Event-ID, which is the last
// line's sequence; a gap the ring has already dropped renders as "— N lines
// skipped —", never silently (§16.6).
//
// Content-Type is text/event-stream, which is why these routes live under
// the reserved /stream/ prefixes: Caddy's stream matcher flushes them
// immediately and the encoder never sees them (D-38).
func (s *Server) handleConsoleStream(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")

	sse := NewSSEWriter(w)
	if sse == nil {
		// ResponseWriter does not support flushing; cannot stream SSE.
		http.Error(w, "streaming not supported", http.StatusInternalServerError)
		return
	}
	defer sse.Done()

	if s.cfg.Console == nil {
		_ = sse.WriteComment("console streaming is not wired in this build")
		return
	}

	// Resume after the last line the browser saw, or replay the backlog.
	var from uint64
	backlog := consoleBacklog
	if last := r.Header.Get("Last-Event-ID"); last != "" {
		if n, err := strconv.ParseUint(last, 10, 64); err == nil {
			from = n + 1
			backlog = 0
		}
	}

	// The hello frame carries what the pane needs before the first line:
	// the instance and its plain-language state (§16.6 hello{state,...}).
	state := ""
	if s.cfg.InstanceQuerier != nil {
		if inst, err := s.cfg.InstanceQuerier.GetInstance(r.Context(), name); err == nil {
			state = inst.Status
		}
	}
	helloData, _ := json.Marshal(map[string]any{"instance": name, "state": state, "from": from})
	_ = sse.WriteEvent("hello", string(helloData))

	// The keepalive goroutine must stop when THIS handler returns, not when
	// the request context eventually dies.
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	// Keepalive goroutine: sends ": keepalive" every 15s so proxies don't
	// kill idle SSE connections.
	go sse.RunKeepalive(ctx, sseKeepaliveInterval)

	expected := from
	err := s.cfg.Console.Stream(ctx, name, from, backlog, func(ev consolepkg.Event) {
		switch ev.Ev {
		case consolepkg.EvLines:
			for _, line := range ev.Lines {
				if expected != 0 && line.Seq > expected {
					_ = sse.WriteEvent("gap", fmt.Sprintf(`{"skipped":%d}`, line.Seq-expected))
				}
				expected = line.Seq + 1
				data, jerr := json.Marshal(line)
				if jerr != nil {
					continue
				}
				_ = sse.WriteEventWithID("line", string(data), fmt.Sprintf("%d", line.Seq))
			}
		case consolepkg.EvLagged, consolepkg.EvTruncated:
			_ = sse.WriteEvent("gap", fmt.Sprintf(`{"skipped":%d,"resume_from":%d}`, ev.Dropped, ev.ResumeFrom))
			if ev.ResumeFrom > 0 {
				expected = ev.ResumeFrom
			}
		case consolepkg.EvShutdown:
			_ = sse.WriteEvent("shutdown", fmt.Sprintf(`{"phase":%q}`, ev.Channel))
		}
	})
	switch {
	case err == nil || ctx.Err() != nil:
		return
	case errors.Is(err, ErrConsoleDown):
		// A stopped server is a state, not an error: the banner says so and
		// EventSource's own reconnect keeps watching for it to come back.
		_ = sse.WriteEvent("stopped", string(mustJSON(map[string]string{"state": state})))
	default:
		_ = sse.WriteEvent("close", string(mustJSON(map[string]string{"reason": "stream error"})))
	}
}

// mustJSON marshals values this file builds itself; a failure is a
// programming error and renders as null rather than panicking mid-stream.
func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		return []byte("null")
	}
	return b
}

// ── The console send box (§16.6) ──────────────────────────────────────────────

// consoleStopWords are refused outright: stopping is the Stop button's job,
// because that path walks the save ladder. The manifest's own ladder words are
// a later addition; these four cover every bash-suite game shipped today.
var consoleStopWords = map[string]bool{
	"quit": true, "stop": true, "shutdown": true, "exit": true,
}

// handleConsoleSend is the browser form POST for one console line.
func (s *Server) handleConsoleSend(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	back := "/i/" + url.PathEscape(name) + "/console"

	if s.cfg.Dispatcher == nil {
		setFlash(w, "Typing into the console is not wired in this build; on the host run: sudo gvm console "+name)
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}

	// console:write is operator and above (§15.2).
	role, err := s.effectiveRole(r, name)
	if err != nil {
		webapi.ServeDegraded(w, r)
		return
	}
	if err := authz.Check(role, authz.PermInstanceConsole); err != nil {
		renderErrorPage(w, r, http.StatusForbidden, "Not allowed",
			fmt.Sprintf("Your role (%s) can read this console but may not type into it. The server operator can change that.", role))
		return
	}

	line := strings.TrimRight(r.PostFormValue("line"), "\r\n")
	switch {
	case strings.TrimSpace(line) == "":
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	case len(line) > consolepkg.MaxSendLine:
		setFlash(w, fmt.Sprintf("Not sent — one line of at most %d bytes.", consolepkg.MaxSendLine))
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	case strings.ContainsAny(line, "\r\n"):
		setFlash(w, "Not sent — one line at a time.")
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}
	// The ladder words are refused, not forwarded: a typed `quit` skips the
	// save ladder, and "the world saved" must never depend on which box an
	// operator clicked from (§16.6).
	first := strings.ToLower(strings.Fields(strings.TrimSpace(line))[0])
	if consoleStopWords[strings.Trim(first, "/")] {
		setFlash(w, "Not sent — use the Stop button on the server's page: it saves the world first.")
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}

	if err := s.cfg.Dispatcher.ConsoleSend(r.Context(), name, line, actorLabel(r)); err != nil {
		if errors.Is(err, ErrControlUnavailable) {
			setFlash(w, "Not sent — the control daemon is not reachable. Your game servers are unaffected.")
		} else {
			setFlash(w, "Not sent — "+err.Error())
		}
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

// API lifecycle mutations: 202 with the operation id only after gvmd has
// acknowledged the dispatch, 409 with the lease line while a job holds the
// instance, and 501 while no Dispatcher is wired — never a 2xx without a real
// dispatch (U3).

func (s *Server) handleAPIStart(w http.ResponseWriter, r *http.Request) {
	s.apiLifecycle(w, r, "start")
}
func (s *Server) handleAPIStop(w http.ResponseWriter, r *http.Request) { s.apiLifecycle(w, r, "stop") }
func (s *Server) handleAPIRestart(w http.ResponseWriter, r *http.Request) {
	s.apiLifecycle(w, r, "restart")
}

func (s *Server) apiLifecycle(w http.ResponseWriter, r *http.Request, verb string) {
	name := r.PathValue("name")
	if s.cfg.Dispatcher == nil {
		webapi.WriteError(w, r, http.StatusNotImplemented, webapi.CodeNotImplemented,
			notImplementedMessage(verb, name), nil)
		return
	}

	role, err := s.effectiveRole(r, name)
	if err != nil {
		webapi.WriteError(w, r, http.StatusInternalServerError, webapi.CodeInternal, "internal error", nil)
		return
	}
	if err := authz.Check(role, permForVerb(verb)); err != nil {
		webapi.WriteError(w, r, http.StatusForbidden, webapi.CodeForbidden,
			"role "+string(role)+" may not "+verb+" this server", nil)
		return
	}

	opID, err := s.dispatchFor(verb)(r.Context(), name, actorLabel(r))
	var lease *LeaseHeldError
	switch {
	case err == nil:
		writeJSON(w, http.StatusAccepted, map[string]string{
			"name": name, "action": verb, "status": "accepted", "op_id": opID,
		})
	case errors.As(err, &lease):
		webapi.WriteError(w, r, http.StatusConflict, webapi.CodeConflict,
			"a job holds this server: "+lease.Line, map[string]any{"lease": lease.Line})
	case errors.Is(err, ErrControlUnavailable):
		webapi.WriteError(w, r, http.StatusServiceUnavailable, webapi.CodeDegraded,
			"the control daemon is not reachable; game servers are not affected", nil)
	default:
		webapi.WriteError(w, r, http.StatusInternalServerError, webapi.CodeInternal, err.Error(), nil)
	}
}

// notImplementedMessage is the one honest sentence for an unwired mutation
// (web-dashboard-2, day2-ops-6).
func notImplementedMessage(verb, name string) string {
	return strings.ToUpper(verb[:1]) + verb[1:] +
		" from the dashboard is not in this release; on the host run: sudo gvm " +
		verb + " " + name
}

// dispatchedMessage is the flash for an acknowledged dispatch, in a
// moderator's words: what was asked, that the world is saved first where it
// is, and the operation id the operator can look up in the audit trail.
func dispatchedMessage(verb, opID string) string {
	var msg string
	switch verb {
	case "start":
		msg = "Start requested. The status below follows along as the server comes up."
	case "stop":
		msg = "Stop requested — the world is saved first. The status below follows along."
	default:
		msg = "Restart requested — the world is saved first. The status below follows along."
	}
	return msg + " Reference: " + opID + "."
}

// ── Page renderers ────────────────────────────────────────────────────────────
//
// No inline <style> or <script>: the CSP is default-src 'self' with no
// unsafe-* (§16.5), so everything executable or styled comes from /static.

// stylesheetLink is the one <link> every page head carries.
var stylesheetLink = `<link rel="stylesheet" href="` + assetURL("gvm.css") + `">`

// pageHead opens the document with the given status. title is escaped here.
// Anything that sets a header (a flash cookie being cleared) must run first.
func pageHead(w http.ResponseWriter, status int, title string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	fmt.Fprint(w, `<!DOCTYPE html><html lang="en"><head><meta charset="utf-8">`)
	fmt.Fprint(w, `<meta name="viewport" content="width=device-width, initial-scale=1">`)
	fmt.Fprintf(w, `<title>%s</title>`, htmlEscape(title))
	fmt.Fprint(w, stylesheetLink)
	fmt.Fprint(w, `</head><body>`)
}

func renderFlash(w http.ResponseWriter, flash string) {
	if flash != "" {
		fmt.Fprintf(w, `<p class="flash">%s</p>`, htmlEscape(flash))
	}
}

// renderErrorPage is the one HTML answer for a browser request that cannot be
// served. It keeps the nav when someone is signed in, offers a way back, and
// shows the request id — the same string as this response's X-Request-Id
// header, which Caddy's access log records with the rest of the response
// headers — so a moderator has something to quote and the operator has
// something to search for.
func renderErrorPage(w http.ResponseWriter, r *http.Request, status int, heading, msg string) {
	sess, signedIn := auth.FromContext(r.Context())
	pageHead(w, status, "gvm — "+heading)
	if signedIn {
		fmt.Fprint(w, renderNav(sess))
	}
	fmt.Fprintf(w, `<main><h1>%s</h1><p>%s</p>`, htmlEscape(heading), htmlEscape(msg))
	if signedIn {
		fmt.Fprint(w, `<p><a href="/instances">Back to the instance list</a></p>`)
	} else {
		fmt.Fprint(w, `<p><a href="/login">Go to sign in</a></p>`)
	}
	if id := webapi.RequestIDFromContext(r.Context()); id != "" {
		fmt.Fprintf(w, `<p class="ref">Reference: %s</p>`, htmlEscape(id))
	}
	fmt.Fprint(w, `</main></body></html>`)
}

// renderInstanceNotFound is the 404 for a server this host does not have.
func renderInstanceNotFound(w http.ResponseWriter, r *http.Request, name string) {
	renderErrorPage(w, r, http.StatusNotFound, "Server not found",
		fmt.Sprintf("There is no server called %q on this host. It may have been renamed or removed.", name))
}

// renderStatusUnknown is the answer when the status could not be read and the
// reason is not one the degraded page covers. It says only what is known —
// that the read failed — and leaves the refresh running, so the page comes
// back by itself when the backend does.
func renderStatusUnknown(w http.ResponseWriter, r *http.Request) {
	renderErrorPage(w, r, http.StatusInternalServerError, "Status unavailable",
		"The dashboard could not read the server status just now. Your game servers are not affected. "+
			"Reload this page to try again; if it keeps happening, tell the server operator.")
}

// handleNotFound is the browser mux's catch-all: an address nothing serves.
func (s *Server) handleNotFound(w http.ResponseWriter, r *http.Request) {
	renderErrorPage(w, r, http.StatusNotFound, "Page not found", "There is nothing at this address.")
}

// Refresh cadence for the #live region, in seconds (see liveJS).
const (
	liveSlow = 15 // nothing is in flight
	liveFast = 3  // a server is in a phase that changes on its own
)

// liveAttrs are the attributes of a page's #live region: how often live.js
// should re-fetch it, and whether a button was just pressed (flash set), in
// which case the phase is about to move even though it has not yet.
func liveAttrs(flash string, phases ...lifecycle.Phase) string {
	every := liveSlow
	for _, p := range phases {
		if p.Transitional() {
			every = liveFast
			break
		}
	}
	attrs := fmt.Sprintf(` id="live" data-live="%d"`, every)
	if flash != "" {
		attrs += ` data-live-boost`
	}
	return attrs
}

// liveNote is where live.js reports a refresh that is not working; it stays
// hidden while the page is current. The noscript line keeps the page honest
// for a browser that never runs it.
const liveNote = `<p id="live-note" class="note" role="status" hidden></p>` +
	`<noscript><p class="hint">Reload this page to see the latest status.</p></noscript>`

// statusHTML draws a status: the pill for the at-a-glance answer, then the
// sentence. The sentence is dropped when there is none, or when it only
// repeats the pill ("Running." beside "Running"). With no phase to go on it
// is the sentence alone.
func statusHTML(phase lifecycle.Phase, sentence string) string {
	class, label, ok := DashboardPill(phase)
	if !ok {
		return htmlEscape(sentence)
	}
	out := `<span class="status"><span class="pill ` + class + `">` + htmlEscape(label) + `</span>`
	if said := strings.TrimRight(strings.TrimSpace(sentence), ".… "); said != "" && !strings.EqualFold(said, label) {
		out += `<span>` + htmlEscape(sentence) + `</span>`
	}
	return out + `</span>`
}

func renderInstanceListPage(w http.ResponseWriter, sess *auth.Session, flash string, instances []InstanceSummary) {
	pageHead(w, http.StatusOK, "gvm — instances")
	fmt.Fprint(w, renderNav(sess))
	fmt.Fprint(w, `<main><h1>Instances</h1>`)
	renderFlash(w, flash)
	fmt.Fprint(w, liveNote)

	phases := make([]lifecycle.Phase, 0, len(instances))
	for _, inst := range instances {
		phases = append(phases, inst.Phase)
	}
	fmt.Fprintf(w, `<div%s>`, liveAttrs(flash, phases...))
	if len(instances) == 0 {
		fmt.Fprint(w, `<p>No instances found.</p>`)
	} else {
		// The wrapper scrolls sideways on narrow screens instead of letting a
		// long name or status sentence squeeze the whole table off the page.
		fmt.Fprint(w, `<div class="table-wrap"><table><thead><tr><th>Name</th><th>Game</th><th>Status</th><th></th></tr></thead><tbody>`)
		for _, inst := range instances {
			fmt.Fprintf(w, `<tr><td><a href="/i/%s">%s</a></td><td>%s</td><td>%s</td>`,
				htmlEscape(inst.Name), htmlEscape(inst.Name),
				htmlEscape(inst.Game), statusHTML(inst.Phase, inst.Status))
			fmt.Fprintf(w, `<td><a href="/i/%s/console">console</a></td></tr>`,
				htmlEscape(inst.Name))
		}
		fmt.Fprint(w, `</tbody></table></div>`)
	}
	fmt.Fprint(w, `</div>`)
	fmt.Fprintf(w, `<script src="%s" defer></script>`, assetURL("live.js"))
	fmt.Fprint(w, `</main></body></html>`)
}

func renderInstanceDetailPage(w http.ResponseWriter, sess *auth.Session, flash string, inst *InstanceDetail, offer lifecycleOffer) {
	pageHead(w, http.StatusOK, "gvm — "+inst.Name)
	fmt.Fprint(w, renderNav(sess))
	fmt.Fprintf(w, `<main><h1>%s</h1>`, htmlEscape(inst.Name))
	renderFlash(w, flash)
	fmt.Fprint(w, liveNote)

	fmt.Fprintf(w, `<div%s>`, liveAttrs(flash, inst.Phase))
	fmt.Fprintf(w, `<dl><dt>Game</dt><dd>%s</dd><dt>Status</dt><dd>%s</dd></dl>`,
		htmlEscape(inst.Game), statusHTML(inst.Phase, inst.Status))
	fmt.Fprintf(w, `<p><a href="/i/%s/console">Open console &rarr;</a></p>`,
		htmlEscape(inst.Name))
	// The lifecycle buttons render only when a gvmd client is wired: a button
	// that cannot act must not render (U3, web-dashboard-2). One the role may
	// not use is drawn disabled, with the reason underneath.
	if offer.wired {
		fmt.Fprint(w, `<div class="actions">`)
		for _, verb := range lifecycleVerbs {
			label := strings.ToUpper(verb[:1]) + verb[1:]
			if offer.may(verb) {
				fmt.Fprintf(w, `<form method="post" action="/i/%s/%s">`, htmlEscape(inst.Name), verb)
				fmt.Fprintf(w, `<button type="submit">%s</button></form> `, label)
			} else {
				fmt.Fprintf(w, `<button type="button" disabled>%s</button> `, label)
			}
		}
		fmt.Fprint(w, `</div>`)
		if len(offer.denied) > 0 {
			fmt.Fprintf(w, `<p class="hint">Your role (%s) may not %s this server. The server operator can change that.</p>`,
				htmlEscape(string(offer.role)), htmlEscape(orList(offer.denied)))
		}
	}
	fmt.Fprint(w, `</div>`)
	fmt.Fprintf(w, `<script src="%s" defer></script>`, assetURL("live.js"))
	fmt.Fprint(w, `</main></body></html>`)
}

// orList joins words as "a", "a or b", "a, b or c".
func orList(words []string) string {
	switch len(words) {
	case 0:
		return ""
	case 1:
		return words[0]
	}
	return strings.Join(words[:len(words)-1], ", ") + " or " + words[len(words)-1]
}

func renderConsolePage(w http.ResponseWriter, sess *auth.Session, flash, name string, live bool, send consoleSend) {
	pageHead(w, http.StatusOK, "gvm — console: "+name)
	fmt.Fprint(w, renderNav(sess))
	fmt.Fprintf(w, `<main><h1>Console: %s</h1>`, htmlEscape(name))
	// The way back to the server's own page: that is where Stop and Restart
	// live, which is where a refused `quit` sends people.
	fmt.Fprintf(w, `<p><a href="/i/%s">&larr; Back to %s</a></p>`, htmlEscape(name), htmlEscape(name))
	// A refused or failed send answers here, on the page it was typed into.
	renderFlash(w, flash)
	if !live {
		// No streamer, no pane: say so instead of rendering one that looks
		// broken (U3). The CLI path always works.
		fmt.Fprintf(w, `<p class="flash">The live console stream is not wired in this build; on the host run: sudo gvm console %s</p>`,
			htmlEscape(name))
		fmt.Fprint(w, `</main></body></html>`)
		return
	}
	// console.js fills this when the feed is not live (dropped, or ended).
	fmt.Fprint(w, `<p id="console-conn" class="note" role="status" hidden></p>`)
	fmt.Fprintf(w, `<p id="console-state"></p>`)
	// console.js reads the stream URL from the data attribute; no inline JS.
	fmt.Fprintf(w, `<div id="console" data-stream="/stream/i/%s/console"></div>`,
		htmlEscape(name))
	switch {
	case send.wired && send.allowed:
		// The send box POSTs like every other mutation — same CSRF, same
		// RBAC, same audit path through gvmd — never a WebSocket (§16.5).
		fmt.Fprintf(w, `<form method="post" action="/i/%s/console" class="console-send">`, htmlEscape(name))
		fmt.Fprintf(w, `<input type="text" name="line" maxlength="%d" placeholder="server command" autocomplete="off">`, consolepkg.MaxSendLine)
		fmt.Fprint(w, `<button type="submit">Send</button></form>`)
	case send.wired:
		fmt.Fprintf(w, `<p class="hint">Your role (%s) can read this console but may not type into it.</p>`,
			htmlEscape(string(send.role)))
	}
	fmt.Fprintf(w, `<script src="%s"></script>`, assetURL("console.js"))
	fmt.Fprint(w, `</main></body></html>`)
}

func renderNav(sess *auth.Session) string {
	user := "guest"
	if sess != nil {
		user = htmlEscape(sess.DisplayName)
		if user == "" {
			user = htmlEscape(sess.Email)
		}
	}
	return fmt.Sprintf(`<nav><a href="/instances">Instances</a> &bull; <span>%s</span>`+
		`<form method="post" action="/logout"><button type="submit">Sign out</button></form></nav>`, user)
}

// htmlEscape escapes s for safe insertion into HTML content and attributes.
func htmlEscape(s string) string {
	s = strings.ReplaceAll(s, "&", "&amp;")
	s = strings.ReplaceAll(s, "<", "&lt;")
	s = strings.ReplaceAll(s, ">", "&gt;")
	s = strings.ReplaceAll(s, `"`, "&#34;")
	s = strings.ReplaceAll(s, "'", "&#39;")
	return s
}
