# Retention

`results/` and `profiles/` are **committed, never gitignored**. The dataset is the
asset: a reader must be able to recompute every published statistic and disagree
with it, and that is impossible if only the summary ships.

## What is stored per window

| Field | Meaning |
|---|---|
| `summary` | percentiles and mean, **always computed from every sample** |
| `latency_full_count` | how many samples the summary came from |
| `latency_ns` | the committed array |
| `latency_stride` | 1 if that is every sample; *n* if every *n*th was kept |

For every open-loop suite, `latency_stride` is 1 — the largest such window is
40,000 samples. It is above 1 only in closed-loop saturation windows, where the
`nop` control alone produced **5.1 million samples in five seconds**, 9.2 MB
gzipped for a control that exists to measure timer overhead.

## Why this is not the anti-pattern

The methodology forbids downsampling raw arrays, and it is right to. The defect it
names is *computing a percentile from a reduced sample* — a p99 from a thinned
array is an artefact of what survived the thinning.

That is not what happens here. `Summary` is computed from the complete set before
anything is dropped. The stored array is a faithful reproduction for someone
recomputing, and both fields are on every file so the reduction is checkable
rather than implicit. A reader who recomputes p99 from a strided array and gets
a slightly different figure can see immediately why.

The stride is **systematic, not random**. A fixed stride preserves the
arrival-order shape — a warm-up artefact or a mid-window stall stays visible — and
a random subsample destroys exactly that.

## Pruning

Old runs are pruned **deliberately, in a commit** whose message says what was
removed and what superseded it:

```
chore(results): prune <run-id> — superseded by <run-id>
```

Never a silent rewrite, and never `git filter-repo`. If the dataset outgrows what
is comfortable in a clone, it moves to a `db-lt-data` submodule — which is a
visible change with a commit behind it, not a quiet disappearance.
