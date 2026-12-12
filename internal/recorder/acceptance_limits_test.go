package recorder

import (
	"os"
	"strconv"
	"testing"
	"time"
)

// Test-only budgets. Overrides are positive whole milliseconds; reject
// malformed values rather than silently weakening an acceptance run.
func recordingBudget(t *testing.T, name string, defaultMS int) time.Duration {
	t.Helper()
	key := "NVR_TEST_" + name + "_MS"
	ms := defaultMS
	if v, ok := os.LookupEnv(key); ok {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 || n > 86400000 {
			t.Fatalf("%s must be in [1,86400000], got %q", key, v)
		}
		ms = n
	}
	t.Logf("%s=%d", key, ms)
	return time.Duration(ms) * time.Millisecond
}
