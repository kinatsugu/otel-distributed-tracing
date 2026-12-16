# 書き方早見表

同じことを Go と Python でどう書くかを、操作ごとに並べた表です。比較の結果や理由は [README](../README.md) にあります。

ここに載せたコードは、このリポジトリの gateway（Go）と inventory（Python）で実際に動かし、テストで確かめているものです。

## 一覧

| やりたいこと | Go | Python |
|---|---|---|
| 入れるパッケージ | `go.opentelemetry.io/otel`、`otel/sdk`、`otel/exporters/otlp/...`、`contrib/.../otelhttp` | `opentelemetry-sdk`、`opentelemetry-exporter-otlp-proto-grpc`、`opentelemetry-instrumentation-fastapi` |
| Tracer を用意する | `tracer := tp.Tracer("gateway/orders")` | `tracer = tracer_provider.get_tracer("inventory")` |
| スパンを始めて閉じる | `ctx, span := tracer.Start(ctx, "load order")` と `defer span.End()` | `with tracer.start_as_current_span("query stock") as span:` |
| スパンに属性を付ける | `span.SetAttributes(attribute.String("order.sku", sku))` | `span.set_attribute("stock.sku", sku)` |
| スパンをエラーにする | `span.SetStatus(codes.Error, "order not found")` | `span.set_status(Status(StatusCode.ERROR, "sku not found"))` |
| いまのトレース ID を取る | `trace.SpanContextFromContext(ctx).TraceID().String()` | `format(trace.get_current_span().get_span_context().trace_id, "032x")` |
| HTTP サーバーを計装する | `otelhttp.NewHandler(mux, "gateway")` | `FastAPIInstrumentor.instrument_app(app)` |
| HTTP クライアントを計装する | `&http.Client{Transport: otelhttp.NewTransport(http.DefaultTransport)}` | （このリポジトリでは使っていない） |
| サンプリングの割合を決める | `sdktrace.ParentBased(sdktrace.TraceIDRatioBased(0.1))` | `ParentBased(TraceIdRatioBased(0.1))` |
| カウンターを作って足す | `c, _ := meter.Int64Counter("orders.lookups")` と `c.Add(ctx, 1)` | `c = meter.create_counter("stock.queries")` と `c.add(1)` |
| ログに trace_id を付ける | slog のハンドラーを包む | structlog に処理を1つ足す |
| テストでスパンを確かめる | `tracetest.NewInMemoryExporter()` | `InMemorySpanExporter()` |
| テストでメトリクスを確かめる | `sdkmetric.NewManualReader()` | `InMemoryMetricReader()` |
| 送り先を決める | 環境変数 `OTEL_EXPORTER_OTLP_ENDPOINT` | 環境変数 `OTEL_EXPORTER_OTLP_ENDPOINT` |

## 1. 初期化

プログラムの最初に1回だけ書く設定です。トレースとメトリクスを Collector に送る準備をします。

### Go

[gateway/internal/telemetry/telemetry.go](../gateway/internal/telemetry/telemetry.go)

```go
res, _ := resource.Merge(resource.Default(), resource.NewWithAttributes(
	semconv.SchemaURL,
	semconv.ServiceName("gateway"),
))

traceExporter, _ := otlptracegrpc.New(ctx)
tp := sdktrace.NewTracerProvider(
	sdktrace.WithResource(res),
	sdktrace.WithBatcher(traceExporter),
	sdktrace.WithSampler(sdktrace.ParentBased(sdktrace.TraceIDRatioBased(1))),
)

metricExporter, _ := otlpmetricgrpc.New(ctx)
mp := sdkmetric.NewMeterProvider(
	sdkmetric.WithResource(res),
	sdkmetric.WithReader(sdkmetric.NewPeriodicReader(metricExporter)),
)

otel.SetTracerProvider(tp)
otel.SetMeterProvider(mp)
otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
	propagation.TraceContext{}, propagation.Baggage{},
))

// 終了時に、たまっているデータを送り切る
defer tp.Shutdown(context.Background())
defer mp.Shutdown(context.Background())
```

Go では `otel.SetTextMapPropagator` を呼ばないと、`traceparent` ヘッダーが付きません。初期状態では何もしない設定になっているからです。

### Python

[inventory/src/inventory/telemetry.py](../inventory/src/inventory/telemetry.py)

```python
resource = Resource.create({"service.name": "inventory"})

tracer_provider = TracerProvider(
    resource=resource, sampler=ParentBased(TraceIdRatioBased(1.0))
)
tracer_provider.add_span_processor(BatchSpanProcessor(OTLPSpanExporter()))

reader = PeriodicExportingMetricReader(OTLPMetricExporter())
meter_provider = MeterProvider(resource=resource, metric_readers=[reader])
```

Python は初期状態で W3C Trace Context を使うので、Go の `SetTextMapPropagator` に当たる設定はいりません。

## 2. HTTP の出入りを計装する

### Go

```go
// サーバー: 届いた traceparent を読み、リクエストごとにスパンを作る
srv := &http.Server{Handler: otelhttp.NewHandler(mux, "gateway")}

// クライアント: 呼び出しごとにスパンを作り、traceparent を付けて送る
client := &http.Client{Transport: otelhttp.NewTransport(http.DefaultTransport)}

// context を渡してリクエストを作る。渡さないとトレースが途切れる
req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
resp, err := client.Do(req)
```

`http.ServeMux` のパターン（`GET /orders/{id}`）を使うと、otelhttp はそれをスパン名にします。

### Python

```python
FastAPIInstrumentor.instrument_app(
    app,
    tracer_provider=tracer_provider,
    meter_provider=meter_provider,
    excluded_urls="healthz",          # ヘルスチェックは記録しない
    exclude_spans=["receive", "send"],  # 送受信ごとの細かいスパンを省く
)
```

メトリクス名を Go とそろえるには、環境変数 `OTEL_SEMCONV_STABILITY_OPT_IN=http` を指定します。

## 3. 自分でスパンを作る

### Go

```go
ctx, span := tracer.Start(ctx, "load order",
	trace.WithAttributes(attribute.String("order.id", id)))
defer span.End()

if !ok {
	span.SetStatus(codes.Error, "order not found")
	return errNotFound
}
```

`tracer.Start` が返す `ctx` を、その先の処理に渡します。渡すと、その先で作るスパンが `load order` の子になります。

### Python

```python
with tracer.start_as_current_span("query stock") as span:
    span.set_attribute("stock.sku", sku)
    row = db.execute("SELECT qty FROM stock WHERE sku = ?", (sku,)).fetchone()
    if row is None:
        span.set_status(Status(StatusCode.ERROR, "sku not found"))
```

Python は `with` の中にいる間、このスパンが「いまのスパン」になります。context を手で渡す必要はありません。

## 4. ログに trace_id を付ける

### Go（slog）

[gateway/internal/logging/handler.go](../gateway/internal/logging/handler.go)

```go
type TraceHandler struct{ slog.Handler }

func (h TraceHandler) Handle(ctx context.Context, r slog.Record) error {
	if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
		r.AddAttrs(
			slog.String("trace_id", sc.TraceID().String()),
			slog.String("span_id", sc.SpanID().String()),
		)
	}
	return h.Handler.Handle(ctx, r)
}

logger := slog.New(TraceHandler{slog.NewJSONHandler(os.Stdout, nil)})
logger.InfoContext(ctx, "order_found", "order_id", id) // ctx を渡す
```

`WithAttrs` と `WithGroup` も包み直さないと、`logger.With(...)` を呼んだ時点で TraceHandler が外れます。全体はリンク先のファイルにあります。

### Python（structlog）

[inventory/src/inventory/logs.py](../inventory/src/inventory/logs.py)

```python
def add_trace_ids(_logger, _method, event_dict):
    ctx = trace.get_current_span().get_span_context()
    if ctx.is_valid:
        event_dict["trace_id"] = format(ctx.trace_id, "032x")
        event_dict["span_id"] = format(ctx.span_id, "016x")
    return event_dict

structlog.configure(processors=[
    structlog.processors.add_log_level,
    add_trace_ids,
    structlog.processors.JSONRenderer(),
])
```

Go と同じ形にするため、ID は16進数の文字列（トレース ID は32文字、スパン ID は16文字）にしています。

## 5. テストでスパンを確かめる

送り先をメモリに置き換えると、作られたスパンを直接確かめられます。

### Go

```go
spans := tracetest.NewInMemoryExporter()
tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(spans))

// ... tp を使ってリクエストを処理する ...

for _, s := range spans.GetSpans() {
	fmt.Println(s.Name, s.SpanContext.TraceID(), s.Parent.SpanID())
}
```

### Python

```python
spans = InMemorySpanExporter()
tracer_provider = TracerProvider()
tracer_provider.add_span_processor(SimpleSpanProcessor(spans))

# ... tracer_provider を使ってリクエストを処理する ...

for s in spans.get_finished_spans():
    print(s.name, format(s.context.trace_id, "032x"), s.parent)
```

テストでは、送信をまとめて行う `WithBatcher` や `BatchSpanProcessor` ではなく、すぐに渡す `WithSyncer` や `SimpleSpanProcessor` を使います。まとめて送る方を使うと、テストで確かめる時点でまだスパンが届いていないことがあります。
