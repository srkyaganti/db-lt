# The ladder

Three branches, each one change from the last. They exist for a reason the variant
directories cannot serve: `git diff ladder/v0..ladder/v1` **is** the fix, and a diff
is a better argument than a paragraph.

| Branch | Change | What it answers |
|---|---|---|
| `ladder/v0` | library defaults on both sides | What almost every published sqlc-versus-GORM comparison actually measures |
| `ladder/v1` | both pools pinned, all six knobs, plus the `database/sql` prefill barrier | How much of that gap was never about the libraries |
| `ladder/v2` | GORM's own statement cache on top of pgx's | What the second cache layer is worth, stated rather than left as an asymmetry |

Everything not named above is byte-identical across the three: same schema, same
seeded data, same statements, same harness, same session parameters. `v0 → v1` touches
two files.

## Why a branch chain and not more directories

The measurement standard is explicit that swappable implementations belong in
directories on `main` — one report can then compare them, a harness fix applies once,
and someone who clones gets all of them. That is why the five variants are
directories.

A **cumulative** change is different. Each rung here is a mutation of the previous
one rather than an alternative to it, and the thing worth publishing is the
transition, not the endpoint. A directory pair cannot show that; a diff can.

The harness lives on `main` and is merged forward into each rung, so a fix to the
runner never has to be cherry-picked three times.

## How they are run

The rungs are **not** run as separate sessions. Session drift — thermal, cache,
background load — would land entirely in the rung-to-rung delta, which is precisely
the quantity being reported.

Instead each rung is built as its own binary and the binaries are interleaved within a
repetition, exactly as the variants are. The permutation is seeded and recorded in
`env.json`.

## Tier L only

The ladder is about driver-level tuning, and the cloud tier's network floor hides it
by construction — if the whole variant spread sits inside the network floor, so does
every rung of the ladder. Running it on Tier C would double the cost of the ladder and
produce three indistinguishable numbers.

Stated here rather than discovered later, and it is one of the open decisions recorded
in the plan this repository was built from.

## Status

The branches exist and each builds, vets and passes the correctness gate. **No ladder
run has been executed yet** — the numbers in `results/` are all from `main`. The
waterfall chart the post wants comes from a run that interleaves the three rungs, and
that run has not happened.
