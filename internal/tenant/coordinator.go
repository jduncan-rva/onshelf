package tenant

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"
)

// CoordinatorConfig wires a Coordinator. Pass runs one background pass (for
// example a worker's RunOnce) against a leased family database.
type CoordinatorConfig struct {
	Pool     *Pool
	Registry Registry
	Families func(ctx context.Context) ([]string, error)
	Pass     func(ctx context.Context, familyID string, lease *Lease) error
	Workers  int
	Interval time.Duration
	Logger   *slog.Logger
}

type passState uint8

const (
	queued passState = iota + 1
	running
	rerun // running, with one more pass pending
)

// Coordinator runs per-family passes on a fixed set of worker goroutines.
// Each family has at most one pass running and at most one pending.
type Coordinator struct {
	cfg    CoordinatorConfig
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu      sync.Mutex
	cond    *sync.Cond
	stopped bool
	queue   []string
	state   map[string]passState
}

// StartCoordinator sweeps active families immediately and then every
// Interval until ctx is cancelled or Stop is called.
func StartCoordinator(ctx context.Context, cfg CoordinatorConfig) (*Coordinator, error) {
	if cfg.Pool == nil || cfg.Registry == nil || cfg.Families == nil || cfg.Pass == nil || cfg.Logger == nil || cfg.Workers < 1 || cfg.Interval <= 0 {
		return nil, fmt.Errorf("tenant coordinator requires a pool, families lister, pass, logger, positive workers and interval")
	}
	c := &Coordinator{cfg: cfg, state: make(map[string]passState)}
	c.cond = sync.NewCond(&c.mu)
	c.ctx, c.cancel = context.WithCancel(ctx)
	c.wg.Add(1 + cfg.Workers)
	go c.sweeper()
	for range cfg.Workers {
		go c.worker()
	}
	return c, nil
}

// Wake schedules a pass for familyID, coalescing with any queued or running
// pass. It is a no-op after shutdown.
func (c *Coordinator) Wake(familyID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return
	}
	switch c.state[familyID] {
	case 0:
		c.state[familyID] = queued
		c.queue = append(c.queue, familyID)
		c.cond.Signal()
	case running:
		c.state[familyID] = rerun
	}
}

// Stop cancels in-flight passes and waits for every goroutine to exit, so no
// leases remain held when it returns. It is safe to call more than once.
func (c *Coordinator) Stop() {
	c.halt()
	c.cancel()
	c.wg.Wait()
}

func (c *Coordinator) halt() {
	c.mu.Lock()
	c.stopped = true
	c.mu.Unlock()
	c.cond.Broadcast()
}

func (c *Coordinator) sweeper() {
	defer c.wg.Done()
	defer c.halt()
	ticker := time.NewTicker(c.cfg.Interval)
	defer ticker.Stop()
	for {
		c.sweep()
		select {
		case <-c.ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (c *Coordinator) sweep() {
	ids, err := c.cfg.Families(c.ctx)
	if err != nil {
		if c.ctx.Err() == nil {
			c.cfg.Logger.Error("tenant sweep: list families failed")
		}
		return
	}
	for _, id := range ids {
		c.Wake(id)
	}
}

func (c *Coordinator) worker() {
	defer c.wg.Done()
	for {
		c.mu.Lock()
		for len(c.queue) == 0 && !c.stopped {
			c.cond.Wait()
		}
		if c.stopped || c.ctx.Err() != nil {
			c.mu.Unlock()
			return
		}
		id := c.queue[0]
		c.queue = c.queue[1:]
		c.state[id] = running
		c.mu.Unlock()

		c.run(id)

		c.mu.Lock()
		if c.state[id] == rerun && !c.stopped {
			c.state[id] = queued
			c.queue = append(c.queue, id)
			c.cond.Signal()
		} else {
			delete(c.state, id)
		}
		c.mu.Unlock()
	}
}

// run is acquire -> pass -> release. Errors are logged with the family ID
// only, since their text may carry private reading data.
func (c *Coordinator) run(id string) {
	_, lease, err := c.cfg.Pool.AcquireActive(c.ctx, c.cfg.Registry, id)
	if err != nil {
		if !errors.Is(err, ErrClosed) && !errors.Is(err, ErrInactive) && c.ctx.Err() == nil {
			c.cfg.Logger.Error("tenant pass: acquire family failed", "family", id)
		}
		return
	}
	defer func() {
		if err := lease.Release(); err != nil {
			c.cfg.Logger.Error("tenant pass: release family failed", "family", id)
		}
	}()
	if err := c.cfg.Pass(c.ctx, id, lease); err != nil && c.ctx.Err() == nil {
		c.cfg.Logger.Error("tenant pass failed", "family", id)
	}
}
