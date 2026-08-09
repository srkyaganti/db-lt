// Package runner is the open-loop load generator.
//
// Four properties, each of which exists because its absence produced a wrong
// number in a real harness:
//
//  1. Latency is measured from the INTENDED send time, not the actual one. A
//     closed-loop generator that sends as fast as it can only measures throughput,
//     and when the system falls behind it stops issuing work — so the recorded
//     latencies get *better* exactly as the system collapses. That is coordinated
//     omission, and it makes a failing system look best.
//
//  2. Every worker owns its RNG. math/rand's Rand is not goroutine-safe; sharing
//     one is a data race that also destroys seed reproducibility.
//
//  3. Warm-up is read-only, excluded from the samples, and touches every
//     connection in the pool. A single-threaded warm-up leaves connection setup
//     inside the measured window, which shows up as a maximum sample orders of
//     magnitude above the minimum.
//
//  4. Errors are counted, never silently dropped, and never cause the result file
//     to be skipped. A result with 412 errors is data; a missing file looks like
//     the variant was never tested.
package runner

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"sync"
	"time"
)

// Op is one measured unit of work. It receives its own worker's RNG so no source
// is ever shared.
type Op func(ctx context.Context, rng *rand.Rand) error

type Config struct {
	Workers int
	// RatePerSec is the offered rate. Zero means closed loop, which is only used
	// by the correctness gate — never by a timed suite.
	RatePerSec float64
	Duration   time.Duration
	Seed       uint64
	// OpTimeout bounds a single operation. Without it one stalled statement
	// blocks its worker for the whole window, the tail is unbounded, and the
	// backlog measurement becomes meaningless.
	OpTimeout time.Duration
}

type Result struct {
	// SamplesNS is every latency, in arrival order. Arrival order rather than
	// sorted: this is the artifact, and a reader needs to be able to see a
	// warm-up artefact or a mid-window stall, which sorting destroys.
	SamplesNS []int64

	Completed int
	Errors    int
	// ErrorsByKind is capped and aggregated so a pathological run cannot produce
	// a gigabyte of error strings, while still naming what went wrong.
	ErrorsByKind map[string]int

	Elapsed time.Duration

	// KeptUp reports whether the generator sustained the offered rate. This is
	// often the most honest number in a result set, and a latency percentile from
	// a window where it is false must never be quoted without saying so.
	KeptUp bool
	// MaxBacklog is the largest observed gap between intended and actual dispatch.
	MaxBacklogNS int64
	// Attempted is what the schedule called for; Completed + Errors may be lower
	// if the window ended with work still owed.
	Attempted int

	// InFlightMean is the average number of operations actually in flight, by
	// Little's Law: throughput x mean latency.
	//
	// This is reported because worker count and concurrency are not the same
	// thing, and conflating them is the easiest way to misread this suite. In an
	// OPEN loop the workers are a ceiling: at 1,500 ops/s with a 270 us service
	// time only 0.4 operations are in flight, so 100 workers and 500 workers give
	// identical results and the worker axis appears to do nothing. In a CLOSED
	// loop every worker is always busy, so in-flight equals the worker count by
	// construction and the axis means what a reader assumes it means.
	InFlightMean float64

	// ClosedLoop records which of the two was run, because a latency figure means
	// something different in each and the report must not mix them.
	ClosedLoop bool
}

// Run executes one measured window.
func Run(ctx context.Context, cfg Config, op Op) (Result, error) {
	if cfg.Workers < 1 {
		return Result{}, fmt.Errorf("workers must be >= 1")
	}
	if cfg.Duration <= 0 {
		return Result{}, fmt.Errorf("duration must be > 0")
	}
	if cfg.OpTimeout <= 0 {
		cfg.OpTimeout = 5 * time.Second
	}

	expected := int(cfg.RatePerSec * cfg.Duration.Seconds())
	if cfg.RatePerSec <= 0 {
		expected = 0
	}

	type sample struct {
		ns  int64
		err error
	}

	// Preallocated per-worker slices. Appending to a shared slice under a mutex —
	// which the previous harness did — serialises every worker on the sample
	// append and measures the mutex as much as the database.
	per := make([][]int64, cfg.Workers)
	perErr := make([]map[string]int, cfg.Workers)
	perCount := make([]int, cfg.Workers)
	perErrs := make([]int, cfg.Workers)
	perBacklog := make([]int64, cfg.Workers)
	capHint := expected/cfg.Workers + 64
	for i := range per {
		per[i] = make([]int64, 0, capHint)
		perErr[i] = map[string]int{}
	}

	// The schedule. Intended send times are computed up front from a fixed origin
	// so that a slow dispatch never shifts later deadlines — that shifting is
	// precisely what hides coordinated omission.
	work := make(chan int, cfg.Workers*4)
	start := time.Now()
	deadline := start.Add(cfg.Duration)

	var wg sync.WaitGroup
	for w := 0; w < cfg.Workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			// One PCG per worker, seeded from (seed, workerID). Deterministic and
			// unshared.
			rng := rand.New(rand.NewPCG(cfg.Seed, uint64(w)+1))
			for seq := range work {
				var intended time.Time
				if cfg.RatePerSec > 0 {
					offset := time.Duration(float64(seq) / cfg.RatePerSec * float64(time.Second))
					intended = start.Add(offset)
					if d := time.Until(intended); d > 0 {
						t := time.NewTimer(d)
						select {
						case <-t.C:
						case <-ctx.Done():
							t.Stop()
							return
						}
					}
				} else {
					intended = time.Now()
				}

				dispatch := time.Now()
				if lag := dispatch.Sub(intended); lag > 0 && lag.Nanoseconds() > perBacklog[w] {
					perBacklog[w] = lag.Nanoseconds()
				}

				opCtx, cancel := context.WithTimeout(ctx, cfg.OpTimeout)
				err := op(opCtx, rng)
				cancel()

				// Measured from the INTENDED time, not from dispatch. This is the
				// whole point of an open loop.
				elapsed := time.Since(intended).Nanoseconds()

				if err != nil {
					perErrs[w]++
					perErr[w][classify(err)]++
					// The sample is still recorded. An error that took 4ms
					// consumed 4ms; dropping it would flatter whichever variant
					// failed most.
					per[w] = append(per[w], elapsed)
					continue
				}
				perCount[w]++
				per[w] = append(per[w], elapsed)
			}
		}(w)
	}

	// Dispatch loop.
	attempted := 0
	if cfg.RatePerSec > 0 {
		for seq := 0; seq < expected; seq++ {
			select {
			case work <- seq:
				attempted++
			case <-ctx.Done():
				goto done
			}
			if time.Now().After(deadline.Add(2 * time.Second)) {
				// The window has overrun its budget by a wide margin; stop
				// issuing rather than letting a collapsed run continue forever.
				break
			}
		}
	} else {
		// Closed loop: no schedule, every worker takes the next unit as soon as it
		// finishes the last. This is the saturation question — "what can N
		// concurrent clients extract, and what latency do they see" — and it is a
		// genuinely different measurement from open-loop latency at a fixed rate.
		//
		// Coordinated omission does not apply here because there is no intended
		// send time to fall behind: the system is by definition keeping up with a
		// load defined as "whatever it can do".
		for time.Now().Before(deadline) {
			select {
			case work <- attempted:
				attempted++
			case <-ctx.Done():
				goto done
			}
		}
	}
done:
	close(work)
	wg.Wait()
	elapsed := time.Since(start)

	res := Result{
		Elapsed:      elapsed,
		Attempted:    attempted,
		ErrorsByKind: map[string]int{},
	}
	total := 0
	for i := range per {
		total += len(per[i])
	}
	res.SamplesNS = make([]int64, 0, total)
	for i := range per {
		res.SamplesNS = append(res.SamplesNS, per[i]...)
		res.Completed += perCount[i]
		res.Errors += perErrs[i]
		if perBacklog[i] > res.MaxBacklogNS {
			res.MaxBacklogNS = perBacklog[i]
		}
		for k, v := range perErr[i] {
			res.ErrorsByKind[k] += v
		}
	}

	if res.Completed > 0 && elapsed > 0 {
		var sum float64
		for _, v := range res.SamplesNS {
			sum += float64(v)
		}
		res.InFlightMean = sum / float64(elapsed.Nanoseconds())
	}
	res.ClosedLoop = cfg.RatePerSec <= 0

	// KeptUp: the generator sustained the offered rate if it issued essentially
	// everything the schedule called for within the window, and the worst
	// dispatch lag stayed bounded. A monotonically growing backlog is the signal
	// that a latency percentile from this window is not meaningful.
	if cfg.RatePerSec > 0 {
		issued := float64(res.Completed+res.Errors) / float64(expected)
		res.KeptUp = issued >= 0.99 && res.MaxBacklogNS < int64(2*time.Second)
	} else {
		res.KeptUp = true
	}
	return res, nil
}

// classify buckets an error. Structural comparison first — errors.Is against
// sentinels and context's own errors, never a substring match on a driver's
// message, because "no rows in result set" and "record not found" are the same
// condition spelled two ways and matching either literally is how a whole variant
// disappears from a dataset.
//
// Anything unrecognised keeps a truncated message. Bucketing everything as
// "other" makes a 100%-failure window indistinguishable from a healthy one in the
// result file, and the operator then has to reproduce the failure by hand to find
// out what it was. The text is capped so a pathological run cannot write a
// gigabyte of error strings.
func classify(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	}
	msg := err.Error()
	if len(msg) > 160 {
		msg = msg[:160] + "…"
	}
	return "other: " + msg
}
