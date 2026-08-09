package main

import (
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// Spec is the parsed form of internal/domain/enums.yaml.
type Spec struct {
	Version int    `yaml:"version"`
	Enums   []Enum `yaml:"enums"`
}

// Enum is one integer enum: a Go type, a reference table, and the columns that
// point at it.
type Enum struct {
	Name         string   `yaml:"name"`    // snake_case, matches the SQL table suffix
	GoType       string   `yaml:"go_type"` // exported Go identifier
	Table        string   `yaml:"table"`
	Columns      []string `yaml:"columns"` // "table.column", for the sqlc overrides
	ExtraColumns []Extra  `yaml:"extra_columns"`
	Members      []Member `yaml:"members"`
}

// Extra is a reference-table column beyond the mandatory (id, code, label).
// Only `currency` uses these.
type Extra struct {
	Name    string `yaml:"name"`
	SQLType string `yaml:"sql_type"`
	GoType  string `yaml:"go_type"`
	Comment string `yaml:"comment"`
}

// Member is one enum value. Id is written down rather than derived from position:
// these integers are a storage contract, and renumbering them reinterprets every
// row already written.
type Member struct {
	ID    int16          `yaml:"id"`
	Code  string         `yaml:"code"`
	Label string         `yaml:"label"`
	Extra map[string]int `yaml:"extra"`
}

func LoadSpec(path string) (*Spec, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var s Spec
	dec := yaml.NewDecoder(strings.NewReader(string(b)))
	dec.KnownFields(true)
	if err := dec.Decode(&s); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if err := s.validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &s, nil
}

var (
	snake  = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	goIder = regexp.MustCompile(`^[A-Z][A-Za-z0-9]*$`)
	colRef = regexp.MustCompile(`^[a-z][a-z0-9_]*\.[a-z][a-z0-9_]*$`)
)

// validate rejects anything that would produce code which compiles but is wrong.
// Every rule here corresponds to a way the Go constants and the database can
// silently disagree.
func (s *Spec) validate() error {
	if s.Version != 1 {
		return fmt.Errorf("unsupported version %d", s.Version)
	}
	if len(s.Enums) == 0 {
		return fmt.Errorf("no enums defined")
	}

	seenType := map[string]string{}
	seenTable := map[string]string{}
	seenCol := map[string]string{}

	for _, e := range s.Enums {
		if !snake.MatchString(e.Name) {
			return fmt.Errorf("enum name %q is not snake_case", e.Name)
		}
		if !goIder.MatchString(e.GoType) {
			return fmt.Errorf("%s: go_type %q is not an exported Go identifier", e.Name, e.GoType)
		}
		if e.Table != "enum_"+e.Name {
			return fmt.Errorf("%s: table must be %q, got %q", e.Name, "enum_"+e.Name, e.Table)
		}
		if prev, dup := seenType[e.GoType]; dup {
			return fmt.Errorf("%s: go_type %q already used by %s", e.Name, e.GoType, prev)
		}
		seenType[e.GoType] = e.Name
		if prev, dup := seenTable[e.Table]; dup {
			return fmt.Errorf("%s: table %q already used by %s", e.Name, e.Table, prev)
		}
		seenTable[e.Table] = e.Name

		if len(e.Columns) == 0 {
			return fmt.Errorf("%s: no columns; an enum nothing references is dead weight", e.Name)
		}
		for _, c := range e.Columns {
			if !colRef.MatchString(c) {
				return fmt.Errorf("%s: column %q must be table.column", e.Name, c)
			}
			if prev, dup := seenCol[c]; dup {
				return fmt.Errorf("column %s claimed by both %s and %s", c, prev, e.Name)
			}
			seenCol[c] = e.Name
		}

		if err := e.validateMembers(); err != nil {
			return fmt.Errorf("%s: %w", e.Name, err)
		}
	}
	return nil
}

func (e Enum) validateMembers() error {
	if len(e.Members) == 0 {
		return fmt.Errorf("no members")
	}
	// Rule 1: 0 must exist and must be `unspecified`. Go's zero value is 0, so a
	// real member at 0 turns "field never assigned" into a valid-looking row.
	if e.Members[0].ID != 0 || e.Members[0].Code != "unspecified" {
		return fmt.Errorf("first member must be {id: 0, code: unspecified}, got {id: %d, code: %q}",
			e.Members[0].ID, e.Members[0].Code)
	}

	// Rule 2: ids are dense and ascending from 0. Density is what lets String()
	// and Valid() be an array index instead of a map lookup, which keeps them
	// allocation-free on the hot path.
	seenCode := map[string]bool{}
	for i, m := range e.Members {
		if int(m.ID) != i {
			return fmt.Errorf("member %q has id %d but sits at position %d; ids must be dense and ascending from 0",
				m.Code, m.ID, i)
		}
		if m.Code == "" || m.Label == "" {
			return fmt.Errorf("member %d: code and label are both required", m.ID)
		}
		if seenCode[m.Code] {
			return fmt.Errorf("duplicate code %q", m.Code)
		}
		seenCode[m.Code] = true

		// Extras must be present on every member or on none.
		want := make([]string, 0, len(e.ExtraColumns))
		for _, x := range e.ExtraColumns {
			want = append(want, x.Name)
		}
		got := make([]string, 0, len(m.Extra))
		for k := range m.Extra {
			got = append(got, k)
		}
		sort.Strings(want)
		sort.Strings(got)
		if strings.Join(want, ",") != strings.Join(got, ",") {
			return fmt.Errorf("member %q: extra keys [%s] do not match extra_columns [%s]",
				m.Code, strings.Join(got, ","), strings.Join(want, ","))
		}
	}
	return nil
}

// GoName is the exported constant identifier for a member: OrderStatusPending,
// CurrencyUSD. An all-caps code (an ISO 4217 alpha code) is kept verbatim rather
// than being mangled to "Usd".
func (e Enum) GoName(m Member) string { return e.GoType + camel(m.Code) }

// LowerCamel is the unexported identifier prefix for generated package-level
// vars: orderStatusCodes, currencyLabels.
func (e Enum) LowerCamel() string {
	if e.GoType == "" {
		return ""
	}
	r := []rune(e.GoType)
	// Leading run of capitals belongs to an acronym; lowercase only the first
	// letter unless the whole prefix is capitalised.
	r[0] = []rune(strings.ToLower(string(r[0])))[0]
	return string(r)
}

// Max returns the highest member id, used to size the generated arrays.
func (e Enum) Max() int16 { return e.Members[len(e.Members)-1].ID }

var acronym = regexp.MustCompile(`^[A-Z0-9]+$`)

func camel(code string) string {
	if acronym.MatchString(code) {
		return code // USD, EUR, GBP
	}
	parts := strings.Split(code, "_")
	var b strings.Builder
	for _, p := range parts {
		if p == "" {
			continue
		}
		b.WriteString(strings.ToUpper(p[:1]))
		b.WriteString(p[1:])
	}
	return b.String()
}
