# otel-distributed-tracing

Go と Python の2つのサービスをまたぐリクエストを、OpenTelemetry で1本のトレースとして追いかける検証リポジトリです。

| 部品 | 役割 | 検証したバージョン |
|---|---|---|
| gateway（Go） | 注文を返す API。在庫を inventory に問い合わせる | Go 1.26 / OpenTelemetry Go 1.48.0 / otelhttp 0.73.0 |
| inventory（Python） | 在庫を返す API | Python 3.13 / FastAPI 0.168.1 / OpenTelemetry Python 1.46.1 / structlog 26.1.0 |
| [OpenTelemetry Collector](https://opentelemetry.io/docs/collector/) | 2つのサービスからデータを受け取り、保存先に振り分ける | contrib 0.167.0 |
| [Jaeger](https://www.jaegertracing.io/) | トレースを保存して画面に表示する | 2.23.0 |
| [Prometheus](https://prometheus.io/) | メトリクスを保存してグラフにする | 3.9.1 |

Go と Python でそれぞれどう書くかだけをすぐ見たいときは、[書き方早見表](docs/cheatsheet.md) を見てください。

## OpenTelemetry とは

サービスが1つだけなら、遅いリクエストの原因はそのサービスのログを読めば分かります。サービスが2つ、3つと増えると、こうはいきません。「注文 API が遅い」とき、遅いのは注文 API 自身なのか、その先で呼んでいる在庫 API なのかを、別々のログを見比べて探すことになります。

OpenTelemetry はこの調査に必要なデータの形と受け渡し方を決めた共通の規格です。扱うデータは3種類あります。

| 種類 | 何が分かるか | 例 |
|---|---|---|
| トレース | 1つのリクエストが、どのサービスのどの処理を、何ミリ秒かけて通ったか | 注文 API 4.5ms のうち、在庫 API が 2.4ms |
| メトリクス | 数や時間を集計した値の、時間ごとの変化 | 1分あたりのリクエスト数、応答時間の分布 |
| ログ | その時点で起きたことの記録 | 「在庫が見つからなかった」 |

トレースは「スパン」の集まりです。スパンは「在庫 API を呼ぶ」「データベースを引く」のような処理1つ分の記録で、開始時刻、かかった時間、親のスパンを持ちます。親子をたどると、リクエスト全体が木の形で見えます。

規格が共通なので、Go で書いたサービスと Python で書いたサービスのスパンを、1本のトレースとしてつなげられます。保存先（Jaeger、Datadog、Grafana Tempo など）を後から替えても、アプリのコードは変えずに済みます。

## 構成

```mermaid
flowchart LR
    user((利用者)) -->|GET /orders/o-1| gateway[gateway<br/>Go]
    gateway -->|GET /stock/SKU-APPLE<br/>traceparent ヘッダー付き| inventory[inventory<br/>Python]
    gateway -->|OTLP| collector[OpenTelemetry<br/>Collector]
    inventory -->|OTLP| collector
    collector -->|トレース| jaeger[(Jaeger)]
    prometheus[(Prometheus)] -->|メトリクスを取りに行く| collector
```

サービスは Collector の場所だけを知っています。保存先を増やしたり替えたりするときは、[otel-collector/config.yaml](otel-collector/config.yaml) を書き換えるだけで済みます。

## 動かし方

Docker が入っていれば、次の2行で全体が起動します。

```bash
docker compose up -d --build --wait
curl localhost:8080/orders/o-1
```

```json
{"order":{"id":"o-1","sku":"SKU-APPLE","qty":3},"in_stock":40,"available":true,"trace_id":"b380c9621e70e845acbd157e346e0e50"}
```

返ってきた `trace_id` を Jaeger の画面（<http://localhost:16686>）の検索欄に貼ると、そのリクエストのトレースが開きます。[scripts/e2e.sh](scripts/e2e.sh) を実行すると、同じ内容を Jaeger の API から取り出して表示します。

```text
  gateway    GET /orders/{id}   4476µs
  gateway    load order            2µs
  gateway    GET                4336µs
  inventory  GET /stock/{sku}   2361µs
  inventory  query stock         156µs
```

Go の gateway が受けたリクエスト（`GET /orders/{id}`）の中で、Python の inventory への呼び出し（`GET`）が 4.3ms のほとんどを占めていることが分かります。

ほかの注文を指定すると、別の場面を見られます。

| リクエスト | 起きること | トレースで見えること |
|---|---|---|
| `/orders/o-1`、`/orders/o-2` | 正常 | 5つのスパンがつながる |
| `/orders/o-3` | 在庫サービスに商品がなく、502 を返す | inventory の `query stock` と gateway の `GET` がエラーになる |
| `/orders/o-4` | 在庫サービスがわざと 0.3 秒待つ | `query stock` だけが長い |
| `/orders/nope` | 注文がなく、404 を返す | gateway の `load order` がエラーになり、inventory は呼ばれない |

止めるときは `docker compose down -v` です。

## 結論

- **言語をまたいでトレースをつなぐのに、自分で書くコードはほとんどいりません。** Go は otelhttp、Python は FastAPI 用の計装ライブラリが、HTTP ヘッダー（`traceparent`）でトレース ID の受け渡しをします。どちらも同じ規格（W3C Trace Context）に従っているので、設定を合わせる必要もありませんでした。
- **ログとトレースをつなぐのは簡単です。** ログを書くときに、いま動いているスパンから trace_id と span_id を取り出して足すだけです。Go の slog は約 20 行、Python の structlog は約 10 行でした。
- **Go と Python でメトリクスの名前がそろわないことがあります。** Python の計装は初期設定のままだと古い名前（`http.server.duration`、単位はミリ秒）で出し、Go は新しい名前（`http.server.request.duration`、単位は秒）で出します。Python 側に環境変数 `OTEL_SEMCONV_STABILITY_OPT_IN=http` を指定すると、Go と同じ新しい名前にそろいました。
- **計装にかかる時間は1リクエストあたり Go で約 23 µs、Python で約 360 µs でした。** ネットワークやデータベースの時間（ふつうは数ミリ秒）と比べると小さい値です。サンプリングで記録しない設定にしても、0にはなりませんでした。

## AWS のサービスとの使い分け

AWS にはトレースを見る [X-Ray](https://docs.aws.amazon.com/xray/latest/devguide/aws-xray.html) と、メトリクスやログを見る [CloudWatch](https://docs.aws.amazon.com/AmazonCloudWatch/latest/monitoring/WhatIsCloudWatch.html) があります。「AWS を使っているなら、OpenTelemetry はいらないのでは」と思うかもしれません。

実際には、この2つは役割が違うので、両方を組み合わせて使います。

| | 担当すること | このリポジトリでの例 |
|---|---|---|
| OpenTelemetry | アプリの中で、トレース・メトリクス・ログを記録して送る | otelhttp、FastAPI の計装、手動のスパン |
| X-Ray / CloudWatch | 送られたデータを保存して、画面で見せる | Jaeger、Prometheus |

つまり OpenTelemetry は「記録の書き方」の規格で、X-Ray や CloudWatch は「保存先」です。このリポジトリの Jaeger と Prometheus を X-Ray と CloudWatch に置き換えても、アプリのコードは変わりません。変えるのは Collector の送り先の設定だけです。

AWS 自身も OpenTelemetry に寄せています。

- X-Ray 専用の SDK とデーモンは 2026年2月25日から保守モード（重大な不具合とセキュリティの修正だけ）に入り、2027年2月25日にサポートが終わります。AWS は代わりに OpenTelemetry を使うよう案内しています（[AWS の発表](https://aws.amazon.com/blogs/mt/announcing-aws-x-ray-sdks-daemon-end-of-support-and-opentelemetry-migration)）。
- AWS は OpenTelemetry の配布版 [ADOT（AWS Distro for OpenTelemetry）](https://aws-otel.github.io/) を出しています。中身は OpenTelemetry に、AWS 向けの設定や部品を足したものです。
- X-Ray と CloudWatch は OpenTelemetry の送信形式（OTLP）をそのまま受け取れます（[CloudWatch の OTLP エンドポイント](https://docs.aws.amazon.com/AmazonCloudWatch/latest/monitoring/CloudWatch-OTLPEndpoint.html)）。

### どちらを選ぶか

| 場面 | 選び方 |
|---|---|
| AWS だけで動かし、保存先も X-Ray と CloudWatch でよい | 記録は OpenTelemetry（ADOT）で書き、保存先を X-Ray と CloudWatch にする |
| 保存先を Datadog や Grafana などに替えるかもしれない | OpenTelemetry で書いておけば、Collector の設定を替えるだけで移れる |
| AWS 以外（オンプレミスや別のクラウド）でも動かす | OpenTelemetry で書き、どこでも同じ形でデータを集める |
| X-Ray SDK ですでに計装している | 2027年2月にサポートが終わるので、OpenTelemetry への移行を計画する |

どの場面でも、アプリの中の記録は OpenTelemetry で書くことになります。AWS のサービスで決めるのは、データをどこに保存して、どの画面で見るかです。

## 検証した観点

| 観点 | 結果 | 確かめているテスト |
|---|---|---|
| 1. 言語をまたいでトレースをつなぐ | つながる。自分で書くコードはない | `TestTraceparentIsSentDownstream`、`test_continues_trace_from_go`、[scripts/e2e.sh](scripts/e2e.sh) |
| 2. ログにトレース ID を入れる | slog・structlog とも、項目を足す処理を1つ書くだけ | `TestLogsCarryTraceID`、`test_logs_carry_trace_id` |
| 3. 自動計装と手動計装 | HTTP の出入りは自動、アプリ内の処理は手動で足す | `TestSpansShareOneTrace` |
| 4. サンプリング | 下流のサービスは上流の判断に従う | `TestSamplingFollowsParent`、`test_sampling_follows_parent` |
| 5. メトリクス | 自作のカウンターも HTTP のメトリクスも Prometheus に届く。名前をそろえるには設定が必要 | `TestLookupCounter`、`test_query_counter` |
| 6. 計装の重さ | Go 約 +23 µs、Python 約 +360 µs | [bench_test.go](gateway/internal/orders/bench_test.go)、[bench_overhead.py](inventory/bench/bench_overhead.py) |

Go のテストは [gateway/internal/orders/orders_test.go](gateway/internal/orders/orders_test.go)、Python のテストは [inventory/tests/test_app.py](inventory/tests/test_app.py) にあります。どちらもデータの送り先をメモリに置き換えて、作られたスパンを直接確かめています。

### 1. 言語をまたいでトレースをつなぐ

gateway が inventory を呼ぶとき、HTTP リクエストに次のヘッダーが付きます。

```text
traceparent: 00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01
             │  │                                │                └ 記録するか（01=する、00=しない）
             │  │                                └ 呼び出し元のスパン ID
             │  └ トレース ID（リクエスト全体で同じ）
             └ 形式のバージョン
```

inventory はこのヘッダーを読み、同じトレース ID で、呼び出し元のスパンを親にしてスパンを作ります。これが [W3C Trace Context](https://www.w3.org/TR/trace-context/) という規格で、OpenTelemetry の初期設定です。

このヘッダーを付けたり読んだりするのは計装ライブラリの仕事です。アプリ側で書いたのは、Go では HTTP クライアントとサーバーを otelhttp で包むこと、Python では `FastAPIInstrumentor.instrument_app(app)` を呼ぶことだけです。

```go
// 呼ぶ側（Go）: クライアントを包むと traceparent ヘッダーが自動で付く
client := &http.Client{Transport: otelhttp.NewTransport(http.DefaultTransport)}

// 受ける側（Go）: サーバーを包むと traceparent ヘッダーを読んでスパンを作る
srv := &http.Server{Handler: otelhttp.NewHandler(mux, "gateway")}
```

```python
# 受ける側（Python）
FastAPIInstrumentor.instrument_app(app, tracer_provider=tracer_provider)
```

注意点が1つあります。Go では HTTP リクエストを作るときに `http.NewRequestWithContext(ctx, ...)` で context を渡さないと、トレースが途切れます。otelhttp は context の中から親のスパンを探すからです。

### 2. ログにトレース ID を入れる

トレースを見て「この処理が遅い」と分かったら、次はそのときのログを読みたくなります。逆に、エラーのログから「このときリクエストは全体でどう流れたか」を見たいこともあるでしょう。そのために、ログに trace_id と span_id を入れておきます。

Go では slog のハンドラーを1つ包み、ログを書くときの context からスパンを取り出します（[gateway/internal/logging/handler.go](gateway/internal/logging/handler.go)）。

```go
func (h TraceHandler) Handle(ctx context.Context, r slog.Record) error {
	if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
		r.AddAttrs(
			slog.String("trace_id", sc.TraceID().String()),
			slog.String("span_id", sc.SpanID().String()),
		)
	}
	return h.Handler.Handle(ctx, r)
}
```

Python では structlog に処理を1つ足します（[inventory/src/inventory/logs.py](inventory/src/inventory/logs.py)）。

```python
def add_trace_ids(_logger, _method, event_dict):
    ctx = trace.get_current_span().get_span_context()
    if ctx.is_valid:
        event_dict["trace_id"] = format(ctx.trace_id, "032x")
        event_dict["span_id"] = format(ctx.span_id, "016x")
    return event_dict
```

結果、2つのサービスのログに同じ trace_id が出ます。

```json
{"time":"2026-12-16T16:13:44.403802491Z","level":"ERROR","msg":"inventory_failed","service":"gateway","order_id":"o-3","sku":"SKU-UNKNOWN","error":"inventory returned 404","trace_id":"88880ecb48c55885be7f614a621f2ca8","span_id":"4b6c3e88fc2dc257"}
{"sku": "SKU-UNKNOWN", "service": "inventory", "level": "warning", "time": "2026-12-16T16:13:44.403073Z", "trace_id": "88880ecb48c55885be7f614a621f2ca8", "span_id": "29dc310af2444215", "msg": "sku_not_found"}
```

Go でログを書くときは、`logger.Info(...)` の代わりに `logger.InfoContext(ctx, ...)` を使い、context を渡します。context を渡さないと、ハンドラーがスパンを見つけられず、trace_id が付きません。

このリポジトリでは、ログは JSON で標準出力に書いています。OpenTelemetry にはログそのものを Collector に送る仕組み（Go の `otelslog`、Python の `LoggingHandler`）もありますが、今回は扱っていません。標準出力の JSON はどのログ収集基盤でも読めるので、trace_id さえ入っていれば、ログとトレースを行き来できます。

### 3. 自動計装と手動計装

スパンの作り方には2通りあります。

| 作り方 | 何をするか | このリポジトリの例 |
|---|---|---|
| 自動計装 | ライブラリが、HTTP の出入りなどで自動的にスパンを作る | `GET /orders/{id}`、`GET`、`GET /stock/{sku}` |
| 手動計装 | アプリのコードの中で、自分でスパンを始めて閉じる | `load order`、`query stock` |

自動計装だけだと、トレースには「gateway が 4.5ms、inventory が 2.4ms」までしか出ません。inventory の中の「データベースを引いた 0.15ms」まで見たいときは、手動でスパンを足します。

```go
_, span := h.Tracer.Start(ctx, "load order", trace.WithAttributes(attribute.String("order.id", id)))
defer span.End()
```

```python
with tracer.start_as_current_span("query stock") as span:
    span.set_attribute("stock.sku", sku)
```

Python にはコードを1行も変えずに計装する方法（`opentelemetry-instrument` コマンドで起動する方法）もあります。今回はテストでスパンを確かめたかったので、送り先を引数で渡せる `instrument_app` を使いました。

### 4. サンプリング

すべてのリクエストを記録すると、保存先の容量と料金が増えます。そこで、記録する割合を決めます。これがサンプリングです。

1つのリクエストに関わるサービス全部で、記録するかどうかの判断をそろえる必要があります。gateway は記録したのに inventory は記録しなかった、となると、トレースが途中で切れてしまいます。

このリポジトリでは Go も Python も `ParentBased(TraceIdRatioBased(割合))` というサンプラーを使っています。

- 自分がリクエストの起点なら、決めた割合で記録するかを決める
- 上流から `traceparent` が届いたら、その末尾のフラグ（`01` か `00`）に従う

テストでは4つの組み合わせを確かめました。

| 自分の割合 | 上流の判断 | 結果 |
|---|---|---|
| 1（すべて） | なし（自分が起点） | 記録する |
| 0（なし） | なし（自分が起点） | 記録しない |
| 0（なし） | 記録する（`01`） | 記録する |
| 1（すべて） | 記録しない（`00`） | 記録しない |

記録しないときも `traceparent` ヘッダーは下流に送られます。末尾が `00` になり、「このトレースは記録しない」と下流に伝わります。

### 5. メトリクス

自分で作ったカウンター（gateway の `orders.lookups`、inventory の `stock.queries`）と、計装ライブラリが自動で作る HTTP のメトリクスが、Collector を通して Prometheus に届きます。名前の `.` は Prometheus に入るときに `_` に変わり、カウンターには `_total` が付きます（`orders_lookups_total`）。

ここで、Go と Python のずれに気づきました。初期設定のまま動かすと、Prometheus には次のように入ります。

| メトリクス名 | 出しているサービス | 単位 |
|---|---|---|
| `http_server_request_duration_seconds` | gateway（Go） | 秒 |
| `http_server_duration_milliseconds` | inventory（Python） | ミリ秒 |

OpenTelemetry にはメトリクスや属性の名前を決めた「セマンティック規約」があります。HTTP の規約は 2023 年に新しい名前に変わりました。Go の計装は新しい名前で出し、Python の計装は互換性のために古い名前で出し続けています。このままだと、「全サービスの応答時間」を1つのグラフにできません。

Python 側に環境変数 `OTEL_SEMCONV_STABILITY_OPT_IN=http` を指定すると、Python も新しい名前で出すようになり、2つがそろいました（[compose.yaml](compose.yaml) で設定しています）。

### 6. 計装の重さ

計装を入れると、どれだけ遅くなるかを測りました。ネットワークの時間を除くため、在庫サービスへの呼び出しはその場で返事をする偽物に置き換えています。スパンも送らずに捨てています。そのため、この結果は計装の処理そのものにかかる時間です。

**Go**（`go test ./internal/orders -bench .`、3回の中央値）

| 条件 | 1リクエストあたり | メモリ確保の回数 |
|---|---|---|
| 計装なし | 約 8 µs | 53 回 |
| 計装あり・記録しない（割合0） | 約 19 µs | 109 回 |
| 計装あり・すべて記録（割合1） | 約 31 µs | 121 回 |

**Python**（`uv run python bench/bench_overhead.py`、5回の中央値）

| 条件 | 1リクエストあたり |
|---|---|
| 計装なし | 約 280 µs |
| 計装あり・記録しない（割合0） | 約 540 µs |
| 計装あり・すべて記録（割合1） | 約 640 µs |

計測した環境は Intel Xeon 2.3GHz の 4 コアです。

すべて記録する場合、計装で増えた時間は Go で約 23 µs、Python で約 360 µs でした。実際のサービスではネットワークやデータベースで数ミリ秒かかることが多いので、それと比べると Go では 1% 未満、Python でも 1 割前後です。

記録しない設定にしても、増えた時間は Go で半分ほど、Python で 3 割ほどしか減りませんでした。サンプリングで決まるのはトレースを記録するかどうかだけで、HTTP のメトリクスは毎回集計されます。traceparent ヘッダーの読み書きも毎回行われるので、この2つの分は記録しない設定でも残ります。

## ハマったところ

| 起きたこと | 原因と対処 |
|---|---|
| gateway が起動直後に 502 を返した | inventory の起動より先にリクエストを受けていた。compose.yaml で inventory にヘルスチェックを付け、`condition: service_healthy` で待つようにした |
| Collector が起動しなかった | Prometheus 用の設定 `resource_to_telemetry_conversion` が、Collector 0.167.0 では使えなくなっていた。設定から外した |
| Python のトレースに `http send` というスパンが大量に出た | FastAPI の計装が、応答を送る細かい処理ごとにスパンを作っていた。`exclude_spans=["receive", "send"]` で省いた |
| Go と Python で HTTP のメトリクス名が違った | 上の「5. メトリクス」のとおり。`OTEL_SEMCONV_STABILITY_OPT_IN=http` でそろえた |

## ファイルの場所

```text
.
├── compose.yaml                   全体をまとめて起動する設定
├── gateway/                       Go の注文 API
│   ├── main.go                    起動処理
│   └── internal/
│       ├── telemetry/             OpenTelemetry の初期化
│       ├── logging/               slog に trace_id を付けるハンドラー
│       └── orders/                API の本体、テスト、ベンチマーク
├── inventory/                     Python の在庫 API
│   ├── src/inventory/
│   │   ├── app.py                 API の本体
│   │   ├── telemetry.py           OpenTelemetry の初期化
│   │   └── logs.py                structlog に trace_id を付ける処理
│   ├── tests/                     テスト
│   └── bench/                     ベンチマーク
├── otel-collector/config.yaml     Collector の振り分け設定
├── prometheus/prometheus.yml      Prometheus の設定
├── scripts/e2e.sh                 全体を通した確認
└── docs/cheatsheet.md             書き方早見表
```

## テストの実行

```bash
# Go
cd gateway && go test ./...

# Python
cd inventory && uv run pytest

# 全体を通した確認（docker compose で起動したあと）
scripts/e2e.sh
```

GitHub Actions ではこの3つとベンチマークを毎回実行しています。
