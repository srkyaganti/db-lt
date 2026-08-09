package domain

import "strconv"

// Money is an amount in a currency's minor units — cents for USD, yen for JPY.
//
// This is the single most consequential type decision in the repository, and the
// reasoning is in docs/DATATYPES.md. The short version: PostgreSQL NUMERIC forces
// pgx into a heap-allocating pgtype.Numeric and forces the database/sql variants
// into []byte parsing or a third-party decimal package. There is no representation
// of NUMERIC that costs the same on both sides, so any harness reconciling them
// taxes exactly one side — which is what inverted the headline of the private
// harness this repo replaces.
//
// BIGINT arrives as eight big-endian bytes in binary on every variant and lands in
// a plain int64 on every variant. The conversion cost is not equalised; it is zero
// everywhere.
//
// Money is a *defined type*, not the scan target. Every variant scans into a plain
// int64 and converts with a free Money(v) cast when building the domain struct. A
// named int64 is not *int64 to pgx's type switch, so scanning directly into Money
// would drop the pgx variants onto the reflect path and hand them a handicap the
// other five do not pay.
type Money int64

// Format renders an amount using the currency's exponent, which lives on the
// currency and never on the row. This is display only — it must never appear
// inside a timed operation, which is exactly why the exponent is not carried
// per-row: a per-row scale would put a pow10 inside the measured window.
//
// JPY has exponent 0, which is why it is in the seed set: a hardcoded divide by
// 100 fails a test here rather than shipping.
func (m Money) Format(c Currency) string {
	exp := int(c.Exponent())
	neg := m < 0
	v := int64(m)
	if neg {
		v = -v
	}
	digits := strconv.FormatInt(v, 10)

	var out []byte
	if neg {
		out = append(out, '-')
	}
	if exp == 0 {
		return string(append(out, digits...))
	}
	for len(digits) <= exp {
		digits = "0" + digits
	}
	cut := len(digits) - exp
	out = append(out, digits[:cut]...)
	out = append(out, '.')
	out = append(out, digits[cut:]...)
	return string(out)
}

func (m Money) String() string { return strconv.FormatInt(int64(m), 10) }
