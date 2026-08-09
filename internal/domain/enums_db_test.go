//go:build integration

package domain

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
)

// TestEnumsMatchDatabase closes the last gap in the enum design.
//
// The unit tests prove the Go constants agree with the generated catalogue. This
// one proves the *live reference tables* agree too — which is the pairing that
// actually matters, because everything the benchmark stores is an integer whose
// meaning lives in those tables. A mismatch here means rows are being written
// with one interpretation and read with another, and nothing else in the test
// suite would notice.
//
// It needs a server, so it sits behind a build tag:
//
//	DBLT_TEST_DSN=postgres://dblt:dblt@localhost:55432/dblt \
//	  go test -tags integration ./internal/domain/
//
// `make verify` runs it against both tiers. A skip is not a pass: CI sets the DSN,
// and the pipeline job fails if this test reports "no tests ran".
func TestEnumsMatchDatabase(t *testing.T) {
	dsn := os.Getenv("DBLT_TEST_DSN")
	if dsn == "" {
		t.Skip("DBLT_TEST_DSN not set")
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer conn.Close(ctx)

	for _, e := range EnumRegistry {
		t.Run(e.Name, func(t *testing.T) {
			rows, err := conn.Query(ctx,
				`SELECT id, code, label FROM `+pgx.Identifier{e.Table}.Sanitize()+` ORDER BY id`)
			if err != nil {
				t.Fatalf("query %s: %v", e.Table, err)
			}
			type row struct {
				id    int16
				code  string
				label string
			}
			var got []row
			for rows.Next() {
				var r row
				if err := rows.Scan(&r.id, &r.code, &r.label); err != nil {
					t.Fatalf("scan: %v", err)
				}
				got = append(got, r)
			}
			if err := rows.Err(); err != nil {
				t.Fatalf("iterate: %v", err)
			}

			if len(got) != len(e.Members) {
				t.Fatalf("%s has %d rows, Go has %d members — the schema and the "+
					"binary disagree about what the integers mean",
					e.Table, len(got), len(e.Members))
			}
			for i, want := range e.Members {
				if got[i].id != want.ID || got[i].code != want.Code || got[i].label != want.Label {
					t.Errorf("%s row %d: database {%d,%q,%q} != Go {%d,%q,%q}",
						e.Table, i, got[i].id, got[i].code, got[i].label,
						want.ID, want.Code, want.Label)
				}
			}
		})
	}
}

// TestEnumColumnsAreSmallintWithFK asserts the storage decision actually held. It
// is easy to add a column to a migration and forget either the type or the
// constraint; the first silently wastes two bytes a row across ~135M rows, the
// second silently permits a value no Go constant maps to.
func TestEnumColumnsAreSmallintWithFK(t *testing.T) {
	dsn := os.Getenv("DBLT_TEST_DSN")
	if dsn == "" {
		t.Skip("DBLT_TEST_DSN not set")
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer conn.Close(ctx)

	for _, e := range EnumRegistry {
		for _, col := range e.Columns {
			t.Run(col, func(t *testing.T) {
				var dataType string
				err := conn.QueryRow(ctx, `
					SELECT data_type FROM information_schema.columns
					WHERE table_schema = 'public'
					  AND table_name = split_part($1, '.', 1)
					  AND column_name = split_part($1, '.', 2)`, col).Scan(&dataType)
				if err != nil {
					t.Fatalf("look up %s: %v", col, err)
				}
				if dataType != "smallint" {
					t.Errorf("%s is %s, want smallint", col, dataType)
				}

				var fkCount int
				err = conn.QueryRow(ctx, `
					SELECT count(*)
					FROM pg_constraint c
					JOIN pg_class      t  ON t.oid = c.conrelid
					JOIN pg_class      rt ON rt.oid = c.confrelid
					JOIN pg_attribute  a  ON a.attrelid = c.conrelid AND a.attnum = c.conkey[1]
					WHERE c.contype = 'f'
					  AND t.relname  = split_part($1, '.', 1)
					  AND a.attname  = split_part($1, '.', 2)
					  AND rt.relname = $2`, col, e.Table).Scan(&fkCount)
				if err != nil {
					t.Fatalf("look up FK for %s: %v", col, err)
				}
				if fkCount != 1 {
					t.Errorf("%s has %d foreign keys to %s, want exactly 1 — without it "+
						"the column can hold a value no Go constant maps to",
						col, fkCount, e.Table)
				}
			})
		}
	}
}

// TestNoTextEnumStorage is the negative of the whole design: if a native
// PostgreSQL enum type or a text-typed status column ever appears, every variant
// starts shipping and decoding variable-length text in the hottest columns in
// the schema, and the measurement quietly changes meaning.
func TestNoTextEnumStorage(t *testing.T) {
	dsn := os.Getenv("DBLT_TEST_DSN")
	if dsn == "" {
		t.Skip("DBLT_TEST_DSN not set")
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer conn.Close(ctx)

	var nativeEnums int
	if err := conn.QueryRow(ctx, `
		SELECT count(*) FROM pg_type t
		JOIN pg_namespace n ON n.oid = t.typnamespace
		WHERE t.typtype = 'e' AND n.nspname = 'public'`).Scan(&nativeEnums); err != nil {
		t.Fatalf("query: %v", err)
	}
	if nativeEnums != 0 {
		t.Errorf("found %d native PostgreSQL enum types; this schema stores enums as "+
			"SMALLINT precisely so no variant decodes enum text", nativeEnums)
	}

	rows, err := conn.Query(ctx, `
		SELECT table_name || '.' || column_name
		FROM information_schema.columns
		WHERE table_schema = 'public'
		  AND table_name NOT LIKE 'enum_%'
		  AND table_name NOT LIKE 'v_%'
		  AND data_type IN ('text', 'character varying')
		  AND (column_name LIKE '%status' OR column_name LIKE '%_type' OR column_name = 'tier')
		ORDER BY 1`)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var col string
		if err := rows.Scan(&col); err != nil {
			t.Fatalf("scan: %v", err)
		}
		t.Errorf("%s is stored as text but is named like an enum column", col)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate: %v", err)
	}
}
