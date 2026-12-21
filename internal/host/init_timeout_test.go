package host

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/tetratelabs/wazero/api"
)

type initializationBudgetModule struct{ api.Module }

func (initializationBudgetModule) IsClosed() bool { return false }

type initializationBudgetFunction struct {
	api.Function
	entered *int
}

func (f initializationBudgetFunction) Call(ctx context.Context, _ ...uint64) ([]uint64, error) {
	*f.entered++
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(60 * time.Millisecond):
		return []uint64{0}, nil
	}
}

func initializationBudgetCell(entered *int) *Cell {
	f := initializationBudgetFunction{entered: entered}
	return &Cell{module: initializationBudgetModule{}, initFn: f, shutdownFn: f,
		callTimeout: 15 * time.Millisecond, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

func TestCellInitializationBudgetDoesNotExtendServingCalls(t *testing.T) {
	t.Setenv("PULP_INIT_TIMEOUT_MS", "1000")
	t.Setenv("PULP_MEMORY_DIAGNOSTICS", "false")
	entered := 0
	cell := initializationBudgetCell(&entered)
	if err := cell.Init(context.Background(), nil); err != nil {
		t.Fatalf("initialization should outlive the serving-call budget: %v", err)
	}
	if err := cell.Shutdown(context.Background()); err == nil {
		t.Fatal("startup override incorrectly extended a normal lifecycle call")
	}
	if entered != 2 {
		t.Fatalf("expected both lifecycle calls, got %d", entered)
	}
}

func TestCellInitializationBudgetDefaultsToCallBudget(t *testing.T) {
	t.Setenv("PULP_INIT_TIMEOUT_MS", "")
	entered := 0
	if err := initializationBudgetCell(&entered).Init(context.Background(), nil); err == nil {
		t.Fatal("omitted startup override lost the existing deadline")
	}
}

func TestCellInitializationBudgetHonorsParentCancellation(t *testing.T) {
	t.Setenv("PULP_INIT_TIMEOUT_MS", "1000")
	entered := 0
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := initializationBudgetCell(&entered).Init(ctx, nil); err == nil {
		t.Fatal("startup override ignored cancellation")
	}
}

func TestCellInitializationBudgetRejectsInvalidOverride(t *testing.T) {
	for _, value := range []string{"0", "-1", "900001", "999999999999999999999", "forever"} {
		t.Run(value, func(t *testing.T) {
			t.Setenv("PULP_INIT_TIMEOUT_MS", value)
			entered := 0
			if err := initializationBudgetCell(&entered).Init(context.Background(), nil); err == nil || entered != 0 {
				t.Fatalf("invalid budget entered the guest: error=%v entered=%d", err, entered)
			}
		})
	}
}
