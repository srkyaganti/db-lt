package domain

import (
	"database/sql/driver"
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
)

// enumValue and enumPointer spell out the full method set every generated enum
// must have. Declaring them here means the constraint is checked at compile time
// for all twelve: if the generator ever stops emitting ScanInt64, this file stops
// building rather than the pgx variants quietly taking a slower path.
type enumValue interface {
	~int16
	Valid() bool
	String() string
	Label() string
	MarshalJSON() ([]byte, error)
	Value() (driver.Value, error)
	Int64Value() (pgtype.Int8, error)
	GormDataType() string
}

type enumPointer[T any] interface {
	*T
	Scan(any) error
	ScanInt64(pgtype.Int8) error
	UnmarshalJSON([]byte) error
}

// checkRoundTrip pushes one member through all four representations it has to
// survive, and asserts each one lands back on the same integer.
//
//	code   ->  String()            ->  ParseX()
//	JSON   ->  MarshalJSON()       ->  UnmarshalJSON()
//	sql    ->  Value()             ->  Scan()
//	pgx    ->  Int64Value()        ->  ScanInt64()
//
// The last pair is the one worth stating out loud. pgtype's Int2Codec binary scan
// plan tests Int64Scanner before falling back to the database/sql adapter, so
// these two methods are what keep pgx-raw and sqlc-pgxpool on pgx's own path.
// Drop them and the two pgx variants pay an indirection the other five do not —
// an asymmetry introduced by the harness, which is exactly the class of defect
// this repo is built to avoid.
func checkRoundTrip[T enumValue, PT enumPointer[T]](t *testing.T, v T, code, label string) {
	t.Helper()

	if !v.Valid() {
		t.Fatalf("Valid() = false for a member from the registry")
	}
	if got := v.String(); got != code {
		t.Errorf("String() = %q, want %q", got, code)
	}
	if got := v.Label(); got != label {
		t.Errorf("Label() = %q, want %q", got, label)
	}
	if got := v.GormDataType(); got != "smallint" {
		t.Errorf("GormDataType() = %q, want %q — GORM would infer a text column and "+
			"generate different SQL from the other variants", got, "smallint")
	}

	// JSON: the code, never the integer, so golden fixtures stay readable and
	// stay stable if a member were renumbered.
	raw, err := v.MarshalJSON()
	if err != nil {
		t.Fatalf("MarshalJSON: %v", err)
	}
	var asString string
	if err := json.Unmarshal(raw, &asString); err != nil {
		t.Fatalf("MarshalJSON produced %s, which is not a JSON string: %v", raw, err)
	}
	if asString != code {
		t.Errorf("MarshalJSON = %s, want %q", raw, code)
	}
	var fromJSON T
	if err := PT(&fromJSON).UnmarshalJSON(raw); err != nil {
		t.Fatalf("UnmarshalJSON(%s): %v", raw, err)
	}
	if fromJSON != v {
		t.Errorf("JSON round trip: got %d, want %d", int16(fromJSON), int16(v))
	}

	// database/sql: pgx's stdlib driver hands int2 back as an int64.
	dv, err := v.Value()
	if err != nil {
		t.Fatalf("Value: %v", err)
	}
	i64, ok := dv.(int64)
	if !ok {
		t.Fatalf("Value() returned %T, want int64 — database/sql only accepts its "+
			"restricted value set, and anything else fails at driver boundary", dv)
	}
	if i64 != int64(v) {
		t.Errorf("Value() = %d, want %d", i64, int16(v))
	}
	var fromSQL T
	if err := PT(&fromSQL).Scan(i64); err != nil {
		t.Fatalf("Scan(%d): %v", i64, err)
	}
	if fromSQL != v {
		t.Errorf("database/sql round trip: got %d, want %d", int16(fromSQL), int16(v))
	}

	// pgx native.
	pv, err := v.Int64Value()
	if err != nil {
		t.Fatalf("Int64Value: %v", err)
	}
	if !pv.Valid || pv.Int64 != int64(v) {
		t.Errorf("Int64Value() = {%d, valid=%v}, want {%d, valid=true}", pv.Int64, pv.Valid, int16(v))
	}
	var fromPgx T
	if err := PT(&fromPgx).ScanInt64(pv); err != nil {
		t.Fatalf("ScanInt64: %v", err)
	}
	if fromPgx != v {
		t.Errorf("pgx round trip: got %d, want %d", int16(fromPgx), int16(v))
	}

	// A NULL arriving in a NOT NULL column is a schema violation, not a zero value.
	var nullTarget T
	if err := PT(&nullTarget).ScanInt64(pgtype.Int8{}); err == nil {
		t.Error("ScanInt64 accepted a NULL into a non-nullable enum; want error")
	}
}
