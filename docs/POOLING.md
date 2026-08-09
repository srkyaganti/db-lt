# Pooling

## Why this document exists

The repository's central claim is that most published sqlc-versus-GORM numbers are
measuring connection-pool defaults rather than libraries. That claim is only worth
making if db-lt itself leaves nothing asymmetric on this axis — otherwise the argument
refutes itself, and the specific asymmetry an expert will look for is right here.

## The defaults that cause the problem

| | opens connections eagerly? | idle cap | recycles after |
|---|---|---|---|
| `pgxpool.New` | yes, to `MinConns` | `MaxConns` | 1 hour (from a *zero* `MaxConnLifetime`) |
| `sql.Open` | **no** | **2** | never |

A benchmark that opens one side with `pgxpool.New` and the other with a bare
`gorm.Open` is comparing a warm pool of *N* against a pool that keeps two idle
connections and reopens the rest continuously under concurrency. The measured
difference is real. It is not a difference between libraries.

## What db-lt pins

All six knobs, not two. `internal/pool/spec.go` is the only place any of them appear.

| Knob | Value | Why not the default |
|---|---|---|
| `MaxConns` / `MinConns` | 16 / 16 | Equal, so the pool cannot shrink and put connection setup inside a measured window |
| `MaxConnLifetime` | 24 h | **Not zero.** pgxpool substitutes one hour for a zero value, so "unset" silently means "recycle", and a recycled connection means a handshake mid-window |
| `MaxConnIdleTime` | 24 h | Same trap; pgxpool substitutes 30 minutes |
| `MaxConnLifetimeJitter` | 0 | Jitter desynchronises recycling across a fleet. Here it would desynchronise the two pools from each other |
| `HealthCheckPeriod` | 1 minute | Left at the default **deliberately**. With lifetime and idle at 24 h the health check destroys nothing, and it is the only mechanism that replenishes `MinConns` after a transient loss. Setting it to 24 h would buy nothing and silently disable that |
| `QueryExecMode` | `cache_statement` | Identical on every variant, and recorded as `stmt_mode` on every sample file |

Session parameters are pinned too — `timezone`, `DateStyle`, `IntervalStyle`,
`extra_float_digits`, `client_encoding`. Left alone, `gorm.io/driver/postgres` and
bare `pgxpool` do not send the same startup packet, and the benchmark measures each
driver's defaults instead of the driver.

## `MinConns` has no `database/sql` analogue

This is the part that is easy to get wrong while believing it is handled.

`SetMaxIdleConns(16)` caps how many idle connections are **kept**. It does not create
any. Nothing in `database/sql` opens sixteen connections before sixteen concurrent
queries demand them — and issuing sixteen sequential queries will not do it either,
because the pool hands back the same cached connection each time.

So `pgxstdlib.Prefill` acquires all *N* connections **simultaneously**, holding each
open until the last is established, and pings each one. Without it, the first *N*
operations of the timed window each pay a connection setup, which appears as a maximum
sample orders of magnitude above the minimum and is indistinguishable from a
tail-latency finding.

## Workers are not pool size

`LoadWorkers` is `4 × MaxConns`, and the spec's `Validate()` refuses anything below
`2 ×`.

With one worker per connection, each worker holds at most one connection, `Acquire`
can never block once the pool is warm, and **pool contention becomes structurally
impossible** — which would make the repository's own thesis unmeasurable. Four times
the pool makes queueing observable while keeping goroutine-layer scheduling well below
the service time being measured.

## What is not pinned, and why

**GORM's `PrepareStmt` is `false`**, matching GORM's own default, and it is recorded
as part of `stmt_mode` rather than hidden. It is a published axis for the ladder, not
a silent choice — because "sqlc prepares and GORM does not" is a plausible-sounding
framing that happens to be false here: GORM runs on pgx and already has pgx's
statement cache.

**`SkipDefaultTransaction` is `false`**, again GORM's default: every write runs inside
a transaction. Turning it off would make GORM look faster than a GORM user's code
actually is. The other variants open an explicit transaction in the write path to
match, so the comparison is like for like.
