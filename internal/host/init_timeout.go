package host

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"time"
)

// initContext permits an operator to budget cold initialization separately from
// serving calls. The parent deadline still wins, and an omitted setting retains
// the cell's existing call timeout. Invalid settings never disable the bound.
func (p *Cell) initContext(ctx context.Context) (context.Context, context.CancelFunc, error) {
	raw := os.Getenv("PULP_INIT_TIMEOUT_MS")
	if raw == "" {
		bounded, cancel := p.callContext(ctx)
		return bounded, cancel, nil
	}
	milliseconds, err := strconv.ParseUint(raw, 10, 32)
	if err != nil || milliseconds == 0 || milliseconds > 900000 {
		return nil, nil, fmt.Errorf("PULP_INIT_TIMEOUT_MS must be between 1 and 900000")
	}
	bounded, cancel := context.WithTimeout(ctx, time.Duration(milliseconds)*time.Millisecond)
	return bounded, cancel, nil
}
