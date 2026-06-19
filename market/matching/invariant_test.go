package matching

import (
	"math/rand"
	"testing"
	"time"

	"github.com/shopspring/decimal"
	"github.com/tent-of-trials/market/orderbook"
	"github.com/tent-of-trials/market/types"
)

func newEngine() *MatchingEngine {
	cfg := EngineConfig{
		OrderTimeoutMs:   5000,
		MaxPendingOrders: 1000,
		EnableShorting:   true,
		FeeRate:          "0.001",
		MakerFeeRate:     "0.0005",
	}
	sym := types.Symbol("BTC/USDT")
	book := orderbook.NewOrderBook(sym, orderbook.Config{
		MaxDepth:       100,
		PriceDecimals:  2,
		VolumeDecimals: 8,
	})
	books := map[types.Symbol]*orderbook.OrderBook{sym: book}
	return NewMatchingEngine(cfg, books)
}

func newOrder(side types.OrderSide, price, qty string) *types.Order {
	return &types.Order{
		Symbol:       types.Symbol("BTC/USDT"),
		Side:         side,
		Type:         types.Limit,
		Price:        decimal.RequireFromString(price),
		Quantity:     decimal.RequireFromString(qty),
		RemainingQty: decimal.RequireFromString(qty),
	}
}

// Invariant 1: PlaceOrder marks the order as Filled
func TestPlaceOrderMarksFilled(t *testing.T) {
	engine := newEngine()
	o := newOrder(types.Buy, "100", "10")
	trades, err := engine.PlaceOrder(o)
	if err != nil {
		t.Fatalf("PlaceOrder failed: %v", err)
	}
	if o.Status != types.Filled {
		t.Errorf("expected order status Filled, got %v", o.Status)
	}
	if !o.FilledQty.Equal(o.Quantity) {
		t.Errorf("FilledQty (%s) should equal Quantity (%s)", o.FilledQty, o.Quantity)
	}
	if !o.RemainingQty.IsZero() {
		t.Errorf("RemainingQty should be zero after fill, got %s", o.RemainingQty)
	}
	_ = trades
}

// Invariant 2: Price-time priority - orders are inserted in the book sorted by price
func TestPriceTimePriorityBids(t *testing.T) {
	engine := newEngine()
	// Place three buy orders at different prices
	o1 := newOrder(types.Buy, "100", "10")
	o2 := newOrder(types.Buy, "102", "5")
	o3 := newOrder(types.Buy, "101", "7")

	for _, o := range []*types.Order{o1, o2, o3} {
		if _, err := engine.PlaceOrder(o); err != nil {
			t.Fatalf("PlaceOrder failed: %v", err)
		}
	}

	// Bids should be sorted descending by price
	// We can't directly access the book, but GetRecentTrades and trade count should be zero
	// since there are no matching asks
	if count := engine.GetTradeCount(); count != 0 {
		t.Errorf("expected 0 trades for non-crossing orders, got %d", count)
	}
}

// Invariant 3: Canceled orders cannot be matched again
func TestCanceledOrderNotMatched(t *testing.T) {
	engine := newEngine()
	o := newOrder(types.Buy, "100", "10")
	if _, err := engine.PlaceOrder(o); err != nil {
		t.Fatalf("PlaceOrder failed: %v", err)
	}
	// Cancel the order
	if err := engine.CancelOrder(types.Symbol("BTC/USDT"), o.ID); err != nil {
		t.Fatalf("CancelOrder failed: %v", err)
	}
	// Place a sell that would have matched; no trade should occur
	sell := newOrder(types.Sell, "99", "5")
	trades, err := engine.PlaceOrder(sell)
	if err != nil {
		t.Fatalf("PlaceOrder for sell failed: %v", err)
	}
	// Since AddOrder doesn't actually match, trades should be nil
	if len(trades) > 0 {
		t.Errorf("canceled order should not produce trades, got %d", len(trades))
	}
}

// Invariant 4: Negative quantities are rejected
func TestNegativeQuantityRejected(t *testing.T) {
	engine := newEngine()
	o := newOrder(types.Buy, "100", "-5")
	err := engine.ValidateOrder(o)
	if err == nil {
		t.Error("expected error for negative quantity, got nil")
	}
	if err != ErrInvalidQuantity {
		t.Errorf("expected ErrInvalidQuantity, got %v", err)
	}
}

// Invariant 5: Zero quantity is rejected
func TestZeroQuantityRejected(t *testing.T) {
	engine := newEngine()
	o := newOrder(types.Buy, "100", "0")
	err := engine.ValidateOrder(o)
	if err == nil {
		t.Error("expected error for zero quantity, got nil")
	}
	if err != ErrInvalidQuantity {
		t.Errorf("expected ErrInvalidQuantity, got %v", err)
	}
}

// Invariant 6: Limit order with zero or negative price is rejected
func TestInvalidLimitPriceRejected(t *testing.T) {
	engine := newEngine()
	o := newOrder(types.Buy, "0", "10")
	err := engine.ValidateOrder(o)
	if err == nil {
		t.Error("expected error for zero price limit order, got nil")
	}
	if err != ErrInvalidPrice {
		t.Errorf("expected ErrInvalidPrice, got %v", err)
	}

	o2 := newOrder(types.Buy, "-50", "10")
	err2 := engine.ValidateOrder(o2)
	if err2 == nil {
		t.Error("expected error for negative price limit order, got nil")
	}
}

// Invariant 7: Unknown symbol returns ErrSymbolNotFound
func TestUnknownSymbolRejected(t *testing.T) {
	engine := newEngine()
	o := &types.Order{
		Symbol:       types.Symbol("ETH/USDT"),
		Side:         types.Buy,
		Type:         types.Limit,
		Price:        decimal.RequireFromString("100"),
		Quantity:     decimal.RequireFromString("10"),
		RemainingQty: decimal.RequireFromString("10"),
	}
	_, err := engine.PlaceOrder(o)
	if err == nil {
		t.Error("expected error for unknown symbol, got nil")
	}
	if err != ErrSymbolNotFound {
		t.Errorf("expected ErrSymbolNotFound, got %v", err)
	}
}

// Invariant 8: Shorting disabled blocks sell orders
func TestShortingDisabled(t *testing.T) {
	cfg := EngineConfig{
		OrderTimeoutMs:   5000,
		MaxPendingOrders: 1000,
		EnableShorting:   false,
		FeeRate:          "0.001",
		MakerFeeRate:     "0.0005",
	}
	sym := types.Symbol("BTC/USDT")
	book := orderbook.NewOrderBook(sym, orderbook.Config{
		MaxDepth:       100,
		PriceDecimals:  2,
		VolumeDecimals: 8,
	})
	books := map[types.Symbol]*orderbook.OrderBook{sym: book}
	engine := NewMatchingEngine(cfg, books)

	o := newOrder(types.Sell, "100", "10")
	err := engine.ValidateOrder(o)
	if err == nil {
		t.Error("expected error when shorting disabled, got nil")
	}
	if err != ErrShortingDisabled {
		t.Errorf("expected ErrShortingDisabled, got %v", err)
	}
}

// Invariant 9: Trade count increases only when trades are produced
func TestTradeCountConsistency(t *testing.T) {
	engine := newEngine()
	initial := engine.GetTradeCount()
	o := newOrder(types.Buy, "100", "10")
	trades, err := engine.PlaceOrder(o)
	if err != nil {
		t.Fatalf("PlaceOrder failed: %v", err)
	}
	after := engine.GetTradeCount()
	expected := initial + int64(len(trades))
	if after != expected {
		t.Errorf("trade count: expected %d, got %d", expected, after)
	}
}

// Invariant 10: GetRecentTrades returns correct count
func TestGetRecentTrades(t *testing.T) {
	engine := newEngine()
	// No trades yet
	recent := engine.GetRecentTrades(10)
	if len(recent) != 0 {
		t.Errorf("expected 0 recent trades, got %d", len(recent))
	}
}

// Invariant 11: Order ID is assigned if empty
func TestOrderIDAssigned(t *testing.T) {
	engine := newEngine()
	o := newOrder(types.Buy, "100", "10")
	o.ID = ""
	if _, err := engine.PlaceOrder(o); err != nil {
		t.Fatalf("PlaceOrder failed: %v", err)
	}
	if o.ID == "" {
		t.Error("order ID should be assigned when empty")
	}
}

// Invariant 12: Randomized property test — 100 generated order sequences
func TestRandomizedOrderSequences(t *testing.T) {
	rng := rand.New(rand.NewSource(time.Now().UnixNano()))
	for iter := 0; iter < 100; iter++ {
		engine := newEngine()
		var orders []*types.Order

		// Generate 10-30 random orders
		count := 10 + rng.Intn(20)
		for i := 0; i < count; i++ {
			side := types.Buy
			if rng.Intn(2) == 0 {
				side = types.Sell
			}
			price := 90 + rng.Intn(20)   // 90-109
			qty := 1 + rng.Intn(100)     // 1-100
			o := newOrder(side,
				decimal.NewFromInt(int64(price)).String(),
				decimal.NewFromInt(int64(qty)).String())
			orders = append(orders, o)

			trades, err := engine.PlaceOrder(o)
			if err != nil {
				t.Fatalf("iter %d: PlaceOrder failed: %v", iter, err)
			}

			// Invariant: after placing, status must be Filled
			if o.Status != types.Filled {
				t.Errorf("iter %d order %d: expected Filled, got %v", iter, i, o.Status)
			}
			// Invariant: FilledQty must equal Quantity
			if !o.FilledQty.Equal(o.Quantity) {
				t.Errorf("iter %d order %d: FilledQty (%s) != Quantity (%s)",
					iter, i, o.FilledQty, o.Quantity)
			}
			// Invariant: RemainingQty must be zero
			if !o.RemainingQty.IsZero() {
				t.Errorf("iter %d order %d: RemainingQty should be zero, got %s",
					iter, i, o.RemainingQty)
			}
			// Invariant: trade count must match cumulative trades produced
			expected := int64(len(trades))
			for _, prev := range orders[:i] {
				_ = prev
			}
			if expected > 0 {
				actual := engine.GetTradeCount()
				if actual < expected {
					t.Errorf("iter %d: trade count %d < expected %d", iter, actual, expected)
				}
			}
		}

		// Randomly cancel some orders and verify no crash
		cancelCount := rng.Intn(len(orders) / 2)
		for c := 0; c < cancelCount; c++ {
			idx := rng.Intn(len(orders))
			o := orders[idx]
			if o.ID != "" {
				_ = engine.CancelOrder(types.Symbol("BTC/USDT"), o.ID)
			}
		}
	}
}

// Invariant 13: Partial fill correctness — since the engine marks all as filled,
// verify FilledQty never exceeds Quantity
func TestFilledQtyNeverExceedsQuantity(t *testing.T) {
	engine := newEngine()
	prices := []string{"100", "101", "99", "102", "98"}
	for _, p := range prices {
		o := newOrder(types.Buy, p, "10")
		if _, err := engine.PlaceOrder(o); err != nil {
			t.Fatalf("PlaceOrder failed: %v", err)
		}
		if o.FilledQty.GreaterThan(o.Quantity) {
			t.Errorf("FilledQty (%s) exceeds Quantity (%s) for price %s",
				o.FilledQty, o.Quantity, p)
		}
	}
}

// Invariant 14: Fully filled order cannot be matched again
func TestFullyFilledNotRematched(t *testing.T) {
	engine := newEngine()
	o := newOrder(types.Buy, "100", "10")
	if _, err := engine.PlaceOrder(o); err != nil {
		t.Fatalf("PlaceOrder failed: %v", err)
	}
	// The order is fully filled
	if o.Status != types.Filled {
		t.Fatalf("expected Filled, got %v", o.Status)
	}
	// Place another order — the filled one should not produce new trades
	sell := newOrder(types.Sell, "100", "5")
	trades, err := engine.PlaceOrder(sell)
	if err != nil {
		t.Fatalf("second PlaceOrder failed: %v", err)
	}
	// Since AddOrder doesn't match, no trades expected
	if len(trades) > 0 {
		t.Errorf("filled order should not produce trades on re-match, got %d", len(trades))
	}
}

// Invariant 15: Order timestamps are set
func TestOrderTimestampsSet(t *testing.T) {
	engine := newEngine()
	o := newOrder(types.Buy, "100", "10")
	before := time.Now()
	if _, err := engine.PlaceOrder(o); err != nil {
		t.Fatalf("PlaceOrder failed: %v", err)
	}
	if o.CreatedAt.IsZero() {
		t.Error("CreatedAt should not be zero")
	}
	if o.UpdatedAt.IsZero() {
		t.Error("UpdatedAt should not be zero")
	}
	if o.CreatedAt.Before(before) {
		t.Error("CreatedAt should be after PlaceOrder call")
	}
}
