// Package variants is the registry. One place that knows every implementation,
// so adding one is a single edit and no binary can silently be missing a variant.
package variants

import (
	"context"
	"fmt"
	"sort"

	"github.com/srkyaganti/db-lt/internal/store"
	"github.com/srkyaganti/db-lt/variants/gormstore"
	"github.com/srkyaganti/db-lt/variants/nopstore"
	"github.com/srkyaganti/db-lt/variants/pgxraw"
	"github.com/srkyaganti/db-lt/variants/pgxstdlib"
	"github.com/srkyaganti/db-lt/variants/sqlcstore"
	"github.com/srkyaganti/db-lt/variants/sqlxstore"
)

// Entry describes one variant and — critically — where it sits on the lattice.
// The report builds the subtraction table from these coordinates rather than from
// a hand-maintained list, so a new variant cannot be compared incorrectly by
// omission.
type Entry struct {
	Name    string
	Factory store.Factory

	// Lattice coordinates. Two variants may only be subtracted when they differ
	// in exactly one of these.
	Pool  string // "pgxpool" | "database/sql"
	Query string // "canon" | "gorm-builder"
	Scan  string // "hand" | "reflectx" | "gorm"

	// Control variants are not part of the published comparison. nop measures the
	// harness; the A/A twin measures the instrument.
	Control bool
	Notes   string
}

func All() []Entry {
	return []Entry{
		{
			Name: "pgx-raw", Factory: pgxraw.New,
			Pool: "pgxpool", Query: "canon", Scan: "hand",
			Notes: "the floor: hand-written pgx, deliberately not tuned past what the pgx README shows",
		},
		{
			Name: "pgx-stdlib", Factory: pgxstdlib.New,
			Pool: "database/sql", Query: "canon", Scan: "hand",
			Notes: "identical SQL and scans to pgx-raw, behind database/sql. The thesis subtraction",
		},
		{
			Name: "sqlc-pgxpool", Factory: sqlcstore.NewPgx,
			Pool: "pgxpool", Query: "canon", Scan: "sqlc",
			Notes: "sqlc's pgx/v5 output. Generated from the same statements pgx-raw executes, so the difference between them is code generation and not SQL",
		},
		{
			Name: "sqlc-stdlib", Factory: sqlcstore.NewStd,
			Pool: "database/sql", Query: "canon", Scan: "sqlc",
			Notes: "sqlc's database/sql output, from the SAME query file and override set as sqlc-pgxpool, differing only in sql_package",
		},
		{
			Name: "sqlx-stdlib", Factory: sqlxstore.New,
			Pool: "database/sql", Query: "canon", Scan: "reflectx",
			Notes: "reflective mapping over the same statements and the same pool",
		},
		{
			Name: "gorm-raw", Factory: gormstore.NewRaw,
			Pool: "database/sql", Query: "canon", Scan: "gorm",
			Notes: "GORM's scanner and per-call machinery over canonical SQL. NOT a GORM-free baseline",
		},
		{
			Name: "gorm-builder", Factory: gormstore.NewBuilder,
			Pool: "database/sql", Query: "gorm-builder", Scan: "gorm",
			Notes: "GORM as a GORM user writes it: builder plus Preload. Chooses its own SQL",
		},
		{
			Name: "nop", Factory: nopstore.New,
			Pool: "none", Query: "none", Scan: "none",
			Control: true,
			Notes:   "the harness control: no database at all. Its p50 is the instrument's own floor — timer wake-up, scheduling, and two timestamps. Any finding at or below it is the instrument",
		},
		{
			Name: "aa-twin", Factory: pgxraw.New,
			Pool: "pgxpool", Query: "canon", Scan: "hand",
			Control: true,
			Notes:   "the A/A control: pgx-raw under a second label. The difference between them is the noise floor, and any finding smaller than it is not a finding",
		},
	}
}

func Get(name string) (Entry, error) {
	for _, e := range All() {
		if e.Name == name {
			return e, nil
		}
	}
	return Entry{}, fmt.Errorf("unknown variant %q (have: %v)", name, Names())
}

func Names() []string {
	var out []string
	for _, e := range All() {
		out = append(out, e.Name)
	}
	sort.Strings(out)
	return out
}

// Measured excludes controls.
func Measured() []Entry {
	var out []Entry
	for _, e := range All() {
		if !e.Control {
			out = append(out, e)
		}
	}
	return out
}

// Subtractions returns the pairs that differ in exactly one lattice coordinate,
// with the layer each isolates. Pairs differing in two or more coordinates are
// deliberately absent: `gorm-raw − pgx-raw` crosses both the pool and the scanner
// at once and is not attributable to either, so the report shows it only in an
// appendix marked "not attributable" rather than as a quantity.
func Subtractions() []Subtraction {
	var out []Subtraction
	all := Measured()
	for _, a := range all {
		for _, b := range all {
			if a.Name >= b.Name {
				continue
			}
			diffs := 0
			layer := ""
			if a.Pool != b.Pool {
				diffs++
				layer = "database/sql layer (driver.Value boxing, sql.Rows indirection, pool semantics)"
			}
			if a.Query != b.Query {
				diffs++
				layer = "query building and association strategy"
			}
			if a.Scan != b.Scan {
				diffs++
				layer = "row-to-struct mapping"
			}
			if diffs == 1 {
				out = append(out, Subtraction{A: b.Name, B: a.Name, Isolates: layer})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].A+out[i].B < out[j].A+out[j].B })
	return out
}

type Subtraction struct {
	A, B     string
	Isolates string
}

// New constructs a variant.
func New(ctx context.Context, name, dsn string) (store.Store, error) {
	e, err := Get(name)
	if err != nil {
		return nil, err
	}
	return e.Factory(ctx, dsn)
}
