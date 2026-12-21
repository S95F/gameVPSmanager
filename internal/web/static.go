package web

// Static assets, served from constants so `go build ./cmd/gvm` stays the
// whole product (§16.5: no npm, no build step). They exist because the CSP is
// default-src 'self' with no unsafe-*: an inline <style> or <script> would be
// blocked by the very policy the dashboard ships.

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
)

// staticVersion changes whenever an asset's bytes do. Pages link assets as
// /static/<file>?v=<staticVersion>, so a browser holding a cached copy from
// before an upgrade fetches the new stylesheet with the new markup instead of
// drawing new pages with old CSS. The datastore-down page cannot: it lives in
// internal/webapi, below this package, and links the bare URL — which is why
// handleStatic has that spelling re-checked on every use.
var staticVersion = func() string {
	sum := sha256.Sum256([]byte(gvmCSS + "\x00" + consoleJS + "\x00" + liveJS))
	return hex.EncodeToString(sum[:4])
}()

// assetURL is the versioned address of one static file.
func assetURL(file string) string {
	return "/static/" + file + "?v=" + staticVersion
}

func (s *Server) handleStatic(w http.ResponseWriter, r *http.Request) {
	var body, contentType string
	switch r.PathValue("file") {
	case "gvm.css":
		body, contentType = gvmCSS, "text/css; charset=utf-8"
	case "console.js":
		body, contentType = consoleJS, "application/javascript; charset=utf-8"
	case "live.js":
		body, contentType = liveJS, "application/javascript; charset=utf-8"
	default:
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", contentType)
	// A URL carrying this build's version names these exact bytes and can be
	// kept for good. Any other spelling — the bare URL the datastore-down
	// page links, or a version from before an upgrade — is checked each time,
	// so it can never be an hour behind the markup it styles.
	if r.URL.Query().Get("v") == staticVersion {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	_, _ = w.Write([]byte(body))
}

// gvmCSS is written mobile-first: inputs and buttons are at least 1rem (16px)
// so phone browsers don't zoom the page when a field gets focus, touch
// targets are comfortable, wide content (tables, pre) scrolls inside its own
// box instead of stretching the page, and the two breakpoints only adjust
// spacing — a phone, a Tab S11 Ultra and a desktop all see the same markup.
//
// The status pills carry their meaning in the word as well as the colour, so
// a colour-blind reader and a screen reader get the same answer.
const gvmCSS = `*,*::before,*::after{box-sizing:border-box}
body{font-family:system-ui,sans-serif;margin:0;background:#1a1a1a;color:#e0e0e0}
nav{background:#111;padding:0.5rem 1rem;display:flex;gap:0.5rem 1rem;align-items:center;flex-wrap:wrap}
nav a{color:#7ec8e3;text-decoration:none;padding:0.4rem 0}
nav span{overflow-wrap:anywhere}
nav form{margin-left:auto}
main{max-width:960px;margin:1rem auto;padding:0 1rem}
h1{margin-top:0;overflow-wrap:anywhere}
.table-wrap{overflow-x:auto}
table{width:100%;border-collapse:collapse}
th,td{padding:0.5rem;border-bottom:1px solid #333;text-align:left}
a{color:#7ec8e3}
label{display:block;margin:0.8rem 0}
input{background:#111;color:#e0e0e0;border:1px solid #555;padding:0.5rem;border-radius:3px;font-size:1rem;max-width:100%}
label input{display:block;width:100%;max-width:24rem;margin-top:0.3rem}
button{background:#333;color:#e0e0e0;border:1px solid #555;padding:0.5rem 1rem;cursor:pointer;border-radius:3px;font-size:1rem}
button:disabled{opacity:0.45;cursor:not-allowed}
.actions{display:flex;gap:0.5rem;flex-wrap:wrap;margin:1rem 0}
.actions form{margin:0}
.flash{background:#2a2a1a;border:1px solid #665;padding:0.5rem 1rem;border-radius:4px;overflow-wrap:anywhere}
.note{background:#1f2a33;border:1px solid #3a5568;padding:0.5rem 1rem;border-radius:4px;overflow-wrap:anywhere}
.hint{color:#aaa;font-size:0.95rem}
.ref{color:#888;font-size:0.85rem}
.status{display:flex;gap:0.3rem 0.6rem;align-items:baseline;flex-wrap:wrap}
.pill{display:inline-block;padding:0.1rem 0.6rem;border-radius:999px;border:1px solid transparent;font-size:0.85rem;font-weight:600;white-space:nowrap}
.pill-ok{background:#12351f;border-color:#1f5a35;color:#7ee2a0}
.pill-busy{background:#3a2f0b;border-color:#6b5514;color:#f0c674}
.pill-off{background:#2a2a2a;border-color:#444;color:#bdbdbd}
.pill-bad{background:#3d1717;border-color:#7a2a2a;color:#ff9c9c}
.degraded h1{color:#f08080}
#console{background:#111;color:#e0e0e0;font-family:monospace;font-size:0.9rem;height:60vh;height:60dvh;overflow-y:auto;padding:0.5rem;white-space:pre-wrap;overflow-wrap:anywhere}
#console-state{color:#9a9;margin:0.2rem 0}
.console-send{display:flex;gap:0.5rem;margin-top:0.5rem}
.console-send input{flex:1;min-width:0;font-family:monospace}
pre{background:#111;padding:1rem;border-radius:4px;overflow-x:auto;max-width:100%}
code{overflow-wrap:anywhere}
@media (pointer:coarse){button{min-height:44px}input{min-height:44px}}
@media (min-width:700px){main{margin:2rem auto}th,td{padding:0.5rem 1rem}}
@media (max-width:640px){thead{display:none}table,tbody,tr,td{display:block}tr{border-bottom:1px solid #333;padding:0.5rem 0}td{padding:0.1rem 0;border-bottom:0}td:first-child{font-weight:600}}
`

// consoleJS attaches an EventSource to #console. The stream URL comes from
// the data-stream attribute, so this file carries no per-instance state.
// EventSource reconnects itself with Last-Event-ID, which the server reads as
// the resume cursor; a gap the ring has dropped renders as "— N lines
// skipped —" (§16.6).
//
// #console-conn says when the feed is not live: a pane that has silently
// stopped looks exactly like a quiet server. A stopped server is not a lost
// connection — the state line already says so — so the one stream end that
// follows a `stopped` frame stays quiet.
const consoleJS = `(function () {
	'use strict';
	var el = document.getElementById('console');
	var state = document.getElementById('console-state');
	var conn = document.getElementById('console-conn');
	if (!el || !el.dataset.stream) { return; }

	function note(text) {
		el.textContent += '— ' + text + ' —\n';
		el.scrollTop = el.scrollHeight;
	}

	function link(text) {
		if (!conn) { return; }
		conn.textContent = text;
		conn.hidden = !text;
	}

	// After a stopped frame the server ends the stream, and EventSource
	// reports that as an error before it retries. That one error is expected
	// and stays quiet. It is one error, not a latch: if the retry then fails
	// as well, the feed really is gone and the note has to say so.
	var expectClose = false;
	var src = new EventSource(el.dataset.stream);
	src.addEventListener('open', function () {
		expectClose = false;
		link('');
	});
	src.addEventListener('hello', function (e) {
		try {
			var d = JSON.parse(e.data);
			if (state && d.state) { state.textContent = d.state; }
		} catch (ex) { /* skip malformed frame */ }
	});
	src.addEventListener('line', function (e) {
		try {
			var d = JSON.parse(e.data);
			el.textContent += d.line + '\n';
		} catch (ex) { /* skip malformed frame */ }
		el.scrollTop = el.scrollHeight;
	});
	src.addEventListener('gap', function (e) {
		var n = 0;
		try { n = JSON.parse(e.data).skipped || 0; } catch (ex) {}
		note(n + ' lines skipped');
	});
	src.addEventListener('stopped', function (e) {
		var text = 'server stopped';
		try {
			var d = JSON.parse(e.data);
			if (d.state) { text = d.state; }
		} catch (ex) {}
		expectClose = true;
		if (state) { state.textContent = text; }
	});
	src.addEventListener('shutdown', function () { note('shutting down'); });
	src.addEventListener('close', function () {
		src.close();
		link('The console stream ended. Reload this page to reconnect.');
	});
	src.addEventListener('error', function () {
		if (src.readyState === 2) {
			// CLOSED: the browser gave up, because the answer was not an event
			// stream — in practice the redirect to the sign-in page once the
			// session has run out.
			link('Disconnected. You may have been signed out — reload this page to pick the console back up.');
		} else if (expectClose) {
			expectClose = false;
		} else {
			link('Connection lost — reconnecting…');
		}
	});
})();
`

// liveJS keeps the status on the instance list and detail pages current. It
// re-fetches the page it is on and swaps in the #live region when that
// changed, so there is one rendering of every page (the server's) and no JSON
// endpoint for a browser to call — /api/v1 stays bearer-only (D-40).
//
// data-live is the server's suggested interval in seconds: short while a
// server is in a phase that changes on its own, long otherwise.
// data-live-boost marks a page drawn straight after a button press, when the
// phase has not moved yet but is about to. Polling pauses while the tab is
// hidden. The X-Gvm-Poll header tells the server this is not a person
// arriving, so a poll never consumes another tab's flash message.
//
// Two things about the swap are deliberate. It compares what the server sent
// with what the server sent last time, not with the live DOM: anything else
// that rewrites the page — a browser's translation, an extension — would
// otherwise be undone on every poll. And it happens even while the keyboard
// focus is inside the region, putting the focus back on the same link or
// button afterwards: holding the swap back instead froze the status for good
// in a tab where a link had been ctrl-clicked, since the link keeps the focus.
const liveJS = `(function () {
	'use strict';
	var el = document.getElementById('live');
	var note = document.getElementById('live-note');
	if (!el || !window.fetch || !window.DOMParser) { return; }

	var boostUntil = el.hasAttribute('data-live-boost') ? Date.now() + 60000 : 0;
	var timer = null;
	var done = false;
	var busy = false;
	var last = el.innerHTML;

	// A control is recognised across a swap by what it does.
	function controlKey(node) {
		if (node.tagName === 'A') { return 'a ' + node.getAttribute('href'); }
		if (node.tagName === 'BUTTON' && node.form) { return 'b ' + node.form.getAttribute('action'); }
		return null;
	}

	function swap(html) {
		var active = document.activeElement;
		var key = active && active !== el && el.contains(active) ? controlKey(active) : null;
		el.innerHTML = html;
		if (!key) { return; }
		var controls = el.querySelectorAll('a, button');
		for (var i = 0; i < controls.length; i++) {
			if (controlKey(controls[i]) === key) {
				controls[i].focus({ preventScroll: true });
				return;
			}
		}
	}

	function say(text) {
		if (!note) { return; }
		note.textContent = text;
		note.hidden = !text;
	}

	function delay() {
		var s = parseInt(el.getAttribute('data-live'), 10);
		if (!(s > 0)) { s = 15; }
		if (Date.now() < boostUntil && s > 3) { s = 3; }
		return s * 1000;
	}

	function schedule() {
		clearTimeout(timer);
		if (!done && !document.hidden) { timer = setTimeout(tick, delay()); }
	}

	function apply(res, body) {
		var fresh = new DOMParser().parseFromString(body, 'text/html').getElementById('live');
		if (!fresh) {
			if (res.redirected || res.status === 401) {
				done = true;
				say('You have been signed out. Reload this page to sign in again.');
			} else if (res.status === 404) {
				done = true;
				say('This server is no longer listed. Reload this page, or go back to the list.');
			} else {
				say('The dashboard cannot reach its backend right now, so this status may be out of date. Your game servers are not affected. Retrying…');
			}
			return;
		}
		say('');
		el.setAttribute('data-live', fresh.getAttribute('data-live') || '15');
		var html = fresh.innerHTML;
		if (html !== last) {
			last = html;
			swap(html);
		}
	}

	// One poll at a time. Coming back to the tab asks for a poll straight
	// away, and without this that could overlap one already on its way: the
	// older answer could then land last and overwrite the newer status, or
	// clear the "signed out" note the other had just put up. A poll that
	// never answers is given up on, so it cannot hold the next one back.
	function tick() {
		if (busy || done) { return; }
		busy = true;
		var ctl = window.AbortController ? new AbortController() : null;
		var giveUp = setTimeout(function () { if (ctl) { ctl.abort(); } }, 20000);
		fetch(window.location.href, {
			credentials: 'same-origin',
			cache: 'no-store',
			headers: { 'X-Gvm-Poll': '1' },
			signal: ctl ? ctl.signal : undefined
		}).then(function (res) {
			return res.text().then(function (body) { apply(res, body); });
		}).catch(function () {
			say('Connection lost, so this status may be out of date. Retrying…');
		}).then(function () {
			clearTimeout(giveUp);
			busy = false;
			schedule();
		});
	}

	document.addEventListener('visibilitychange', function () {
		if (document.hidden) {
			clearTimeout(timer);
		} else if (!done) {
			tick();
		}
	});
	schedule();
})();
`
