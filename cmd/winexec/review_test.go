package main

import (
	"strings"
	"testing"
	"time"
)

// A host that freezes after the handshake (no session is ever opened, or an
// exec is never answered) must not outlive --timeout, nor the cleanup bound.
func TestFrozenHostHonoursTimeoutAndCleanupBound(t *testing.T) {
	saved := cleanupBound

	defer func() { cleanupBound = saved }()

	cleanupBound = 300 * time.Millisecond

	for name, b := range map[string]behaviour{
		"no session":      {freeze: true},
		"exec unanswered": {noExecReply: true},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, b)
			e.opts.Timeout = 400 * time.Millisecond

			start := time.Now()

			code, err, _, errs := runEnv(t, e)
			wantFail(t, code, err, ExTempFail, "timeout")

			if d := time.Since(start); d > 5*time.Second {
				t.Fatalf("took %v: the freeze outlived the bounds", d)
			}

			// the cleanup could not run: the report must not claim it did
			if strings.Contains(err.Error(), "was killed and its directory removed") {
				t.Fatalf("claims a cleanup that did not happen: %v", err)
			}

			if !strings.Contains(err.Error(), "may remain") || !strings.Contains(errs, "may remain") {
				t.Fatalf("no warning: %v / %q", err, errs)
			}
		})
	}
}

func TestTimeoutReportsCleanupDone(t *testing.T) {
	e := newEnv(t, behaviour{hang: true})
	e.opts.Timeout = 500 * time.Millisecond

	code, err, _, _ := runEnv(t, e)
	wantFail(t, code, err, ExTempFail, "the remote process was killed and its directory removed")
}
