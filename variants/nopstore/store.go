// Package nopstore is the harness control. It talks to no database at all.
//
// Every measured latency in this repository is the sum of three things: the
// database's work, the library's work, and the harness's own work — timer
// wake-up, goroutine scheduling, channel handoff, and the cost of taking two
// timestamps. The third is invisible unless you measure it, and on a fast local
// setup it is not small: Go's timer granularity plus a scheduler round trip can be
// tens of microseconds, which is the same order as the library differences this
// repo exists to report.
//
// nop runs the identical runner path with a no-op operation. Its p50 is the
// instrument's floor. Any finding at or below it is the instrument, not the
// libraries, and the report says so rather than leaving it to the reader.
//
// It is a control, never a published variant, and it is excluded from every
// subtraction by name.
package nopstore

import (
	"context"
	"time"

	"github.com/srkyaganti/db-lt/internal/domain"
	"github.com/srkyaganti/db-lt/internal/store"
)

type Store struct{}

// New ignores the DSN: opening a connection would defeat the purpose.
func New(_ context.Context, _ string) (store.Store, error) { return &Store{}, nil }

func (s *Store) Name() string { return "nop" }
func (s *Store) Close() error { return nil }

// Every method returns a zero value immediately. No allocation, no syscall, no
// context check — the goal is to leave only the runner's own overhead.
func (s *Store) Ping(context.Context) error { return nil }

func (s *Store) CustomerByID(context.Context, int64) (domain.Customer, error) {
	return domain.Customer{}, nil
}

func (s *Store) OrdersByCustomer(context.Context, int64, int32, int32) ([]domain.OrderSummary, error) {
	return nil, nil
}

func (s *Store) ProductByID(context.Context, int64) (domain.Product, error) {
	return domain.Product{}, nil
}

func (s *Store) CustomerProfile(context.Context, int64) (domain.CustomerProfile, error) {
	return domain.CustomerProfile{}, nil
}

func (s *Store) OrderWithItems(context.Context, int64) (domain.OrderWithItems, error) {
	return domain.OrderWithItems{}, nil
}

func (s *Store) VendorRevenue(context.Context, time.Time, int32) ([]domain.VendorRevenue, error) {
	return nil, nil
}

func (s *Store) PlaceOrder(context.Context, domain.NewOrder) (int64, error) { return 0, nil }
