# The mixed API suite

Every other suite in this repository isolates one database operation. That is the
right shape for attributing a cost to a layer and the wrong shape for answering
*"what happens to my service under load"*. This suite answers the second question.

## What one operation is

A whole request, timed end to end:

```
JSON decode of the request body
  -> database work  (90% a nested read, 10% a checkout write)
JSON encode of the response
```

The JSON envelope is **identical for every variant**, so it does not bias the
comparison. It dilutes it — and the dilution factor is the point. "The ORM costs
339 µs on this query" and "the ORM costs 339 µs out of a 4 ms request" are
different sentences, and only the second one helps someone choose a library.

Request bodies are pre-generated outside the timed window, from a pool of 64, and
only *decoded* inside it. A real handler receives bytes from the network already
serialised; marshalling them per operation would charge every variant for work no
server does.

Standard `encoding/json` on purpose. A faster encoder would understate the
envelope and overstate the driver's share — the direction that flatters this
benchmark.

## Worker count is not concurrency

This is the part that is easy to get wrong, and getting it wrong makes the whole
suite look broken.

In an **open loop** the workers are a *ceiling*. Actual concurrency is Little's
Law: throughput × latency. At an offered rate of 1,500 ops/s with a 270 µs service
time, **0.4 operations are in flight** — so 100 workers and 500 workers produce
identical numbers, and the axis appears to do nothing. It is doing nothing;
neither value is the binding constraint.

In a **closed loop** (`MIX_RATE=0`) every worker takes the next request the instant
it finishes the last, so in-flight equals the worker count by construction. That is
what "500 threads running in parallel" actually means, and it is the mode to use
for a saturation question.

Both modes are supported and every sample records `in_flight_mean` and
`closed_loop`. The report prints the in-flight column next to the worker count so a
reader checks the measured concurrency rather than the requested one. The two modes
are never plotted together: one is *latency at a chosen rate*, the other is
*throughput N clients can extract*, and they are not comparable.

## Running it

```console
$ make bench-mixed                                   # 100 and 500, closed loop
$ make bench-mixed MIX_WORKERS=50,100,250,500,1000
$ make bench-mixed MIX_READ_PCT=70                   # write-heavier
$ make bench-mixed MIX_RATE=5000                     # open loop at a fixed rate
```

`MIX_WORKERS` values below twice the pool size are refused, for the same reason the
pool spec refuses them: with fewer than two requests per connection, acquire never
blocks and pool queueing — the thing this suite exists to expose — cannot occur.

## Why the answer differs from the isolating suites

Under saturation, **round-trip count multiplies connection occupancy**. A variant
that issues four statements per request holds a connection roughly four times as
long as one issuing a single statement. With sixteen connections, that is a direct
divisor on throughput.

So a difference worth 339 µs on an idle system — visible but not dramatic — becomes
a multiple on sustained throughput once the pool is the bottleneck. The isolating
suites cannot show this, because nothing is contended in them.

That is the case for having both. The isolating suites tell you *where* a cost
lives; this one tells you *what it does to you*.

## Limitations specific to this suite

- The write share dirties pages the reads then touch, which is realistic but means
  read latency here is not comparable to `R6` in the isolating run.
- Cleanup deletes every row a window inserted, and at ~21k ops/s with 10% writes
  that is ~17k orders per window. The deletion happens outside the measured window,
  but it dominates wall-clock time for the run.
- One read shape and one write shape. A real service has dozens, with a long tail
  of rare expensive ones that this does not model.
- No think time between requests. Closed loop with zero think time is the harshest
  possible load pattern and is not what a browser-driven service looks like.
