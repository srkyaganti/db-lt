// Package report turns results/<run-id>/ into reports/ and charts/.
//
// A pure function of committed data: no network, no database, no clock. That is
// what lets anyone regenerate every table and chart from the repository alone and
// check that they match what was published — and it is what CI asserts, by
// regenerating and requiring an empty diff.
package report

import (
	"fmt"
	"math"
	"sort"

	"github.com/srkyaganti/db-lt/internal/results"
	"github.com/srkyaganti/db-lt/internal/stats"
	"github.com/srkyaganti/db-lt/internal/variants"
)

// Model is the whole run, reshaped for rendering.
type Model struct {
	Env     *results.Env
	Samples []results.Sample

	Suites   []string
	Labels   []string
	Measured []string

	// Cells[label][suite] is every repetition of one (variant, suite).
	Cells map[string]map[string][]results.Sample

	// InstrumentFloorNS[suite] is the nop control's mean — timer wake-up,
	// scheduling and two timestamps, with no database involved. Every other
	// number in the report contains this.
	InstrumentFloorNS map[string]float64

	// NoiseFloorNS[suite] is |mean(aa-twin) − mean(pgx-raw)| — the same code under
	// two labels. It is the smallest difference this instrument can distinguish,
	// and anything below it is not a finding.
	NoiseFloorNS map[string]float64

	Subtractions []SubtractionResult
	Warnings     []string
}

// SubtractionResult is one row of the decomposition table.
type SubtractionResult struct {
	Suite    string
	A, B     string
	Isolates string

	Delta stats.PairedDelta

	// SQLIdentical is carried through from the suite so a delta is never
	// attributed to query building when both sides ran the same statements.
	SQLIdentical bool
	// Note carries the reason a row is not publishable as a quantity.
	Note string
}

// Build assembles the model. It never drops a sample: a window with 100% errors
// is data, and the report says so rather than omitting the row.
func Build(env *results.Env, samples []results.Sample) *Model {
	m := &Model{
		Env:               env,
		Samples:           samples,
		Cells:             map[string]map[string][]results.Sample{},
		InstrumentFloorNS: map[string]float64{},
		NoiseFloorNS:      map[string]float64{},
	}

	suiteSeen, labelSeen := map[string]bool{}, map[string]bool{}
	for _, s := range samples {
		if m.Cells[s.Label] == nil {
			m.Cells[s.Label] = map[string][]results.Sample{}
		}
		m.Cells[s.Label][s.Suite] = append(m.Cells[s.Label][s.Suite], s)
		suiteSeen[s.Suite] = true
		labelSeen[s.Label] = true
	}
	m.Suites = sortedKeys(suiteSeen)
	m.Labels = sortedKeys(labelSeen)

	control := map[string]bool{}
	for _, e := range variants.All() {
		if e.Control {
			control[e.Name] = true
		}
	}
	for _, l := range m.Labels {
		if !control[l] {
			m.Measured = append(m.Measured, l)
		}
	}

	// stmt_mode must be single-valued. Mixing a prepared variant with an
	// unprepared one and calling the difference "the ORM" is the specific
	// strawman this guard makes structurally impossible.
	modes := map[string]bool{}
	for _, s := range samples {
		modes[s.StmtMode] = true
	}
	if len(modes) > 1 {
		m.Warnings = append(m.Warnings, fmt.Sprintf(
			"samples mix %d statement modes (%v); no cross-variant comparison in this "+
				"report is valid and every delta table is suppressed", len(modes), sortedKeys(modes)))
	}

	for _, su := range m.Suites {
		if cells, ok := m.Cells["nop"][su]; ok {
			m.InstrumentFloorNS[su] = meanOfMeans(cells)
		}
		aa, base := m.Cells["aa-twin"][su], m.Cells["pgx-raw"][su]
		if len(aa) > 0 && len(base) > 0 {
			m.NoiseFloorNS[su] = math.Abs(meanOfMeans(aa) - meanOfMeans(base))
		}
	}

	if len(modes) <= 1 {
		m.Subtractions = buildSubtractions(m)
	}
	m.Warnings = append(m.Warnings, checkKeptUp(samples)...)
	m.Warnings = append(m.Warnings, checkErrors(samples)...)
	return m
}

func buildSubtractions(m *Model) []SubtractionResult {
	var out []SubtractionResult
	for _, su := range m.Suites {
		for _, sub := range variants.Subtractions() {
			a, b := m.Cells[sub.A][su], m.Cells[sub.B][su]
			if len(a) == 0 || len(b) == 0 {
				continue
			}
			// Paired on per-repetition MEANS, not percentiles. Percentiles are not
			// additive, so a chain of percentile differences does not sum to
			// anything, and calling one "the cost of a layer" is unjustified.
			am, bm := perRepMeans(a), perRepMeans(b)
			n := min(len(am), len(bm))
			d, ok := stats.Paired(am[:n], bm[:n])
			if !ok {
				continue
			}
			d.A, d.B = sub.A, sub.B
			d.NoiseFloorNS = m.NoiseFloorNS[su]
			d.BelowNoiseFloor = d.NoiseFloorNS > 0 && math.Abs(d.MeanDeltaNS) <= d.NoiseFloorNS
			d.Interleaved = len(m.Env.VariantOrder) > 0

			r := SubtractionResult{
				Suite: su, A: sub.A, B: sub.B, Isolates: sub.Isolates, Delta: d,
				SQLIdentical: a[0].SQLIdentical,
			}
			// A delta between two variants that ran identical SQL cannot be a
			// query-building cost, whatever the lattice says.
			if r.SQLIdentical && sub.Isolates == "query building and association strategy" {
				r.Note = "both sides ran identical SQL for this suite; not attributable to query building"
			}
			if d.N < 3 {
				r.Note = appendNote(r.Note, fmt.Sprintf("only %d paired repetitions; the interval is wide", d.N))
			}
			out = append(out, r)
		}
	}
	return out
}

// perRepMeans returns one mean per repetition, in repetition order.
func perRepMeans(cells []results.Sample) []float64 {
	byRep := map[int]results.Sample{}
	for _, c := range cells {
		byRep[c.Rep] = c
	}
	reps := make([]int, 0, len(byRep))
	for r := range byRep {
		reps = append(reps, r)
	}
	sort.Ints(reps)
	out := make([]float64, 0, len(reps))
	for _, r := range reps {
		out = append(out, float64(byRep[r].Summary.MeanNS))
	}
	return out
}

func meanOfMeans(cells []results.Sample) float64 {
	if len(cells) == 0 {
		return 0
	}
	var sum float64
	for _, c := range cells {
		sum += float64(c.Summary.MeanNS)
	}
	return sum / float64(len(cells))
}

// checkKeptUp surfaces every window where the generator fell behind. A latency
// percentile from such a window is not meaningful, and burying that in a footnote
// is how a collapsed run gets published as a fast one.
func checkKeptUp(samples []results.Sample) []string {
	bad := map[string]int{}
	for _, s := range samples {
		if !s.KeptUp {
			bad[s.Label+"/"+s.Suite]++
		}
	}
	if len(bad) == 0 {
		return nil
	}
	var out []string
	for _, k := range sortedKeys(bad) {
		out = append(out, fmt.Sprintf(
			"kept_up=false in %d window(s) of %s — the generator could not sustain the "+
				"offered rate, so no percentile from these windows is quoted", bad[k], k))
	}
	return out
}

func checkErrors(samples []results.Sample) []string {
	var out []string
	for _, s := range samples {
		if s.Errors == 0 {
			continue
		}
		frac := float64(s.Errors) / float64(max(1, s.Errors+s.Completed))
		if frac > 0.001 {
			out = append(out, fmt.Sprintf("%s/%s rep%d: %d errors (%.1f%% of operations)",
				s.Label, s.Suite, s.Rep, s.Errors, frac*100))
		}
	}
	if len(out) > 8 {
		rest := len(out) - 8
		out = out[:8]
		out = append(out, fmt.Sprintf("... and %d more error-bearing windows; see the sample files", rest))
	}
	return out
}

func appendNote(existing, add string) string {
	if existing == "" {
		return add
	}
	return existing + "; " + add
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
