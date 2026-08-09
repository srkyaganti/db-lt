// Package golden is the correctness gate.
//
// The rule from the measurement standard: every variant produces byte-identical
// output on a shared fixture before any timing number counts. It is the sentence
// that stops people asking whether you cheated — "six implementations, one golden
// fixture, identical output" — and it is worth more than any individual number in
// the repository.
//
// Canonicalisation matters as much as the comparison. Two variants can hold the
// same data and serialise it differently: map iteration order, time zone
// representation, nil versus empty slice. Every one of those would produce a
// spurious mismatch, and chasing them is how people give up on this gate and
// delete it.
package golden

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/srkyaganti/db-lt/internal/domain"
)

// Encoder builds a canonical, deterministic text form of a result.
//
// Not encoding/json: Go's marshaller sorts map keys but says nothing about
// float formatting or time zones, and a struct field added in one place would
// silently change every digest. This writes fields explicitly, in a fixed order,
// with one rule per type.
type Encoder struct{ b strings.Builder }

func (e *Encoder) String() string { return e.b.String() }

func (e *Encoder) field(name, val string) {
	e.b.WriteString(name)
	e.b.WriteByte('=')
	e.b.WriteString(val)
	e.b.WriteByte('\n')
}

func (e *Encoder) Int(name string, v int64)  { e.field(name, strconv.FormatInt(v, 10)) }
func (e *Encoder) Str(name string, v string) { e.field(name, strconv.Quote(v)) }
func (e *Encoder) Bool(name string, v bool)  { e.field(name, strconv.FormatBool(v)) }

// Money is written as minor units, never formatted. Formatting would introduce a
// currency lookup and a decimal representation into the comparison, and both are
// display concerns.
func (e *Encoder) Money(name string, v domain.Money) { e.Int(name, int64(v)) }

// Time is written in UTC with nanosecond precision.
//
// The zone conversion is the load-bearing part: pgx returns TIMESTAMPTZ already
// in UTC, but a database/sql path that applied a session TimeZone would return
// the same instant with a different location, and time.Time values that represent
// the same instant in different zones do not format identically. Normalising here
// means the gate compares instants rather than representations.
func (e *Encoder) Time(name string, v time.Time) {
	e.field(name, v.UTC().Format(time.RFC3339Nano))
}

func (e *Encoder) NullStr(name string, v domain.NullString) {
	if !v.Valid {
		e.field(name, "NULL")
		return
	}
	e.Str(name, v.V)
}

func (e *Encoder) NullInt(name string, v domain.NullInt64) {
	if !v.Valid {
		e.field(name, "NULL")
		return
	}
	e.Int(name, v.V)
}

func (e *Encoder) NullTime(name string, v domain.NullTime) {
	if !v.Valid {
		e.field(name, "NULL")
		return
	}
	e.Time(name, v.V)
}

// Strings writes a slice with its length, so nil and empty are distinguishable —
// but the two are then deliberately normalised to the same output, because
// "no tags" arriving as nil from one driver and []string{} from another is a
// representation difference, not a data difference.
func (e *Encoder) Strings(name string, v []string) {
	e.field(name, fmt.Sprintf("[%d]", len(v)))
	for i, s := range v {
		e.Str(fmt.Sprintf("%s[%d]", name, i), s)
	}
}

// JSON normalises a JSONB payload by sorting its top-level keys.
//
// PostgreSQL's jsonb already stores keys in a canonical order, so in practice the
// bytes match — but relying on that would make the gate depend on a server
// implementation detail rather than on the data.
func (e *Encoder) JSON(name string, raw []byte) {
	s := strings.TrimSpace(string(raw))
	e.field(name, canonicaliseJSON(s))
}

// Enum writes the stable code rather than the integer, so a renumbering shows up
// as a schema change rather than silently passing.
func (e *Encoder) Enum(name string, v fmt.Stringer) { e.field(name, v.String()) }

// ---------------------------------------------------------------------------
// Per-type encoders. One place, shared by every variant.
// ---------------------------------------------------------------------------

func Customer(c domain.Customer) string {
	var e Encoder
	e.Int("id", c.ID)
	e.Str("email", c.Email)
	e.Str("first_name", c.FirstName)
	e.Str("last_name", c.LastName)
	e.NullStr("phone", c.Phone)
	e.Enum("tier", c.Tier)
	e.Money("lifetime_value", c.LifetimeValue)
	e.Enum("currency", c.CurrencyID)
	e.Bool("marketing_opt_in", c.MarketingOptIn)
	e.Time("created_at", c.CreatedAt)
	e.NullTime("last_login_at", c.LastLoginAt)
	return e.String()
}

func Product(p domain.Product) string {
	var e Encoder
	e.Int("id", p.ID)
	e.Int("vendor_id", p.VendorID)
	e.Int("category_id", p.CategoryID)
	e.Str("sku", p.SKU)
	e.Str("name", p.Name)
	e.Str("description", p.Description)
	e.Enum("status", p.Status)
	e.Enum("currency", p.CurrencyID)
	e.Money("list_price", p.ListPrice)
	e.Money("cost", p.Cost)
	e.Int("weight_grams", int64(p.WeightGrams))
	e.Int("length_mm", int64(p.LengthMM))
	e.Int("width_mm", int64(p.WidthMM))
	e.Int("height_mm", int64(p.HeightMM))
	e.Strings("tags", p.Tags)
	e.JSON("attributes", p.Attributes)
	e.Time("created_at", p.CreatedAt)
	e.Time("updated_at", p.UpdatedAt)
	e.NullTime("deleted_at", p.DeletedAt)
	e.Str("vendor_name", p.VendorName)
	e.Str("category_name", p.CategoryName)
	return e.String()
}

func CustomerProfile(c domain.CustomerProfile) string {
	var e Encoder
	e.Int("id", c.ID)
	e.Str("email", c.Email)
	e.Str("first_name", c.FirstName)
	e.Str("last_name", c.LastName)
	e.NullStr("phone", c.Phone)
	e.Enum("tier", c.Tier)
	e.Time("created_at", c.CreatedAt)
	e.NullTime("last_login_at", c.LastLoginAt)
	e.NullTime("deleted_at", c.DeletedAt)
	e.NullInt("address_id", c.AddressID)
	e.NullStr("line1", c.Line1)
	e.NullStr("line2", c.Line2)
	e.NullStr("city", c.City)
	e.NullStr("region", c.Region)
	e.NullStr("postal_code", c.PostalCode)
	e.NullStr("country", c.Country)
	return e.String()
}

func orderSummary(e *Encoder, prefix string, o domain.OrderSummary) {
	e.Int(prefix+"id", o.ID)
	e.Str(prefix+"order_no", o.OrderNo)
	e.Int(prefix+"customer_id", o.CustomerID)
	e.Enum(prefix+"status", o.Status)
	e.Enum(prefix+"payment_status", o.PaymentStatus)
	e.Enum(prefix+"currency", o.CurrencyID)
	e.Money(prefix+"subtotal", o.Subtotal)
	e.Money(prefix+"discount", o.Discount)
	e.Money(prefix+"tax", o.Tax)
	e.Money(prefix+"shipping", o.Shipping)
	e.Money(prefix+"total", o.Total)
	e.Int(prefix+"item_count", int64(o.ItemCount))
	e.Time(prefix+"placed_at", o.PlacedAt)
	e.NullTime(prefix+"cancelled_at", o.CancelledAt)
}

func OrderSummaries(os []domain.OrderSummary) string {
	var e Encoder
	e.Int("count", int64(len(os)))
	for i, o := range os {
		orderSummary(&e, fmt.Sprintf("[%d].", i), o)
	}
	return e.String()
}

func OrderWithItems(w domain.OrderWithItems) string {
	var e Encoder
	orderSummary(&e, "order.", w.Order)
	e.Int("customer.id", w.Customer.ID)
	e.Str("customer.email", w.Customer.Email)
	e.Str("customer.first_name", w.Customer.FirstName)
	e.Str("customer.last_name", w.Customer.LastName)

	// Sorted by id. The LATERAL query already orders items, and GORM's Preload
	// returns them in primary-key order, so in practice they agree — but relying
	// on two libraries happening to agree about ordering is exactly the kind of
	// assumption that breaks on a version bump.
	items := make([]domain.OrderItem, len(w.Items))
	copy(items, w.Items)
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })

	e.Int("items.count", int64(len(items)))
	for i, it := range items {
		p := fmt.Sprintf("items[%d].", i)
		e.Int(p+"id", it.ID)
		e.Int(p+"order_id", it.OrderID)
		e.Int(p+"product_id", it.ProductID)
		e.Int(p+"variant_id", it.VariantID)
		e.Str(p+"product_name", it.ProductName)
		e.Int(p+"quantity", int64(it.Quantity))
		e.Money(p+"unit_price", it.UnitPrice)
		e.Money(p+"discount", it.Discount)
		e.Money(p+"tax", it.Tax)
		e.Money(p+"line_total", it.LineTotal)
		e.Enum(p+"return_status", it.ReturnStatus)
	}
	return e.String()
}

func VendorRevenues(vs []domain.VendorRevenue) string {
	var e Encoder
	e.Int("count", int64(len(vs)))
	for i, v := range vs {
		p := fmt.Sprintf("[%d].", i)
		e.Int(p+"vendor_id", v.VendorID)
		e.Str(p+"vendor_name", v.VendorName)
		e.Enum(p+"currency", v.CurrencyID)
		e.Int(p+"orders", v.Orders)
		e.Int(p+"items_sold", v.ItemsSold)
		e.Money(p+"revenue", v.Revenue)
	}
	return e.String()
}

// canonicaliseJSON sorts top-level object keys. Deliberately shallow: the seed
// generates flat objects and a full recursive normaliser would be more code than
// the gate needs, so the limitation is written down rather than hidden.
func canonicaliseJSON(s string) string {
	if len(s) < 2 || s[0] != '{' || s[len(s)-1] != '}' {
		return s
	}
	parts := splitTopLevel(s[1 : len(s)-1])
	sort.Strings(parts)
	return "{" + strings.Join(parts, ",") + "}"
}

func splitTopLevel(s string) []string {
	var (
		out     []string
		depth   int
		inQuote bool
		escaped bool
		start   int
	)
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case escaped:
			escaped = false
		case c == '\\':
			escaped = true
		case c == '"':
			inQuote = !inQuote
		case inQuote:
		case c == '{' || c == '[':
			depth++
		case c == '}' || c == ']':
			depth--
		case c == ',' && depth == 0:
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}
