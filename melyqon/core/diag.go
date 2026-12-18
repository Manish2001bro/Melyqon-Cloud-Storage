package core

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/rclone/rclone/fs/rc"
)

// A small in-memory event log (last 400 lines). It holds timings and error
// messages only (never cookies, keys or file contents) so a user can copy it
// from Settings and send it when something is slow or fails.
var (
	diagMu    sync.Mutex
	diagLines []string
)

func diagf(format string, a ...any) {
	line := time.Now().Format("15:04:05.000") + " " + fmt.Sprintf(format, a...)
	diagMu.Lock()
	diagLines = append(diagLines, line)
	if len(diagLines) > 400 {
		diagLines = diagLines[len(diagLines)-400:]
	}
	diagMu.Unlock()
}

// timed logs how long a step took: defer timed("step")().
func timed(step string) func() {
	t0 := time.Now()
	diagf("%s: start", step)
	return func() { diagf("%s: done in %s", step, time.Since(t0).Round(time.Millisecond)) }
}

func rcDiagLog(ctx context.Context, in rc.Params) (rc.Params, error) {
	diagMu.Lock()
	defer diagMu.Unlock()
	return ok("log", strings.Join(diagLines, "\n"), "version", Version), nil
}
