package cli

import (
	"context"
	"errors"
	"testing"

	"github.com/S95F/gameVPSmanager/internal/instance"
)

// TestGvmdConsoleSendRefusesAnIllegalName: console.send's instance name comes
// from the web tier, which took it from a URL. Deriving the socket path from
// a name that is not legal panics (instance.MustValidName), and in gvmd a
// panic is the whole daemon. It must come back as an error instead.
func TestGvmdConsoleSendRefusesAnIllegalName(t *testing.T) {
	b := &gvmdBackend{}
	for _, name := range []string{"A", "Bad_Name", "a", "pz--main", "../../etc/passwd", ""} {
		err := b.consoleSend(context.Background(), name, "say hello")
		if !errors.Is(err, instance.ErrName) {
			t.Errorf("consoleSend(%q) = %v, want an invalid-name error", name, err)
		}
	}
}
