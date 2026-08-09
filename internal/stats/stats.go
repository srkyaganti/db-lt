// Package stats holds THE definitions. One definition of throughput, one of each
// percentile, stated once and used everywhere.
//
// The harness this repo replaces defined throughput twice — once in its stats
// package and once in its runner — and silently overwrote one with the other. Two
// definitions of the same statistic in one codebase is not a style problem; it
// means nobody can tell which one produced a published number.
package stats

import (
	"math"
	"sort"
	"time"
)

// MinSamplesForP99 and MinSamplesForP999 are refusal thresholds, not advice.
//
// A percentile computed from fewer samples than this is an artefact of the largest
// one or two observations. The previous harness published p99 figures from
// 42-millisecond runs of 1,000 operations; Summary refuses rather than emitting a
// number a reader would reasonably assume was meaningful.
const (
	MinSamplesForP99  = 1000
	MinSamplesForP999 = 20000
)

// Summary is the computed view of one window. It is a convenience: the raw sample
// array is the artifact, and everything here can be recomputed from it by anyone
// who disagrees with these choices.
type Summary struct {
	Count int `json:"count"`

	MinNS  int64 `json:"min_ns"`
	MaxNS  int64 `json:"max_ns"`
	MeanNS int64 `json:"mean_ns"`

	P50NS  int64  `json:"p50_ns"`
	P90NS  int64  `json:"p90_ns"`
	P95NS  int64  `json:"p95_ns"`
	P99NS  *int64 `json:"p99_ns"`  // nil when count < MinSamplesForP99
	P999NS *int64 `json:"p999_ns"` // nil when count < MinSamplesForP999

	// StdDevNS supports the confidence intervals in the report. Reported from the
	// per-repetition means, never from the pooled sample array — see PairedDelta.
	StdDevNS int64 `json:"stddev_ns"`
}

// Percentile uses linear interpolation between closest ranks, the method NumPy
// and Excel call "linear". Named explicitly because the nearest-rank and
// exclusive methods differ by enough at p99 to matter, and a percentile whose
// method is unstated is not reproducible.
//
// Input must be sorted ascending.
func Percentile(sorted []int64, q float64) int64 {
	n := len(sorted)
	switch {
	case n == 0:
		return 0
	case n == 1:
		return sorted[0]
	}
	pos := q * float64(n-1)
	lo := int(math.Floor(pos))
	hi := int(math.Ceil(pos))
	if lo == hi {
		return sorted[lo]
	}
	frac := pos - float64(lo)
	return int64(math.Round(float64(sorted[lo]) + frac*float64(sorted[hi]-sorted[lo])))
}

// Summarise computes the summary for one window. It sorts a copy: the caller's
// array stays in arrival order, because arrival order is what the raw artifact
// preserves and what a reader needs to see a warm-up artefact or a stall.
func Summarise(samplesNS []int64) Summary {
	n := len(samplesNS)
	s := Summary{Count: n}
	if n == 0 {
		return s
	}
	sorted := make([]int64, n)
	copy(sorted, samplesNS)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })

	var sum float64
	for _, v := range sorted {
		sum += float64(v)
	}
	mean := sum / float64(n)

	var sq float64
	for _, v := range sorted {
		d := float64(v) - mean
		sq += d * d
	}

	s.MinNS, s.MaxNS = sorted[0], sorted[n-1]
	s.MeanNS = int64(math.Round(mean))
	s.P50NS = Percentile(sorted, 0.50)
	s.P90NS = Percentile(sorted, 0.90)
	s.P95NS = Percentile(sorted, 0.95)
	if n > 1 {
		s.StdDevNS = int64(math.Round(math.Sqrt(sq / float64(n-1))))
	}
	if n >= MinSamplesForP99 {
		v := Percentile(sorted, 0.99)
		s.P99NS = &v
	}
	if n >= MinSamplesForP999 {
		v := Percentile(sorted, 0.999)
		s.P999NS = &v
	}
	return s
}

// Throughput is the ONE definition: completed operations divided by wall-clock
// elapsed time. Not the reciprocal of mean latency, which differs whenever
// concurrency varies, and not completions divided by intended duration.
//
// Errors are excluded from the numerator but the operations that produced them
// still consumed elapsed time, which is the honest accounting: a variant that
// fails fast does not get credit for throughput it did not deliver.
func Throughput(completed int, elapsed time.Duration) float64 {
	if elapsed <= 0 {
		return 0
	}
	return float64(completed) / elapsed.Seconds()
}

// PairedDelta compares two variants across repetitions.
//
// Percentiles are not additive, so the subtraction table cannot be built from
// them: p50(A) − p50(B) is not "the cost of the layer that differs", and summing
// such differences across a chain produces a number with no meaning. The
// decomposition therefore operates on per-repetition MEANS, which are additive,
// and pairs them by repetition index.
//
// Pairing is only valid if the two variants were interleaved within each
// repetition — if all ten repetitions of A ran before all ten of B, index i of
// each shares nothing but its number, and any drift over the session lands
// entirely in the delta. The runner interleaves by a seeded permutation per
// repetition and records it; Valid reports whether that held.
type PairedDelta struct {
	A string `json:"a"`
	B string `json:"b"`

	// MeanDeltaNS is mean(A) − mean(B) across paired repetitions.
	MeanDeltaNS float64 `json:"mean_delta_ns"`
	// CI95NS is the half-width of the 95% confidence interval on that delta,
	// from the paired t distribution.
	CI95NS float64 `json:"ci95_ns"`
	N      int     `json:"n"`

	// BelowNoiseFloor is set when the delta does not exceed the A/A floor for the
	// same tier and suite. The report renders these as "below noise" rather than
	// as a number — a finding smaller than the instrument is not a finding, and
	// leaving that to the author's judgement is how it gets forgotten.
	BelowNoiseFloor bool    `json:"below_noise_floor"`
	NoiseFloorNS    float64 `json:"noise_floor_ns"`

	Interleaved bool `json:"interleaved"`
}

// Paired computes the delta between two equal-length series of per-repetition
// means.
func Paired(a, b []float64) (PairedDelta, bool) {
	n := len(a)
	if n == 0 || n != len(b) {
		return PairedDelta{}, false
	}
	diffs := make([]float64, n)
	var sum float64
	for i := range a {
		diffs[i] = a[i] - b[i]
		sum += diffs[i]
	}
	mean := sum / float64(n)

	d := PairedDelta{MeanDeltaNS: mean, N: n}
	if n < 2 {
		return d, true
	}
	var sq float64
	for _, v := range diffs {
		sq += (v - mean) * (v - mean)
	}
	sd := math.Sqrt(sq / float64(n-1))
	d.CI95NS = tCrit95(n-1) * sd / math.Sqrt(float64(n))
	return d, true
}

// tCrit95 gives the two-tailed 95% critical value for small degrees of freedom.
// A table rather than a dependency: the values below 30 are where using 1.96
// materially understates the interval, and at REPS=10 that is exactly where this
// operates.
func tCrit95(df int) float64 {
	table := map[int]float64{
		1: 12.706, 2: 4.303, 3: 3.182, 4: 2.776, 5: 2.571, 6: 2.447, 7: 2.365,
		8: 2.306, 9: 2.262, 10: 2.228, 11: 2.201, 12: 2.179, 13: 2.160, 14: 2.145,
		15: 2.131, 16: 2.120, 17: 2.110, 18: 2.101, 19: 2.093, 20: 2.086,
		21: 2.080, 22: 2.074, 23: 2.069, 24: 2.064, 25: 2.060, 26: 2.056,
		27: 2.052, 28: 2.048, 29: 2.045, 30: 2.042,
	}
	if v, ok := table[df]; ok {
		return v
	}
	if df < 1 {
		return 12.706
	}
	return 1.96
}
