"""GET /stock/{sku} で在庫数を返す。"""

import sqlite3
import time

import structlog
from fastapi import FastAPI, HTTPException
from opentelemetry.instrumentation.fastapi import FastAPIInstrumentor
from opentelemetry.metrics import MeterProvider
from opentelemetry.trace import Status, StatusCode, TracerProvider

log = structlog.get_logger()

STOCK = {"SKU-APPLE": 40, "SKU-BANANA": 7, "SKU-SLOW": 5}
SLOW_SKUS = {"SKU-SLOW"}  # わざと遅くする商品。トレース画面で遅い箇所を見つける例


def create_db() -> sqlite3.Connection:
    db = sqlite3.connect(":memory:", check_same_thread=False)
    db.execute("CREATE TABLE stock (sku TEXT PRIMARY KEY, qty INTEGER)")
    db.executemany("INSERT INTO stock VALUES (?, ?)", STOCK.items())
    return db


def create_app(
    tracer_provider: TracerProvider, meter_provider: MeterProvider, *, instrument: bool = True
) -> FastAPI:
    """計装の送り先を引数で受け取る。テストではメモリに記録する Provider を渡す。

    instrument=False は FastAPI の自動計装を付けない。計装の重さを測るときだけ使う。
    """
    app = FastAPI()
    db = create_db()
    tracer = tracer_provider.get_tracer("inventory")
    queries = meter_provider.get_meter("inventory").create_counter(
        "stock.queries", unit="{query}", description="在庫を調べた回数"
    )

    @app.get("/stock/{sku}")
    def get_stock(sku: str) -> dict[str, object]:
        # 手動計装の例。with を抜けるとスパンが閉じる。
        with tracer.start_as_current_span(
            "query stock", attributes={"db.system.name": "sqlite"}
        ) as span:
            span.set_attribute("stock.sku", sku)
            if sku in SLOW_SKUS:
                time.sleep(0.3)
            row = db.execute("SELECT qty FROM stock WHERE sku = ?", (sku,)).fetchone()
            if row is None:
                span.set_status(Status(StatusCode.ERROR, "sku not found"))

        if row is None:
            queries.add(1, {"result": "not_found"})
            log.warning("sku_not_found", sku=sku)
            raise HTTPException(status_code=404, detail="sku not found")

        queries.add(1, {"result": "ok"})
        log.info("stock_found", sku=sku, in_stock=row[0])
        return {"sku": sku, "in_stock": row[0]}

    @app.get("/healthz")
    def healthz() -> dict[str, str]:
        return {"status": "ok"}

    # FastAPI の自動計装。リクエストごとにサーバー側のスパンを作り、
    # 届いた traceparent ヘッダーを読み取って Go 側のスパンの子にする。
    if instrument:
        FastAPIInstrumentor.instrument_app(
            app,
            tracer_provider=tracer_provider,
            meter_provider=meter_provider,
            excluded_urls="healthz",
            # ASGI の送受信ごとの細かいスパンは省き、リクエスト単位のスパンだけにする。
            exclude_spans=["receive", "send"],
        )
    return app
