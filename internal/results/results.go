// Package results is the on-disk schema.
//
// Rule 4 of the measurement standard: the raw sample array is the artifact.
// Percentiles are a convenience. Anyone must be able to recompute the statistics
// and disagree with them, which is impossible if only the summary is published —
// and the blog has already told readers the arrays exist, so shipping only
// aggregates would make a published claim untrue.
package results

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/srkyaganti/db-lt/internal/stats"
)

// SchemaVersion is on every file so the format can change without invalidating
// old runs, and so a reader knows which fields to expect.
const SchemaVersion = 2

// MaxStoredSamples bounds the committed array per window.
//
// Chosen so every open-loop suite stores every sample — the largest is 40,000 —
// while a closed-loop saturation window, which can produce five million, is
// reduced. 200,000 samples is far more than any percentile in this repository
// needs (p99.9 wants 20,000) and keeps a window under about 400 KB gzipped.
const MaxStoredSamples = 200_000

// Sample is one (variant, suite, repetition) window.
type Sample struct {
	SchemaVersion int `json:"schema_version"`

	RunID   string `json:"run_id"`
	Tier    string `json:"tier"`
	Variant string `json:"variant"`
	Suite   string `json:"suite"`
	Rep     int    `json:"rep"`

	// Label is usually the variant name, but differs for the A/A twin: the same
	// implementation runs under two labels so the difference between them is the
	// instrument's own noise.
	Label string `json:"label"`

	// StmtMode is required. The report refuses to render a chart mixing values of
	// it, which makes it structurally impossible to compare a prepared variant
	// against an unprepared one and call the difference "the ORM".
	StmtMode string `json:"stmt_mode"`

	Workers           int     `json:"workers"`
	OfferedRatePerSec float64 `json:"offered_rate_per_sec"`
	Seed              uint64  `json:"seed"`

	// KeptUp false means the generator could not sustain the offered rate. A
	// latency percentile from such a window must never be quoted without saying
	// so; the report enforces it.
	KeptUp bool `json:"kept_up"`
	// InFlightMean is Little's Law applied to the window: throughput x mean
	// latency. Reported because worker count is a ceiling on concurrency in an
	// open loop, not concurrency itself.
	InFlightMean float64 `json:"in_flight_mean"`
	// ClosedLoop distinguishes "latency at a fixed offered rate" from "throughput
	// N concurrent clients can extract". The two are not comparable and the report
	// keeps them apart.
	ClosedLoop   bool  `json:"closed_loop"`
	MaxBacklogNS int64 `json:"max_backlog_ns"`
	Attempted    int   `json:"attempted"`

	Completed    int            `json:"completed"`
	Errors       int            `json:"errors"`
	ErrorsByKind map[string]int `json:"errors_by_kind,omitempty"`

	DurationSec   float64 `json:"duration_sec"`
	ThroughputOps float64 `json:"throughput_ops_per_sec"`

	Summary stats.Summary `json:"summary"`

	// LatencyNS is the sample array, in arrival order. This is the artifact.
	//
	// For windows up to MaxStoredSamples it is EVERY sample. Above that — which
	// only happens in closed-loop saturation windows, where the nop control alone
	// produced 5.1 million samples in five seconds — it is a systematic stride
	// sample, and LatencyStride says so.
	//
	// The distinction that matters: `Summary` is ALWAYS computed from the complete
	// set before any reduction. A stride sample is a faithful reproduction for
	// anyone recomputing, not a shortcut used to produce the published numbers.
	// Downsampling before computing percentiles would be the defect the standard
	// forbids; this is not that, and the two fields make it checkable.
	LatencyNS []int64 `json:"latency_ns"`
	// LatencyStride is 1 when every sample is stored. n > 1 means every nth
	// sample was kept.
	LatencyStride int `json:"latency_stride"`
	// LatencyFullCount is how many samples the summary was computed from.
	LatencyFullCount int `json:"latency_full_count"`

	// SQLIdentical is carried per sample so the report never has to guess whether
	// a delta is attributable to query building.
	SQLIdentical bool `json:"sql_identical"`
	Mutating     bool `json:"mutating"`

	// Publishable is false for any run at a reduced scale. A smoke run cannot
	// support a p99, and a file that does not say so is how a 42-millisecond
	// sample ends up in a blog post.
	Publishable bool `json:"publishable"`
}

// Env is the run fingerprint. A run without one is not publishable.
type Env struct {
	SchemaVersion int    `json:"schema_version"`
	RunID         string `json:"run_id"`
	Tier          string `json:"tier"`

	GitCommit string `json:"git_commit"`
	GitTag    string `json:"git_tag,omitempty"`
	GitDirty  bool   `json:"git_dirty"`

	GoVersion  string `json:"go_version"`
	GOMAXPROCS int    `json:"gomaxprocs"`
	GOGC       string `json:"gogc,omitempty"`
	GOMEMLIMIT string `json:"gomemlimit,omitempty"`
	GOOS       string `json:"goos"`
	GOARCH     string `json:"goarch"`
	NumCPU     int    `json:"num_cpu"`

	PostgresVersion string `json:"postgres_version"`
	PostgresImage   string `json:"postgres_image,omitempty"`
	InstanceType    string `json:"instance_type,omitempty"`

	Pool     map[string]any    `json:"pool"`
	Seed     uint64            `json:"seed"`
	Scale    float64           `json:"scale"`
	RowCount int               `json:"row_count"`
	Libs     map[string]string `json:"library_versions"`

	// VariantOrder is the seeded permutation used in each repetition. Recorded
	// because paired subtraction across repetitions is only valid if variants
	// were interleaved — if all repetitions of A ran before all of B, session
	// drift lands entirely in the delta.
	VariantOrder [][]string `json:"variant_order"`

	WallClockStart time.Time `json:"wall_clock_start"`
	WallClockEnd   time.Time `json:"wall_clock_end"`

	// Publishable is false unless scale is 1 and the tree is clean.
	Publishable           bool     `json:"publishable"`
	NotPublishableBecause []string `json:"not_publishable_because,omitempty"`
}

// NewEnv captures what can be known from the process itself.
func NewEnv(runID, tier string) *Env {
	return &Env{
		SchemaVersion:  SchemaVersion,
		RunID:          runID,
		Tier:           tier,
		GoVersion:      runtime.Version(),
		GOMAXPROCS:     runtime.GOMAXPROCS(0),
		GOGC:           os.Getenv("GOGC"),
		GOMEMLIMIT:     os.Getenv("GOMEMLIMIT"),
		GOOS:           runtime.GOOS,
		GOARCH:         runtime.GOARCH,
		NumCPU:         runtime.NumCPU(),
		Libs:           map[string]string{},
		WallClockStart: time.Now().UTC(),
	}
}

// Dir is one run's directory.
type Dir struct{ Path string }

func Open(root, runID string) (*Dir, error) {
	p := filepath.Join(root, runID)
	if err := os.MkdirAll(filepath.Join(p, "samples"), 0o755); err != nil {
		return nil, err
	}
	return &Dir{Path: p}, nil
}

// WriteSample always writes, even for a window that produced only errors.
//
// The previous harness printed the error and `continue`d without writing
// anything, so an entire variant vanished from the dataset and looked untested.
// A file recording 412 errors is data.
func (d *Dir) WriteSample(s Sample) error {
	s.SchemaVersion = SchemaVersion
	s.LatencyFullCount = len(s.LatencyNS)
	s.LatencyStride = 1
	if len(s.LatencyNS) > MaxStoredSamples {
		// Systematic, not random: a fixed stride preserves the arrival-order shape
		// a reader looks at to spot a warm-up artefact or a mid-window stall, which
		// a random subsample destroys.
		stride := (len(s.LatencyNS) + MaxStoredSamples - 1) / MaxStoredSamples
		reduced := make([]int64, 0, len(s.LatencyNS)/stride+1)
		for i := 0; i < len(s.LatencyNS); i += stride {
			reduced = append(reduced, s.LatencyNS[i])
		}
		s.LatencyNS = reduced
		s.LatencyStride = stride
	}
	// Gzipped on write, so what a fresh run produces is byte-for-byte the form
	// that ships. About 4 MB per 560-window run instead of 14 MB, and gzip rather
	// than downsampling — downsampled data cannot reproduce the published
	// percentiles, which is the only reason to commit the arrays at all.
	name := fmt.Sprintf("%s-%s-rep%02d.json.gz", s.Label, s.Suite, s.Rep)
	return writeJSONGz(filepath.Join(d.Path, "samples", name), s)
}

func (d *Dir) WriteEnv(e *Env) error {
	e.WallClockEnd = time.Now().UTC()
	return writeJSON(filepath.Join(d.Path, "env.json"), e)
}

// LoadAll reads every sample in a run directory, sorted for deterministic report
// output.
func LoadAll(dir string) ([]Sample, error) {
	entries, err := os.ReadDir(filepath.Join(dir, "samples"))
	if err != nil {
		return nil, err
	}
	var out []Sample
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !(strings.HasSuffix(name, ".json") || strings.HasSuffix(name, ".json.gz")) {
			continue
		}
		b, err := readMaybeGzip(filepath.Join(dir, "samples", name))
		if err != nil {
			return nil, err
		}
		var s Sample
		if err := json.Unmarshal(b, &s); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Suite != out[j].Suite {
			return out[i].Suite < out[j].Suite
		}
		if out[i].Label != out[j].Label {
			return out[i].Label < out[j].Label
		}
		return out[i].Rep < out[j].Rep
	})
	return out, nil
}

func LoadEnv(dir string) (*Env, error) {
	b, err := os.ReadFile(filepath.Join(dir, "env.json"))
	if err != nil {
		return nil, err
	}
	var e Env
	if err := json.Unmarshal(b, &e); err != nil {
		return nil, err
	}
	return &e, nil
}

// readMaybeGzip transparently handles both forms.
//
// Raw sample arrays are gzipped before committing — 14 MB becomes about 2 MB —
// and they are gzipped rather than downsampled. Downsampling would make the
// committed data unable to reproduce the published percentiles, which is the one
// thing the arrays exist for.
func readMaybeGzip(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if !strings.HasSuffix(path, ".gz") {
		return io.ReadAll(f)
	}
	zr, err := gzip.NewReader(f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	defer zr.Close()
	return io.ReadAll(zr)
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

func writeJSONGz(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	zw, err := gzip.NewWriterLevel(f, gzip.BestCompression)
	if err != nil {
		return err
	}
	if _, err := zw.Write(append(b, '\n')); err != nil {
		return err
	}
	return zw.Close()
}
