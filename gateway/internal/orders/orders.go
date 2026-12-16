// Package orders は注文を返す API。在庫は Python の inventory サービスに問い合わせる。
package orders

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

// Order は注文1件。
type Order struct {
	ID  string `json:"id"`
	SKU string `json:"sku"`
	Qty int    `json:"qty"`
}

// 例として固定の注文を持つ。o-3 は在庫サービスにない商品、o-4 は在庫サービスで遅い商品。
var orders = map[string]Order{
	"o-1": {ID: "o-1", SKU: "SKU-APPLE", Qty: 3},
	"o-2": {ID: "o-2", SKU: "SKU-BANANA", Qty: 12},
	"o-3": {ID: "o-3", SKU: "SKU-UNKNOWN", Qty: 1},
	"o-4": {ID: "o-4", SKU: "SKU-SLOW", Qty: 2},
}

// Response は GET /orders/{id} の返り値。
type Response struct {
	Order     Order  `json:"order"`
	InStock   int    `json:"in_stock"`
	Available bool   `json:"available"`
	TraceID   string `json:"trace_id"`
}

// Handler は注文 API の本体。
type Handler struct {
	InventoryURL string
	Client       *http.Client
	Tracer       trace.Tracer
	Logger       *slog.Logger
	lookups      metric.Int64Counter
}

// NewHandler は Handler を作る。client には otelhttp.NewTransport を使ったものを渡す。
func NewHandler(inventoryURL string, client *http.Client, tp trace.TracerProvider, mp metric.MeterProvider, logger *slog.Logger) (*Handler, error) {
	lookups, err := mp.Meter("gateway/orders").Int64Counter("orders.lookups",
		metric.WithDescription("注文を調べた回数"),
		metric.WithUnit("{lookup}"))
	if err != nil {
		return nil, err
	}
	return &Handler{
		InventoryURL: inventoryURL,
		Client:       client,
		Tracer:       tp.Tracer("gateway/orders"),
		Logger:       logger,
		lookups:      lookups,
	}, nil
}

var errNotFound = errors.New("not found")

// ServeHTTP は GET /orders/{id} を処理する。
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := r.PathValue("id")

	order, err := h.loadOrder(ctx, id)
	if err != nil {
		h.lookups.Add(ctx, 1, metric.WithAttributes(attribute.String("result", "order_not_found")))
		h.Logger.WarnContext(ctx, "order_not_found", "order_id", id)
		http.Error(w, "order not found", http.StatusNotFound)
		return
	}

	stock, err := h.fetchStock(ctx, order.SKU)
	if err != nil {
		h.lookups.Add(ctx, 1, metric.WithAttributes(attribute.String("result", "inventory_error")))
		h.Logger.ErrorContext(ctx, "inventory_failed", "order_id", id, "sku", order.SKU, "error", err.Error())
		http.Error(w, "inventory unavailable", http.StatusBadGateway)
		return
	}

	h.lookups.Add(ctx, 1, metric.WithAttributes(attribute.String("result", "ok")))
	h.Logger.InfoContext(ctx, "order_found", "order_id", id, "sku", order.SKU, "in_stock", stock)

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(Response{
		Order:     order,
		InStock:   stock,
		Available: stock >= order.Qty,
		TraceID:   trace.SpanContextFromContext(ctx).TraceID().String(),
	})
}

// loadOrder は手動計装の例。自分でスパンを始めて、終わりに閉じる。
func (h *Handler) loadOrder(ctx context.Context, id string) (Order, error) {
	_, span := h.Tracer.Start(ctx, "load order", trace.WithAttributes(attribute.String("order.id", id)))
	defer span.End()

	order, ok := orders[id]
	if !ok {
		span.SetStatus(codes.Error, "order not found")
		return Order{}, errNotFound
	}
	span.SetAttributes(attribute.String("order.sku", order.SKU))
	return order, nil
}

// fetchStock は在庫サービスを呼ぶ。h.Client が traceparent ヘッダーを自動で付ける。
func (h *Handler) fetchStock(ctx context.Context, sku string) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.InventoryURL+"/stock/"+sku, nil)
	if err != nil {
		return 0, err
	}
	resp, err := h.Client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("inventory returned %d", resp.StatusCode)
	}
	var body struct {
		InStock int `json:"in_stock"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return 0, err
	}
	return body.InStock, nil
}
