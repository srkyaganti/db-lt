package domain

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// The enum design has one failure mode that produces wrong data rather than a
// compile error: the Go constants and the database reference tables drifting
// apart. There are three places the same fact is written — enums.yaml, the
// generated Go, and the generated SQL — and generation is what keeps them equal.
// These tests exist so that forgetting to re-run `go generate` is a red test
// instead of a silently misinterpreted column.
//
// TestEnumsMatchDatabase (in the integration build tag, needs a live server)
// closes the loop against the actual reference tables.

type catalogFile struct {
	SchemaVersion int `json:"schema_version"`
	Enums         []struct {
		Name    string   `json:"name"`
		GoType  string   `json:"go_type"`
		Table   string   `json:"table"`
		Columns []string `json:"columns"`
		Members []struct {
			ID    int16          `json:"id"`
			Code  string         `json:"code"`
			Label string         `json:"label"`
			Extra map[string]int `json:"extra,omitempty"`
		} `json:"members"`
	} `json:"enums"`
}

func loadCatalog(t *testing.T) catalogFile {
	t.Helper()
	p := filepath.Join("..", "..", "testdata", "golden", "enum_catalog.json")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read %s: %v", p, err)
	}
	var c catalogFile
	if err := json.Unmarshal(b, &c); err != nil {
		t.Fatalf("parse %s: %v", p, err)
	}
	return c
}

// TestRegistryMatchesGoldenCatalog compares the compiled-in registry against the
// committed catalogue. They come from the same generator run, so a mismatch means
// exactly one thing: someone edited enums.yaml and committed only part of the
// output.
func TestRegistryMatchesGoldenCatalog(t *testing.T) {
	cat := loadCatalog(t)

	if len(cat.Enums) != len(EnumRegistry) {
		t.Fatalf("enum count: catalogue has %d, compiled registry has %d — run `go generate ./internal/domain`",
			len(cat.Enums), len(EnumRegistry))
	}

	for i, want := range cat.Enums {
		got := EnumRegistry[i]
		if got.Name != want.Name || got.GoType != want.GoType || got.Table != want.Table {
			t.Errorf("enum[%d]: compiled {%s,%s,%s} != catalogue {%s,%s,%s}",
				i, got.Name, got.GoType, got.Table, want.Name, want.GoType, want.Table)
			continue
		}
		if len(got.Members) != len(want.Members) {
			t.Errorf("%s: compiled has %d members, catalogue has %d",
				got.Name, len(got.Members), len(want.Members))
			continue
		}
		for j, wm := range want.Members {
			gm := got.Members[j]
			if gm.ID != wm.ID || gm.Code != wm.Code || gm.Label != wm.Label {
				t.Errorf("%s member %d: compiled {%d,%q,%q} != catalogue {%d,%q,%q}",
					got.Name, j, gm.ID, gm.Code, gm.Label, wm.ID, wm.Code, wm.Label)
			}
			for k, wv := range wm.Extra {
				if gm.Extra[k] != wv {
					t.Errorf("%s member %q extra %q: compiled %d != catalogue %d",
						got.Name, wm.Code, k, gm.Extra[k], wv)
				}
			}
		}
	}
}

// TestZeroIsUnspecified enforces the rule that makes an unassigned struct field
// impossible to mistake for real data. Go's zero value is 0; if 0 were a
// meaningful member, "nobody set this field" and "this is genuinely pending"
// would be the same row.
func TestZeroIsUnspecified(t *testing.T) {
	for _, e := range EnumRegistry {
		if len(e.Members) == 0 {
			t.Errorf("%s: no members", e.Name)
			continue
		}
		if e.Members[0].ID != 0 || e.Members[0].Code != "unspecified" {
			t.Errorf("%s: member 0 is {%d,%q}, want {0,\"unspecified\"}",
				e.Name, e.Members[0].ID, e.Members[0].Code)
		}
	}
}

// TestIDsAreDenseAndAscending guards the assumption that String(), Label() and
// Valid() can index an array instead of consulting a map. If ids were sparse,
// those would silently read the wrong slot rather than fail.
func TestIDsAreDenseAndAscending(t *testing.T) {
	for _, e := range EnumRegistry {
		for i, m := range e.Members {
			if int(m.ID) != i {
				t.Errorf("%s: member %q has id %d at position %d; ids must be dense from 0",
					e.Name, m.Code, m.ID, i)
			}
		}
	}
}

// TestNoDuplicateColumnClaims catches two enums both claiming the same column,
// which would make the sqlc override block ambiguous and let generation silently
// pick one.
func TestNoDuplicateColumnClaims(t *testing.T) {
	owner := map[string]string{}
	for _, e := range EnumRegistry {
		if len(e.Columns) == 0 {
			t.Errorf("%s: claims no columns", e.Name)
		}
		for _, c := range e.Columns {
			if prev, dup := owner[c]; dup {
				t.Errorf("column %s claimed by both %s and %s", c, prev, e.Name)
			}
			owner[c] = e.Name
		}
	}
}

// TestRoundTrip exercises the four conversions every enum has to survive: the
// code string, JSON, database/sql, and pgx's native integer path. The pgx pair
// matters more than it looks — without ScanInt64/Int64Value, pgtype falls back
// to the sql.Scanner adapter, and the two pgx variants would quietly pay an
// indirection the other five do not. That is the kind of asymmetry this whole
// repo exists to avoid, so it is asserted rather than assumed.
func TestRoundTrip(t *testing.T) {
	for _, e := range EnumRegistry {
		for _, m := range e.Members {
			t.Run(e.Name+"/"+m.Code, func(t *testing.T) {
				switch e.GoType {
				case "OrderStatus":
					checkRoundTrip(t, OrderStatus(m.ID), m.Code, m.Label)
				case "PaymentStatus":
					checkRoundTrip(t, PaymentStatus(m.ID), m.Code, m.Label)
				case "PaymentMethod":
					checkRoundTrip(t, PaymentMethod(m.ID), m.Code, m.Label)
				case "ShipmentStatus":
					checkRoundTrip(t, ShipmentStatus(m.ID), m.Code, m.Label)
				case "ProductStatus":
					checkRoundTrip(t, ProductStatus(m.ID), m.Code, m.Label)
				case "CustomerTier":
					checkRoundTrip(t, CustomerTier(m.ID), m.Code, m.Label)
				case "AddressType":
					checkRoundTrip(t, AddressType(m.ID), m.Code, m.Label)
				case "DiscountType":
					checkRoundTrip(t, DiscountType(m.ID), m.Code, m.Label)
				case "InventoryMovementType":
					checkRoundTrip(t, InventoryMovementType(m.ID), m.Code, m.Label)
				case "ReturnStatus":
					checkRoundTrip(t, ReturnStatus(m.ID), m.Code, m.Label)
				case "ReviewModerationStatus":
					checkRoundTrip(t, ReviewModerationStatus(m.ID), m.Code, m.Label)
				case "Currency":
					checkRoundTrip(t, Currency(m.ID), m.Code, m.Label)
				default:
					t.Fatalf("no round-trip case for %s — add one when adding an enum", e.GoType)
				}
			})
		}
	}
}

// TestCurrencyExponents pins the values the money representation depends on.
// Every amount in the schema is BIGINT minor units, and the exponent that turns
// minor units back into a displayable figure lives on the currency row, not on
// the fact row. JPY having exponent 0 is the case that catches a hardcoded
// divide-by-100.
func TestCurrencyExponents(t *testing.T) {
	for _, tc := range []struct {
		cur      Currency
		code     string
		numeric  int16
		exponent int16
	}{
		{CurrencyUSD, "USD", 840, 2},
		{CurrencyEUR, "EUR", 978, 2},
		{CurrencyGBP, "GBP", 826, 2},
		{CurrencyJPY, "JPY", 392, 0},
		{CurrencyINR, "INR", 356, 2},
		{CurrencyCAD, "CAD", 124, 2},
		{CurrencyAUD, "AUD", 36, 2},
	} {
		if got := tc.cur.String(); got != tc.code {
			t.Errorf("%v.String() = %q, want %q", int16(tc.cur), got, tc.code)
		}
		if got := tc.cur.NumericCode(); got != tc.numeric {
			t.Errorf("%s.NumericCode() = %d, want %d", tc.code, got, tc.numeric)
		}
		if got := tc.cur.Exponent(); got != tc.exponent {
			t.Errorf("%s.Exponent() = %d, want %d", tc.code, got, tc.exponent)
		}
	}
}

// TestInvalidValues checks the out-of-range paths. A benchmark that panics while
// formatting a diagnostic is worse than one that prints a strange number, so
// String() degrades and only MarshalJSON refuses.
func TestInvalidValues(t *testing.T) {
	bad := OrderStatus(99)
	if bad.Valid() {
		t.Error("OrderStatus(99).Valid() = true")
	}
	if got := bad.String(); got != "order_status(99)" {
		t.Errorf("OrderStatus(99).String() = %q, want %q", got, "order_status(99)")
	}
	if got := bad.Label(); got != "order_status(99)" {
		t.Errorf("OrderStatus(99).Label() = %q", got)
	}
	if _, err := bad.MarshalJSON(); err == nil {
		t.Error("OrderStatus(99).MarshalJSON() succeeded; want error")
	}
	if _, err := ParseOrderStatus("not_a_status"); err == nil {
		t.Error("ParseOrderStatus(\"not_a_status\") succeeded; want error")
	}
	var target OrderStatus
	if err := target.Scan(nil); err == nil {
		t.Error("scanning NULL into a non-nullable enum succeeded; want error")
	}
	if err := target.Scan("pending"); err == nil {
		t.Error("scanning a string into an enum succeeded; want error")
	}
}
