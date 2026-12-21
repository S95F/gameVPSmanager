// Command devpreview serves the gvm dashboard on stubbed data so the pages
// can be eyeballed in a browser without Postgres or gvmd: every request is
// auto-authenticated as a stub user, the instance list is fixtures, and the
// console streams fake lines. Development only — never deployed.
//
//	go run ./tools/devpreview   # then open http://127.0.0.1:8130/instances
//
// The fixtures are alive enough to exercise the live refresh: Start, Stop and
// Restart walk a fixture through stopping → starting → running on a timer,
// and one fixture is held by a job so the refusal can be seen. -role viewer
// shows the pages as someone who may look but not act.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/S95F/gameVPSmanager/internal/auth"
	"github.com/S95F/gameVPSmanager/internal/authz"
	consolepkg "github.com/S95F/gameVPSmanager/internal/console"
	"github.com/S95F/gameVPSmanager/internal/lifecycle"
	"github.com/S95F/gameVPSmanager/internal/web"
)

type sessions struct{ role string }

func (s sessions) LookupSession(_ context.Context, id string) (*auth.Session, error) {
	return &auth.Session{ID: id, UserID: "u1", Email: s.role + "@example.com", DisplayName: "", Role: s.role}, nil
}

type tokens struct{}

func (tokens) LookupAPIToken(context.Context, []byte) (*auth.APIToken, error) {
	return nil, auth.ErrTokenNotFound
}
func (tokens) RecordTokenUse(context.Context, string, time.Time, string) error { return nil }

// fixture is one pretend server. rule picks the sentence and phase the pill,
// exactly as gvmd's status verb would hand them over.
type fixture struct {
	name, game string
	phase      lifecycle.Phase
	rule       lifecycle.Rule
	leased     bool // a job holds it: lifecycle buttons are refused
}

// world is the fixtures plus the timers that move them.
type world struct {
	mu       sync.Mutex
	fixtures []*fixture
}

func newWorld() *world {
	return &world{fixtures: []*fixture{
		{name: "pz-main", game: "projectzomboid", phase: lifecycle.PhaseRunning, rule: lifecycle.RuleReady},
		{name: "valheim-longname-eu-west-3b", game: "valheim", phase: lifecycle.PhaseDegraded, rule: lifecycle.RuleCrashLooping},
		{name: "mc-creative", game: "minecraft", phase: lifecycle.PhaseInstalling, rule: lifecycle.RuleLeaseInstall, leased: true},
		{name: "palworld-weekend", game: "palworld", phase: lifecycle.PhaseStopped, rule: lifecycle.RuleInactive},
	}}
}

func (wd *world) find(name string) *fixture {
	for _, f := range wd.fixtures {
		if f.name == name {
			return f
		}
	}
	return nil
}

func (wd *world) ListInstances(context.Context) ([]web.InstanceSummary, error) {
	wd.mu.Lock()
	defer wd.mu.Unlock()
	out := make([]web.InstanceSummary, 0, len(wd.fixtures))
	for _, f := range wd.fixtures {
		out = append(out, web.InstanceSummary{
			Name: f.name, Game: f.game, Phase: f.phase, Status: web.DashboardStatusText(f.rule),
		})
	}
	return out, nil
}

func (wd *world) GetInstance(_ context.Context, name string) (*web.InstanceDetail, error) {
	wd.mu.Lock()
	defer wd.mu.Unlock()
	f := wd.find(name)
	if f == nil {
		return nil, web.ErrInstanceNotFound
	}
	return &web.InstanceDetail{
		Name: f.name, Game: f.game, Phase: f.phase, Status: web.DashboardStatusText(f.rule),
	}, nil
}

// step is one stop on a fixture's way to where a button sent it.
type step struct {
	after time.Duration
	phase lifecycle.Phase
	rule  lifecycle.Rule
}

var (
	stopping = step{0, lifecycle.PhaseStopping, lifecycle.RuleShuttingDown}
	stopped  = step{4 * time.Second, lifecycle.PhaseStopped, lifecycle.RuleInactive}
	starting = step{0, lifecycle.PhaseStarting, lifecycle.RuleBooting}
	running  = step{6 * time.Second, lifecycle.PhaseRunning, lifecycle.RuleReady}
)

// walk moves a fixture through steps, each after its own delay. The first
// step is held back a moment, as a real dispatch is: the page that follows
// the button press still shows the old phase.
func (wd *world) walk(name string, steps ...step) (string, error) {
	wd.mu.Lock()
	defer wd.mu.Unlock()
	f := wd.find(name)
	if f == nil {
		return "", fmt.Errorf("no instance %q", name)
	}
	if f.leased {
		return "", &web.LeaseHeldError{Line: "install (steamcmd) started 4m ago by root"}
	}
	at := 1500 * time.Millisecond
	for _, st := range steps {
		st := st
		at += st.after
		time.AfterFunc(at, func() {
			wd.mu.Lock()
			f.phase, f.rule = st.phase, st.rule
			wd.mu.Unlock()
		})
	}
	return "op_dev", nil
}

func (wd *world) Start(_ context.Context, name, _ string) (string, error) {
	return wd.walk(name, starting, running)
}

func (wd *world) Stop(_ context.Context, name, _ string) (string, error) {
	return wd.walk(name, stopping, stopped)
}

func (wd *world) Restart(_ context.Context, name, _ string) (string, error) {
	return wd.walk(name, stopping, step{4 * time.Second, lifecycle.PhaseStarting, lifecycle.RuleBooting}, running)
}

func (wd *world) ConsoleSend(context.Context, string, string, string) error { return nil }

// Stream fakes a console. A fixture that is not up answers ErrConsoleDown,
// which the page shows as the stopped banner rather than a dead pane.
func (wd *world) Stream(ctx context.Context, instance string, from uint64, backlog int, emit func(consolepkg.Event)) error {
	wd.mu.Lock()
	f := wd.find(instance)
	up := f != nil && f.phase != lifecycle.PhaseStopped && f.phase != lifecycle.PhaseInstalling
	wd.mu.Unlock()
	if !up {
		return web.ErrConsoleDown
	}

	seq := from
	if seq == 0 {
		seq = 1
	}
	var batch []consolepkg.Line
	for i := 0; i < 25; i++ {
		batch = append(batch, consolepkg.Line{Seq: seq, At: time.Now(),
			Text: fmt.Sprintf("[dev] boot line %d — a fairly long console line to exercise wrapping behaviour on narrow phone screens without a terminator", seq)})
		seq++
	}
	emit(consolepkg.Event{Ev: consolepkg.EvLines, Lines: batch})
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
			emit(consolepkg.Event{Ev: consolepkg.EvLines, Lines: []consolepkg.Line{
				{Seq: seq, At: time.Now(), Text: fmt.Sprintf("[dev] tick %d", seq)}}})
			seq++
		}
	}
}

func main() {
	addr := flag.String("addr", "127.0.0.1:8130", "loopback address to serve on")
	role := flag.String("role", "operator", "role of the auto-signed-in stub user: viewer, operator, admin or owner")
	flag.Parse()
	// A role the pages cannot parse renders every page as "datastore down",
	// which reads as a broken preview rather than a mistyped flag.
	if _, err := authz.ParseRole(*role); err != nil {
		log.Fatalf("-role: %v", err)
	}

	wd := newWorld()
	s, err := web.New(web.Config{
		Addr:            *addr,
		SessionQuerier:  sessions{role: *role},
		TokenQuerier:    tokens{},
		InstanceQuerier: wd,
		Dispatcher:      wd,
		Console:         wd,
		InsecureCookies: true,
	})
	if err != nil {
		log.Fatal(err)
	}
	h := s.Handler()
	wrapped := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Auto-authenticate every request with a dev session cookie EXCEPT the
		// login pages, so those still render their logged-out forms (the smoke
		// test renders /login; an injected session would just redirect it away).
		if !strings.HasPrefix(r.URL.Path, "/login") {
			r.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "dev"})
		}
		h.ServeHTTP(w, r)
	})
	log.Printf("devpreview as %s on http://%s/instances", *role, *addr)
	log.Fatal(http.ListenAndServe(*addr, wrapped))
}
