package orders_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/kinatsugu/otel-distributed-tracing/gateway/internal/logging"
	"github.com/kinatsugu/otel-distributed-tracing/gateway/internal/orders"
	"github.com/kinatsugu/otel-distributed-tracing/gateway/internal/telemetry"
)

// env はテスト用の計装一式。送り先の代わりにメモリへ記録する。
type env struct {
	spans    *tracetest.InMemoryExporter
	metrics  *sdkmetric.ManualReader
	logs     *bytes.Buffer
	gateway  http.Handler
	received *http.Header // 在庫サービスに届いたヘッダー
}

func newEnv(t *testing.T, ratio float64, stockStatus int) *env {
	t.Helper()
	e := &env{spans: tracetest.NewInMemoryExporter(), metrics: sdkmetric.NewManualReader(), logs: &bytes.Buffer{}}

	// 在庫サービスの代わり。届いたヘッダーを覚えておく。
	inventory := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := r.Header.Clone()
		e.received = &h
		w.WriteHeader(stockStatus)
		_, _ = w.Write([]byte(`{"sku":"SKU-APPLE","in_stock":5}`))
	}))
	t.Cleanup(inventory.Close)

	tp := sdktrace.NewTracerProvider(
		sdktrace.WithSyncer(e.spans),
		sdktrace.WithSampler(telemetry.NewSampler(ratio)),
	)
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(e.metrics))
	prop := telemetry.NewPropagator()

	client := &http.Client{Transport: otelhttp.NewTransport(http.DefaultTransport,
		otelhttp.WithTracerProvider(tp), otelhttp.WithMeterProvider(mp), otelhttp.WithPropagators(prop))}
	h, err := orders.NewHandler(inventory.URL, client, tp, mp, logging.New(e.logs, "gateway"))
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("GET /orders/{id}", h)
	e.gateway = otelhttp.NewHandler(mux, "gateway",
		otelhttp.WithTracerProvider(tp), otelhttp.WithMeterProvider(mp), otelhttp.WithPropagators(prop))
	return e
}

func (e *env) get(t *testing.T, path string, header http.Header) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	for k, v := range header {
		req.Header[k] = v
	}
	rec := httptest.NewRecorder()
	e.gateway.ServeHTTP(rec, req)
	return rec
}

// 1つのリクエストで作られたスパンが、すべて同じトレース ID を持ち、親子でつながること。
func TestSpansShareOneTrace(t *testing.T) {
	e := newEnv(t, 1, http.StatusOK)

	rec := e.get(t, "/orders/o-1", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body)
	}

	spans := e.spans.GetSpans()
	if len(spans) != 3 {
		t.Fatalf("spans = %d, want 3 (server, load order, client)", len(spans))
	}
	byName := map[string]tracetest.SpanStub{}
	for _, s := range spans {
		byName[s.Name] = s
		if s.SpanContext.TraceID() != spans[0].SpanContext.TraceID() {
			t.Errorf("span %q has a different trace id", s.Name)
		}
	}
	server, load, client := byName["GET /orders/{id}"], byName["load order"], byName["GET"]
	if !server.SpanContext.IsValid() || !load.SpanContext.IsValid() || !client.SpanContext.IsValid() {
		t.Fatalf("unexpected span names: %v", names(spans))
	}
	if load.Parent.SpanID() != server.SpanContext.SpanID() || client.Parent.SpanID() != server.SpanContext.SpanID() {
		t.Errorf("load order と GET はサーバー側スパンの子であるべき")
	}

	var body orders.Response
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.TraceID != server.SpanContext.TraceID().String() {
		t.Errorf("response trace_id = %s, want %s", body.TraceID, server.SpanContext.TraceID())
	}
}

// 在庫サービスへの呼び出しに traceparent ヘッダーが付き、
// その中身がクライアント側スパンを指していること。
func TestTraceparentIsSentDownstream(t *testing.T) {
	e := newEnv(t, 1, http.StatusOK)
	e.get(t, "/orders/o-1", nil)

	got := e.received.Get("traceparent")
	var client tracetest.SpanStub
	for _, s := range e.spans.GetSpans() {
		if s.SpanKind == trace.SpanKindClient {
			client = s
		}
	}
	want := "00-" + client.SpanContext.TraceID().String() + "-" + client.SpanContext.SpanID().String() + "-01"
	if got != want {
		t.Errorf("traceparent = %q, want %q", got, want)
	}
}

// 上流から traceparent が届いたら、そのトレースの続きとしてスパンを作ること。
func TestContinuesIncomingTrace(t *testing.T) {
	e := newEnv(t, 1, http.StatusOK)
	const upstream = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"

	e.get(t, "/orders/o-1", http.Header{"Traceparent": {upstream}})

	for _, s := range e.spans.GetSpans() {
		if s.SpanContext.TraceID().String() != "4bf92f3577b34da6a3ce929d0e0e4736" {
			t.Errorf("span %q did not continue the incoming trace", s.Name)
		}
	}
}

// サンプリング: 自分が起点のときは割合に従い、上流の判断があればそれに従うこと。
func TestSamplingFollowsParent(t *testing.T) {
	tests := []struct {
		name        string
		ratio       float64
		traceparent string
		wantSpans   bool
		wantFlag    string
	}{
		{"起点で割合1なら記録する", 1, "", true, "01"},
		{"起点で割合0なら記録しない", 0, "", false, "00"},
		{"上流が記録するなら割合0でも記録する", 0, "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01", true, "01"},
		{"上流が記録しないなら割合1でも記録しない", 1, "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-00", false, "00"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t, tt.ratio, http.StatusOK)
			header := http.Header{}
			if tt.traceparent != "" {
				header.Set("Traceparent", tt.traceparent)
			}
			e.get(t, "/orders/o-1", header)

			if got := len(e.spans.GetSpans()) > 0; got != tt.wantSpans {
				t.Errorf("recorded = %v, want %v", got, tt.wantSpans)
			}
			// 記録しないときも traceparent は下流に送られ、末尾のフラグで「記録しない」と伝える。
			tp := e.received.Get("traceparent")
			if !strings.HasSuffix(tp, "-"+tt.wantFlag) {
				t.Errorf("traceparent = %q, want flag %s", tp, tt.wantFlag)
			}
		})
	}
}

// ログに trace_id と span_id が入り、スパンの ID と一致すること。
func TestLogsCarryTraceID(t *testing.T) {
	e := newEnv(t, 1, http.StatusOK)
	e.get(t, "/orders/o-1", nil)

	var entry map[string]any
	if err := json.Unmarshal(e.logs.Bytes(), &entry); err != nil {
		t.Fatalf("log is not JSON: %s", e.logs)
	}
	var server tracetest.SpanStub
	for _, s := range e.spans.GetSpans() {
		if s.SpanKind == trace.SpanKindServer {
			server = s
		}
	}
	if entry["msg"] != "order_found" {
		t.Errorf("msg = %v", entry["msg"])
	}
	if entry["trace_id"] != server.SpanContext.TraceID().String() {
		t.Errorf("trace_id = %v, want %s", entry["trace_id"], server.SpanContext.TraceID())
	}
	if entry["span_id"] != server.SpanContext.SpanID().String() {
		t.Errorf("span_id = %v, want %s", entry["span_id"], server.SpanContext.SpanID())
	}
}

// 在庫サービスが失敗したら 502 を返し、クライアント側スパンがエラーになること。
func TestInventoryErrorIsRecorded(t *testing.T) {
	e := newEnv(t, 1, http.StatusInternalServerError)
	rec := e.get(t, "/orders/o-1", nil)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d", rec.Code)
	}
	for _, s := range e.spans.GetSpans() {
		if s.SpanKind == trace.SpanKindClient && s.Status.Code.String() != "Error" {
			t.Errorf("client span status = %v, want Error", s.Status.Code)
		}
	}
}

// 注文を調べた回数が、結果ごとにカウンターに記録されること。
func TestLookupCounter(t *testing.T) {
	e := newEnv(t, 1, http.StatusOK)
	e.get(t, "/orders/o-1", nil)
	e.get(t, "/orders/o-1", nil)
	e.get(t, "/orders/nope", nil)

	var rm metricdata.ResourceMetrics
	if err := e.metrics.Collect(t.Context(), &rm); err != nil {
		t.Fatal(err)
	}
	counts := map[string]int64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != "orders.lookups" {
				continue
			}
			for _, dp := range m.Data.(metricdata.Sum[int64]).DataPoints {
				v, _ := dp.Attributes.Value("result")
				counts[v.AsString()] = dp.Value
			}
		}
	}
	if counts["ok"] != 2 || counts["order_not_found"] != 1 {
		t.Errorf("counts = %v", counts)
	}
}

func names(spans tracetest.SpanStubs) []string {
	var out []string
	for _, s := range spans {
		out = append(out, s.Name)
	}
	return out
}
