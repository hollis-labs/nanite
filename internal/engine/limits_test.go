package engine

import (
	"testing"
	"time"

	"github.com/hollis-labs/nanite/internal/provider/fake"
	"github.com/hollis-labs/nanite/internal/selftools"
)

// The engine's stream idle timeout and bash timeouts default to 600 seconds
// (and 3600 at most for bash) and follow Config.
func TestEngineLimitDefaults(t *testing.T) {
	e, _, _ := setupEngine(t, fake.New(), "")
	if got := e.idleTimeout(); got != 600*time.Second {
		t.Fatalf("idle timeout %v", got)
	}
	if got := e.bashLimits(); got != (selftools.BashLimits{Default: 600 * time.Second, Max: 3600 * time.Second}) {
		t.Fatalf("bash limits %+v", got)
	}
	e.cfg.IdleTimeout, e.cfg.BashTimeout, e.cfg.BashMaxTimeout = time.Minute, 2*time.Minute, 3*time.Minute
	if e.idleTimeout() != time.Minute || e.bashLimits() != (selftools.BashLimits{Default: 2 * time.Minute, Max: 3 * time.Minute}) {
		t.Fatalf("configured: %v %+v", e.idleTimeout(), e.bashLimits())
	}
	if cap(e.children) != 4 || cap(e.leads) != 4 {
		t.Fatalf("subtask slots %d %d", cap(e.children), cap(e.leads))
	}
}

func TestEngineSubtaskLimitMax(t *testing.T) {
	e, _, _ := setupEngine(t, fake.New(), "")
	cfg := e.cfg
	cfg.SubtaskLimit, cfg.SubtaskLimitMax = 12, 16
	big, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer big.Close()
	if cap(big.children) != 12 || cap(big.leads) != 12 {
		t.Fatalf("subtask slots %d %d", cap(big.children), cap(big.leads))
	}
}
