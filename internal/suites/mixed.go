package suites

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/srkyaganti/db-lt/internal/domain"
	"github.com/srkyaganti/db-lt/internal/keys"
	"github.com/srkyaganti/db-lt/internal/store"
	"github.com/srkyaganti/db-lt/internal/wire"
)

// The mixed suite: what a server actually does.
//
// Every other suite isolates one database operation. That is the right shape for
// attributing a cost to a layer, and the wrong shape for answering "what happens
// to my service under load", because three things are missing:
//
//  1. **Reads and writes are interleaved.** Separated, each runs against a stable
//     table with a stable plan and no contention from the other. Mixed, the writes
//     dirty pages the reads then touch, and both compete for the same connections.
//
//  2. **The JSON envelope.** A handler decodes a request body and encodes a
//     response. That work is often a larger share of the request than anything the
//     driver does, and leaving it out silently inflates the driver's apparent
//     importance. It is identical for all six variants, so it does not bias the
//     comparison — it dilutes it, and the dilution factor is the number an engineer
//     choosing a library actually needs.
//
//  3. **Realistic concurrency.** Sixteen connections serving 500 in-flight requests
//     is the normal condition for a Go service, and it is where pool queueing stops
//     being theoretical.
//
// The read/write ratio and the worker count are both parameters, because the
// interesting question is how the answer moves as they change.

// MixConfig parameterises the mixed suite.
type MixConfig struct {
	// ReadPercent is the share of operations that are reads. 90 is a common
	// web-application ratio; the parameter exists because the answer depends on it
	// and nobody should have to guess which value produced a chart.
	ReadPercent int
	// Workers overrides the pool spec's default. This is the "100 or 500 threads"
	// axis.
	Workers int
	Rate    float64
	Window  time.Duration
}

func DefaultMix() MixConfig {
	return MixConfig{ReadPercent: 90, Workers: 100, Rate: 2000, Window: 15 * time.Second}
}

// Mixed builds the suite for a given configuration.
func Mixed(cfg MixConfig) Suite {
	return Suite{
		ID:   fmt.Sprintf("MIX%dw%dr", cfg.Workers, cfg.ReadPercent),
		Name: fmt.Sprintf("mixed_api_%dworkers_%d%%read", cfg.Workers, cfg.ReadPercent),
		Measures: fmt.Sprintf(
			"a realistic request: JSON decode, database work, JSON encode — %d in-flight "+
				"workers over a 16-connection pool, %d%% reads and %d%% writes interleaved. "+
				"The envelope is identical across variants, so the driver's share of a whole "+
				"request is measurable rather than assumed",
			cfg.Workers, cfg.ReadPercent, 100-cfg.ReadPercent),
		SQLIdentical: false,
		Mutating:     true,
		DefaultRate:  cfg.Rate,
		Window:       cfg.Window,
		Workers:      cfg.Workers,
		Cleanup:      cleanupOrders,
		Op:           mixedOp(cfg),
	}
}

func mixedOp(cfg MixConfig) func(store.Store, *keys.Set, string) func(context.Context, *rand.Rand) error {
	return func(s store.Store, k *keys.Set, win string) func(context.Context, *rand.Rand) error {
		var seq atomicSeq

		// Request bodies are generated once, outside the timed window, and only
		// *decoded* inside it. In a real handler the bytes arrive from the network
		// already serialised; generating them per operation would charge every
		// variant for a marshal that no server performs, and would add allocation
		// noise on top of the signal.
		//
		// A pool of pre-built bodies rather than one, so the decoder is not reading
		// the same cache-hot buffer every time.
		const bodyPool = 64
		readBodies := make([][]byte, bodyPool)
		writeBodies := make([][]byte, bodyPool)
		gen := rand.New(rand.NewPCG(0xD8B17, 1))
		for i := 0; i < bodyPool; i++ {
			readBodies[i] = mustJSON(wire.ReadRequest{
				TraceID:    fmt.Sprintf("trace-%016x", gen.Uint64()),
				CustomerID: k.Customer(gen), OrderID: k.Order(gen), ProductID: k.Product(gen),
				Include: []string{"customer", "items", "totals"},
				Limit:   20, Offset: 0, Locale: "en-GB", Currency: "USD",
			})
			items := make([]wire.WriteRequestItem, 3)
			for j := range items {
				items[j] = wire.WriteRequestItem{
					VariantID: k.Variant(gen), ProductID: k.ProductOfVariant(gen),
					Quantity: 1 + int32(gen.IntN(3)), UnitPriceMinor: 40000,
				}
			}
			writeBodies[i] = mustJSON(wire.WriteRequest{
				TraceID:          fmt.Sprintf("trace-%016x", gen.Uint64()),
				IdempotencyKey:   fmt.Sprintf("idem-%016x", gen.Uint64()),
				CustomerID:       k.Customer(gen),
				BillingAddressID: k.Address(gen), ShippingAddressID: k.Address(gen),
				Currency: "USD", Items: items,
				Note: "leave with the concierge if nobody answers",
			})
		}

		return func(ctx context.Context, r *rand.Rand) error {
			if r.IntN(100) < cfg.ReadPercent {
				return mixedRead(ctx, s, readBodies[r.IntN(bodyPool)])
			}
			return mixedWrite(ctx, s, writeBodies[r.IntN(bodyPool)], win, seq.next())
		}
	}
}

// mixedRead is the whole request: decode, query, encode. Everything between the
// two timestamps is work a handler genuinely does.
func mixedRead(ctx context.Context, s store.Store, body []byte) error {
	var req wire.ReadRequest
	if err := wire.Decode(body, &req); err != nil {
		return err
	}

	w, err := s.OrderWithItems(ctx, req.OrderID)
	if err != nil {
		return err
	}

	resp := wire.ToOrderResponse(req.TraceID, w)
	out, err := wire.Encode(resp)
	if err != nil {
		return err
	}
	// The result is consumed rather than discarded. An unused encode is a
	// candidate for elimination, and while the compiler will not remove a
	// json.Marshal today, depending on that is depending on an implementation
	// detail of the optimiser.
	if len(out) == 0 {
		return fmt.Errorf("mixed: empty response body")
	}
	return nil
}

func mixedWrite(ctx context.Context, s store.Store, body []byte, win string, n int64) error {
	var req wire.WriteRequest
	if err := wire.Decode(body, &req); err != nil {
		return err
	}

	o := domain.NewOrder{
		CustomerID:        req.CustomerID,
		BillingAddressID:  req.BillingAddressID,
		ShippingAddressID: req.ShippingAddressID,
		OrderNo:           fmt.Sprintf("%s-%09d", win, n),
		Status:            domain.OrderStatusPending,
		PaymentStatus:     domain.PaymentStatusPending,
		CurrencyID:        domain.CurrencyUSD,
		PlacedAt:          keys.FixedNow,
		Items:             make([]domain.NewOrderItem, len(req.Items)),
	}
	var subtotal domain.Money
	for i, it := range req.Items {
		line := domain.Money(it.UnitPriceMinor * int64(it.Quantity))
		o.Items[i] = domain.NewOrderItem{
			VariantID: it.VariantID, ProductID: it.ProductID, Quantity: it.Quantity,
			UnitPrice: domain.Money(it.UnitPriceMinor), LineTotal: line,
			ReturnStatus: domain.ReturnStatusNone,
		}
		subtotal += line
	}
	o.Subtotal = subtotal
	o.Tax = subtotal * 18 / 100
	o.Shipping = 4900
	o.Total = o.Subtotal + o.Tax + o.Shipping

	id, err := s.PlaceOrder(ctx, o)
	if err != nil {
		return err
	}

	out, err := wire.Encode(wire.WriteResponse{
		TraceID: req.TraceID, OrderID: id, Status: "pending",
	})
	if err != nil {
		return err
	}
	if len(out) == 0 {
		return fmt.Errorf("mixed: empty response body")
	}
	return nil
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("suites: building a fixed request body: %v", err))
	}
	return b
}
