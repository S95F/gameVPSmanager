package webstore

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/S95F/gameVPSmanager/internal/console"
	"github.com/S95F/gameVPSmanager/internal/gvmd"
	"github.com/S95F/gameVPSmanager/internal/web"
)

// TestConsoleStreamRefusesAnIllegalName: the name comes from a URL, and
// deriving the socket path from one that is not legal panics. It is answered
// as the missing server it is.
func TestConsoleStreamRefusesAnIllegalName(t *testing.T) {
	for _, name := range []string{"A", "Bad_Name", "../../etc", ""} {
		err := Console{}.Stream(context.Background(), name, 0, 0, func(console.Event) {
			t.Errorf("%q: an event was emitted", name)
		})
		if !errors.Is(err, web.ErrInstanceNotFound) {
			t.Errorf("Stream(%q) = %v, want ErrInstanceNotFound", name, err)
		}
	}
}

// TestViewErrClassifiesByCodeNotText: the pages decide between "server not
// found", "a backend is down" and "the status could not be read" from what
// this returns. It must go by gvmd's machine code: the refusal's text quotes
// the instance name, and an internal error's text can say anything.
func TestViewErrClassifiesByCodeNotText(t *testing.T) {
	cases := []struct {
		name         string
		err          error
		notFound     bool
		backendIsOut bool
	}{
		{
			name:     "a name gvmd does not have",
			err:      &gvmd.RemoteError{Code: gvmd.CodeNotFound, Message: `no instance "pz-main" on this host`},
			notFound: true,
		},
		{
			// The name is quoted in the message; it must not read as a
			// datastore failure.
			name:     "a missing name that mentions the store",
			err:      &gvmd.RemoteError{Code: gvmd.CodeNotFound, Message: `no instance "datastore-unavailable" on this host`},
			notFound: true,
		},
		{
			name:         "gvmd not answering",
			err:          fmt.Errorf("%w: dial unix: connection refused", gvmd.ErrGatewayDown),
			backendIsOut: true,
		},
		{
			name:         "gvmd reporting the datastore down",
			err:          &gvmd.RemoteError{Code: gvmd.CodeDegraded, Message: "the datastore is unavailable"},
			backendIsOut: true,
		},
		{
			// Neither: the sweep failed. Not a 404, and not the Postgres page.
			name: "an internal error",
			err:  &gvmd.RemoteError{Code: gvmd.CodeInternal, Message: "reading the instance store: permission denied"},
		},
		{
			name: "a read that timed out",
			err:  errors.New("gvmd: read: i/o timeout"),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := viewErr(tc.err)
			if is := errors.Is(got, web.ErrInstanceNotFound); is != tc.notFound {
				t.Errorf("errors.Is(_, ErrInstanceNotFound) = %v, want %v (%v)", is, tc.notFound, got)
			}
			if is := errors.Is(got, web.ErrControlUnavailable); is != tc.backendIsOut {
				t.Errorf("errors.Is(_, ErrControlUnavailable) = %v, want %v (%v)", is, tc.backendIsOut, got)
			}
		})
	}
}
