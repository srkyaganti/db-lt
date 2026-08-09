// Package wire is the JSON envelope around a database call.
//
// Every other suite in this repository measures one database operation in
// isolation. No server does that. A real handler decodes a request body, does some
// database work, and encodes a response — and the JSON on either side is often a
// larger share of the request than anything the driver does.
//
// This package supplies that envelope, and it supplies it *identically to every
// variant*. That is the point twice over:
//
//  1. It makes the mixed suite realistic rather than synthetic.
//  2. Because the JSON cost is the same for all six variants, it does not bias the
//     comparison — it *dilutes* it. The fraction of a request that the driver
//     accounts for is then a measurable quantity rather than an assumption, and it
//     is the number an engineer choosing a library actually needs.
//
// Standard `encoding/json` on purpose. Faster encoders exist; using one here would
// understate the envelope and overstate the driver's share, which is the direction
// that flatters this benchmark. See docs/LIMITATIONS.md.
package wire

import (
	"encoding/json"
	"fmt"

	"github.com/srkyaganti/db-lt/internal/domain"
)

// ---------------------------------------------------------------------------
// Requests — what a handler decodes
// ---------------------------------------------------------------------------

// ReadRequest is a typical GET query envelope: a few identifiers plus the
// pagination and field-selection noise real APIs carry.
type ReadRequest struct {
	TraceID    string   `json:"trace_id"`
	CustomerID int64    `json:"customer_id"`
	OrderID    int64    `json:"order_id"`
	ProductID  int64    `json:"product_id"`
	Include    []string `json:"include"`
	Limit      int32    `json:"limit"`
	Offset     int32    `json:"offset"`
	Locale     string   `json:"locale"`
	Currency   string   `json:"currency"`
}

// WriteRequest is a checkout POST body: roughly 600 bytes, three line items.
type WriteRequest struct {
	TraceID           string             `json:"trace_id"`
	IdempotencyKey    string             `json:"idempotency_key"`
	CustomerID        int64              `json:"customer_id"`
	BillingAddressID  int64              `json:"billing_address_id"`
	ShippingAddressID int64              `json:"shipping_address_id"`
	Currency          string             `json:"currency"`
	Items             []WriteRequestItem `json:"items"`
	Note              string             `json:"note,omitempty"`
}

type WriteRequestItem struct {
	VariantID      int64 `json:"variant_id"`
	ProductID      int64 `json:"product_id"`
	Quantity       int32 `json:"quantity"`
	UnitPriceMinor int64 `json:"unit_price_minor"`
}

// ---------------------------------------------------------------------------
// Responses — what a handler encodes
// ---------------------------------------------------------------------------

type OrderResponse struct {
	TraceID  string         `json:"trace_id"`
	Order    OrderDTO       `json:"order"`
	Customer CustomerDTO    `json:"customer"`
	Items    []OrderItemDTO `json:"items"`
}

type OrderDTO struct {
	ID            int64  `json:"id"`
	OrderNo       string `json:"order_no"`
	Status        string `json:"status"`
	PaymentStatus string `json:"payment_status"`
	Currency      string `json:"currency"`
	SubtotalMinor int64  `json:"subtotal_minor"`
	TaxMinor      int64  `json:"tax_minor"`
	TotalMinor    int64  `json:"total_minor"`
	ItemCount     int32  `json:"item_count"`
	PlacedAt      string `json:"placed_at"`
}

type CustomerDTO struct {
	ID        int64  `json:"id"`
	Email     string `json:"email"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
}

type OrderItemDTO struct {
	ID             int64  `json:"id"`
	ProductID      int64  `json:"product_id"`
	ProductName    string `json:"product_name"`
	Quantity       int32  `json:"quantity"`
	UnitPriceMinor int64  `json:"unit_price_minor"`
	LineTotalMinor int64  `json:"line_total_minor"`
	ReturnStatus   string `json:"return_status"`
}

type CustomerResponse struct {
	TraceID  string      `json:"trace_id"`
	Customer CustomerDTO `json:"customer"`
	Tier     string      `json:"tier"`
	Currency string      `json:"currency"`
}

type WriteResponse struct {
	TraceID string `json:"trace_id"`
	OrderID int64  `json:"order_id"`
	Status  string `json:"status"`
}

// ---------------------------------------------------------------------------
// Mapping. Shared, so no variant's envelope differs from another's.
// ---------------------------------------------------------------------------

func ToOrderResponse(traceID string, w domain.OrderWithItems) OrderResponse {
	items := make([]OrderItemDTO, len(w.Items))
	for i, it := range w.Items {
		items[i] = OrderItemDTO{
			ID: it.ID, ProductID: it.ProductID, ProductName: it.ProductName,
			Quantity: it.Quantity, UnitPriceMinor: int64(it.UnitPrice),
			LineTotalMinor: int64(it.LineTotal), ReturnStatus: it.ReturnStatus.String(),
		}
	}
	return OrderResponse{
		TraceID: traceID,
		Order: OrderDTO{
			ID: w.Order.ID, OrderNo: w.Order.OrderNo,
			Status: w.Order.Status.String(), PaymentStatus: w.Order.PaymentStatus.String(),
			Currency:      w.Order.CurrencyID.String(),
			SubtotalMinor: int64(w.Order.Subtotal), TaxMinor: int64(w.Order.Tax),
			TotalMinor: int64(w.Order.Total), ItemCount: w.Order.ItemCount,
			PlacedAt: w.Order.PlacedAt.UTC().Format("2006-01-02T15:04:05Z"),
		},
		Customer: CustomerDTO{
			ID: w.Customer.ID, Email: w.Customer.Email,
			FirstName: w.Customer.FirstName, LastName: w.Customer.LastName,
		},
		Items: items,
	}
}

func ToCustomerResponse(traceID string, c domain.Customer) CustomerResponse {
	return CustomerResponse{
		TraceID: traceID,
		Customer: CustomerDTO{
			ID: c.ID, Email: c.Email, FirstName: c.FirstName, LastName: c.LastName,
		},
		Tier: c.Tier.String(), Currency: c.CurrencyID.String(),
	}
}

// Decode and Encode are thin, and named rather than inlined so that a profile
// attributes the envelope to this package instead of scattering it through the
// suite.
func Decode(b []byte, v any) error {
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("wire: decode: %w", err)
	}
	return nil
}

func Encode(v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("wire: encode: %w", err)
	}
	return b, nil
}
