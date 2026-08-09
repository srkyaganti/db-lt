# Pre-registration

**Status: not yet committed. This file is a placeholder and `make bench` refuses to
run until it is filled in.**

The author of this repository has a public, two-month-old blog post that
pre-announced four specific claims about sqlc+pgx versus GORM. That is a motive to
find those claims true, and motive is a methodological problem, not a character one.

So: before the first cloud run, this file will record — and be committed, and
therefore be diffable against the eventual result:

1. The predicted sign and rough magnitude of **every** pairwise subtraction in
   `docs/DECOMPOSITION.md`, per tier.
2. The suite table verbatim, so no suite can be added or dropped after seeing data.
   Budget is absorbed by reducing rate points and repetitions, never by dropping a
   suite — dropping the suites where the ORM does well produces an honest-looking
   biased result set.
3. The exact statement counts expected per (variant, suite), which is the control
   for the specific claim below.
4. What result would make me abandon the decomposition framing entirely.

## The claim most at risk, stated now

The published post promised: *"GORM's `Preload` generates N+1 queries, not as a
rumour but as something you can see in the data."*

**I now expect that to be false as stated.** `Preload` issues a *constant* number of
statements — one per association, batched with `IN (...)` — not one per row. For the
nested read suite that is four statements regardless of item count, not N.

The control is `testdata/golden/stmtcounts.json` plus a `verify:stmtcount` gate, so
the true counts are forced into the repository *before any prose is written*. A
secondary suite, `R6b_PreloadInLoop`, exercises the configuration where N+1 genuinely
does occur, so the difference between "the ORM does this to you" and "you can do this
with the ORM" is measured rather than asserted.

If that is how it lands, the post says so plainly. A retracted prediction with the
data attached is worth more than a confirmed one, and it is the second time this
particular blog will have had to do it.
