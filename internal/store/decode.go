package store

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/srkyaganti/db-lt/internal/domain"
)

// Shared decoders.
//
// Every variant that needs to turn the LATERAL json_agg payload into items, or a
// PostgreSQL array literal into a []string, calls the *same* function here. That
// is not code reuse for its own sake: if each variant had its own decoder, the
// difference between them would be a difference between my implementations rather
// than between the libraries, and it would land inside the timed window.

type itemJSON struct {
	ID          int64  `json:"id"`
	OrderID     int64  `json:"order_id"`
	ProductID   int64  `json:"product_id"`
	VariantID   int64  `json:"variant_id"`
	ProductName string `json:"product_name"`
	Quantity    int32  `json:"quantity"`
	UnitPrice   int64  `json:"unit_price_minor"`
	Discount    int64  `json:"discount_minor"`
	Tax         int64  `json:"tax_minor"`
	LineTotal   int64  `json:"line_total_minor"`
	Return      int16  `json:"return_status"`
}

// DecodeItems turns the json_agg payload into domain items.
//
// This cost is paid only by the variants that fetch the nested read in one
// statement. GORM's Preload pays four round trips instead and no JSON decode. The
// two are genuinely different strategies with genuinely different costs, which is
// the finding — so the report states per suite which variants ran which SQL rather
// than presenting them as if they were the same operation.
func DecodeItems(payload []byte) ([]domain.OrderItem, error) {
	if len(payload) == 0 {
		return nil, nil
	}
	var raw []itemJSON
	if err := json.Unmarshal(payload, &raw); err != nil {
		return nil, fmt.Errorf("decode items payload: %w", err)
	}
	out := make([]domain.OrderItem, len(raw))
	for i, it := range raw {
		out[i] = domain.OrderItem{
			ID: it.ID, OrderID: it.OrderID, ProductID: it.ProductID,
			VariantID: it.VariantID, ProductName: it.ProductName, Quantity: it.Quantity,
			UnitPrice: domain.Money(it.UnitPrice), Discount: domain.Money(it.Discount),
			Tax: domain.Money(it.Tax), LineTotal: domain.Money(it.LineTotal),
			ReturnStatus: domain.ReturnStatus(it.Return),
		}
	}
	return out, nil
}

// ParseTextArray decodes a PostgreSQL text[] wire literal, e.g. {sale,new,"a,b"}.
//
// pgx decodes arrays natively; database/sql has no array support at all, so the
// five stdlib variants receive the literal and must parse it. That asymmetry is
// real and it belongs to the libraries, not to the harness — which is why all five
// share this one parser rather than each bringing its own, and why the suite that
// exercises it is excluded by name from the scan-layer subtractions.
//
// The seed never generates a tag containing a comma, a quote or a backslash, but
// this handles them anyway: a parser that is correct only for the data you happen
// to have generated is the kind of thing that quietly produces wrong golden
// output the first time the seed changes.
func ParseTextArray(b []byte) ([]string, error) {
	s := string(b)
	if s == "" || s == "{}" {
		return []string{}, nil
	}
	if len(s) < 2 || s[0] != '{' || s[len(s)-1] != '}' {
		return nil, fmt.Errorf("malformed array literal %q", s)
	}
	body := s[1 : len(s)-1]

	var (
		out     []string
		cur     strings.Builder
		inQuote bool
		escaped bool
	)
	for i := 0; i < len(body); i++ {
		c := body[i]
		switch {
		case escaped:
			cur.WriteByte(c)
			escaped = false
		case c == '\\':
			escaped = true
		case c == '"':
			inQuote = !inQuote
		case c == ',' && !inQuote:
			out = append(out, cur.String())
			cur.Reset()
		default:
			cur.WriteByte(c)
		}
	}
	if inQuote {
		return nil, fmt.Errorf("unterminated quote in array literal %q", s)
	}
	out = append(out, cur.String())
	return out, nil
}
