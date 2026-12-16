package orders_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"

	"github.com/kinatsugu/otel-distributed-tracing/gateway/internal/logging"
	"github.com/kinatsugu/otel-distributed-tracing/gateway/internal/orders"
	"github.com/kinatsugu/otel-distributed-tracing/gateway/internal/telemetry"
)

// fakeInventory はネットワークを通さずに在庫の返事をする。
// 計装そのものにかかる時間だけを測るため、通信の時間を除く。
type fakeInventory struct{}

func (fakeInventory) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"sku":"SKU-APPLE","in_stock":5}`)),
	}, nil
}

// discardExporter はスパンを受け取って捨てる。送信の時間を除くため。
type discardExporter struct{}

func (discardExporter) ExportSpans(context.Context, []sdktrace.ReadOnlySpan) error { return nil }
func (discardExporter) Shutdown(context.Context) error                             { return nil }

func benchHandler(b *testing.B, h http.Handler) {
	b.Helper()
	b.ReportAllocs()
	for b.Loop() {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/orders/o-1", nil))
		if rec.Code != http.StatusOK {
			b.Fatalf("status = %d", rec.Code)
		}
	}
}

func build(b *testing.B, tp trace.TracerProvider, instrumented bool) http.Handler {
	b.Helper()
	logger := logging.New(io.Discard, "gateway")
	var transport http.RoundTripper = fakeInventory{}
	if instrumented {
		mp := sdkmetric.NewMeterProvider()
		b.Cleanup(func() { _ = mp.Shutdown(context.Background()) })
		prop := telemetry.NewPropagator()
		transport = otelhttp.NewTransport(transport, otelhttp.WithTracerProvider(tp),
			otelhttp.WithMeterProvider(mp), otelhttp.WithPropagators(prop))
		h, err := orders.NewHandler("http://inventory", &http.Client{Transport: transport}, tp, mp, logger)
		if err != nil {
			b.Fatal(err)
		}
		mux := http.NewServeMux()
		mux.Handle("GET /orders/{id}", h)
		return otelhttp.NewHandler(mux, "gateway", otelhttp.WithTracerProvider(tp),
			otelhttp.WithMeterProvider(mp), otelhttp.WithPropagators(prop))
	}
	h, err := orders.NewHandler("http://inventory", &http.Client{Transport: transport}, tp, metricnoop.NewMeterProvider(), logger)
	if err != nil {
		b.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("GET /orders/{id}", h)
	return mux
}

// 計装なし（何もしない TracerProvider）。比べる基準。
func BenchmarkNoInstrumentation(b *testing.B) {
	benchHandler(b, build(b, tracenoop.NewTracerProvider(), false))
}

// 計装ありで、サンプリングで記録しない（割合0）場合。
func BenchmarkInstrumentedNotSampled(b *testing.B) {
	tp := sdktrace.NewTracerProvider(sdktrace.WithSampler(telemetry.NewSampler(0)))
	b.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
	benchHandler(b, build(b, tp, true))
}

// 計装ありで、すべて記録する（割合1）場合。送信はバッチで行い、送り先で捨てる。
func BenchmarkInstrumentedSampled(b *testing.B) {
	tp := sdktrace.NewTracerProvider(sdktrace.WithSampler(telemetry.NewSampler(1)),
		sdktrace.WithBatcher(discardExporter{}))
	b.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
	benchHandler(b, build(b, tp, true))
}
