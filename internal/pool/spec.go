// Package pool holds the one connection-pool configuration every variant uses,
// and the assertion that proves they actually got it.
//
// This is the repository's central claim made mechanical. Most published
// comparisons of Go database libraries open one side with pgxpool.New and the
// other with a bare gorm.Open, which inherits database/sql's defaults —
// MaxIdleConns=2. Under concurrency the ORM side then reopens connections
// continuously while the other runs warm. The measured difference is real and it
// is a difference between two pool configurations, not two libraries.
//
// If db-lt left anything asymmetric here, the argument would be self-refuting.
package pool

import (
	"database/sql"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Spec is the complete pool configuration. Every knob is named, because pinning
// two of them is not pinning: left at defaults, pgxpool recycles connections after
// an hour and health-checks every minute while database/sql expires nothing, so
// over a long session the pgx-native variants pay a connection setup inside a
// measured window that the stdlib variants never pay. That is the same defect this
// repo exists to expose, wearing a different hat.
type Spec struct {
	MaxConns int32
	MinConns int32

	MaxConnLifetime       time.Duration
	MaxConnIdleTime       time.Duration
	MaxConnLifetimeJitter time.Duration
	HealthCheckPeriod     time.Duration

	ExecMode                 pgx.QueryExecMode
	StatementCacheCapacity   int
	DescriptionCacheCapacity int

	// GormPrepareStmt is GORM's own statement cache, distinct from pgx's. It is a
	// published axis rather than a hidden default: "sqlc prepares and GORM does
	// not" is factually wrong — GORM here runs on pgx and already has pgx's
	// statement cache — and presenting it otherwise would be a strawman.
	GormPrepareStmt bool

	// LoadWorkers is deliberately larger than MaxConns. With workers == MaxConns
	// each worker holds at most one connection, acquire can never block once the
	// pool is warm, and pool contention becomes structurally impossible — which
	// would make the thesis unmeasurable. Four times the pool makes queueing
	// observable while keeping goroutine scheduling well under the service time.
	LoadWorkers int
}

// Pinned is the configuration used by every variant in every published run.
func Pinned() Spec {
	return Spec{
		MaxConns: 16,
		MinConns: 16,

		// Not zero. pgxpool substitutes one hour for a zero lifetime and thirty
		// minutes for a zero idle time, so "unset" silently means "recycle", and
		// a recycled connection means a TLS handshake inside a measured window.
		MaxConnLifetime: 24 * time.Hour,
		MaxConnIdleTime: 24 * time.Hour,

		// Jitter exists to desynchronise recycling across a fleet. Here it would
		// desynchronise the two pools from each other, which is the opposite of
		// what is wanted.
		MaxConnLifetimeJitter: 0,

		// Left at the default minute, deliberately. With lifetime and idle both at
		// 24h the health check destroys nothing, and it is the only mechanism that
		// replenishes MinConns after a transient loss. Setting it to 24h would buy
		// nothing and silently disable that.
		HealthCheckPeriod: time.Minute,

		ExecMode:                 pgx.QueryExecModeCacheStatement,
		StatementCacheCapacity:   512,
		DescriptionCacheCapacity: 512,

		GormPrepareStmt: false,

		LoadWorkers: 64,
	}
}

// ApplyStdlib maps the spec onto a *sql.DB.
//
// database/sql has no MinConns analogue: SetMaxIdleConns caps how many idle
// connections are *kept*, it does not create any. Nothing in database/sql will
// open sixteen connections before the first sixteen concurrent queries demand
// them, which is why Prefill below is load-bearing for the five stdlib variants
// and not merely tidy.
func ApplyStdlib(db *sql.DB, s Spec) {
	db.SetMaxOpenConns(int(s.MaxConns))
	db.SetMaxIdleConns(int(s.MaxConns))
	db.SetConnMaxLifetime(s.MaxConnLifetime)
	db.SetConnMaxIdleTime(s.MaxConnIdleTime)
}

// Describe renders the spec for env.json and for the report. Every published
// chart carries the pool configuration it was produced under, so a reader never
// has to ask whether the pools were pinned.
func (s Spec) Describe() map[string]any {
	return map[string]any{
		"max_conns":                  s.MaxConns,
		"min_conns":                  s.MinConns,
		"max_conn_lifetime":          s.MaxConnLifetime.String(),
		"max_conn_idle_time":         s.MaxConnIdleTime.String(),
		"max_conn_lifetime_jitter":   s.MaxConnLifetimeJitter.String(),
		"health_check_period":        s.HealthCheckPeriod.String(),
		"exec_mode":                  execModeName(s.ExecMode),
		"statement_cache_capacity":   s.StatementCacheCapacity,
		"description_cache_capacity": s.DescriptionCacheCapacity,
		"gorm_prepare_stmt":          s.GormPrepareStmt,
		"load_workers":               s.LoadWorkers,
	}
}

// StmtMode is a required field on every sample file. The report refuses to render
// a chart mixing values of it, which makes the strawman structurally
// unrepresentable: you cannot accidentally compare a prepared variant against an
// unprepared one and call the difference "the ORM".
func (s Spec) StmtMode() string {
	m := execModeName(s.ExecMode)
	if s.GormPrepareStmt {
		return m + "+gorm_prepare"
	}
	return m
}

func execModeName(m pgx.QueryExecMode) string {
	switch m {
	case pgx.QueryExecModeCacheStatement:
		return "cache_statement"
	case pgx.QueryExecModeCacheDescribe:
		return "cache_describe"
	case pgx.QueryExecModeDescribeExec:
		return "describe_exec"
	case pgx.QueryExecModeExec:
		return "exec"
	case pgx.QueryExecModeSimpleProtocol:
		return "simple"
	default:
		return fmt.Sprintf("mode(%d)", int(m))
	}
}

// Validate rejects a spec that would make the benchmark meaningless rather than
// merely slow.
func (s Spec) Validate() error {
	if s.MaxConns < 1 {
		return fmt.Errorf("max_conns must be >= 1")
	}
	if s.MinConns != s.MaxConns {
		return fmt.Errorf("min_conns (%d) must equal max_conns (%d): a pool that is "+
			"allowed to shrink puts connection setup inside a measured window",
			s.MinConns, s.MaxConns)
	}
	if s.LoadWorkers < 2*int(s.MaxConns) {
		return fmt.Errorf("load_workers (%d) must be at least 2x max_conns (%d): with "+
			"one worker per connection, acquire never blocks and pool contention — the "+
			"thing this benchmark exists to measure — cannot occur",
			s.LoadWorkers, s.MaxConns)
	}
	if s.MaxConnLifetime == 0 || s.MaxConnIdleTime == 0 {
		return fmt.Errorf("zero lifetime/idle time is not 'unlimited': pgxpool substitutes " +
			"1h and 30m respectively, so the pgx variants would recycle connections " +
			"mid-run while the database/sql variants would not")
	}
	return nil
}

// ApplyPgx maps the spec onto a pgxpool config. Kept here rather than in each
// variant so the two pgx-native variants cannot drift apart from each other, and
// so there is exactly one place a reviewer has to check.
func ApplyPgx(cfg *pgxpool.Config, s Spec) error {
	if err := s.Validate(); err != nil {
		return err
	}
	cfg.MaxConns = s.MaxConns
	cfg.MinConns = s.MinConns
	cfg.MaxConnLifetime = s.MaxConnLifetime
	cfg.MaxConnIdleTime = s.MaxConnIdleTime
	cfg.MaxConnLifetimeJitter = s.MaxConnLifetimeJitter
	cfg.HealthCheckPeriod = s.HealthCheckPeriod
	cfg.ConnConfig.DefaultQueryExecMode = s.ExecMode
	cfg.ConnConfig.StatementCacheCapacity = s.StatementCacheCapacity
	cfg.ConnConfig.DescriptionCacheCapacity = s.DescriptionCacheCapacity

	// Session parameters pinned identically for every variant. Left to each
	// driver's defaults, gorm.io/driver/postgres and bare pgxpool do not send the
	// same startup packet, and the benchmark measures those defaults rather than
	// the libraries.
	if cfg.ConnConfig.RuntimeParams == nil {
		cfg.ConnConfig.RuntimeParams = map[string]string{}
	}
	for k, v := range SessionParams() {
		cfg.ConnConfig.RuntimeParams[k] = v
	}
	return nil
}

// SessionParams is the startup packet every variant sends.
func SessionParams() map[string]string {
	return map[string]string{
		"timezone":           "UTC",
		"DateStyle":          "ISO, MDY",
		"IntervalStyle":      "iso_8601",
		"extra_float_digits": "3",
		"client_encoding":    "UTF8",
	}
}
