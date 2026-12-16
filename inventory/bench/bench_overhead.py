"""FastAPI の計装がどれだけ時間を足すかを測る。

ネットワークや TestClient の時間を除くため、ASGI アプリを直接呼ぶ。
`uv run python bench/bench_overhead.py`
"""

import asyncio
import io
import statistics
import time

from opentelemetry.metrics import NoOpMeterProvider
from opentelemetry.sdk.metrics import MeterProvider
from opentelemetry.sdk.trace import ReadableSpan, TracerProvider
from opentelemetry.sdk.trace.export import BatchSpanProcessor, SpanExporter, SpanExportResult
from opentelemetry.trace import NoOpTracerProvider

from inventory import logs
from inventory.app import create_app
from inventory.telemetry import new_sampler

N = 5_000
ROUNDS = 5


class DiscardExporter(SpanExporter):
    """受け取ったスパンを捨てる。送信の時間を除くため。"""

    def export(self, spans: list[ReadableSpan]) -> SpanExportResult:
        return SpanExportResult.SUCCESS


def sdk_providers(ratio: float):
    tp = TracerProvider(sampler=new_sampler(ratio))
    tp.add_span_processor(BatchSpanProcessor(DiscardExporter()))
    return tp, MeterProvider()


async def call(app) -> None:
    scope = {
        "type": "http",
        "asgi": {"version": "3.0"},
        "http_version": "1.1",
        "method": "GET",
        "scheme": "http",
        "path": "/stock/SKU-APPLE",
        "raw_path": b"/stock/SKU-APPLE",
        "query_string": b"",
        "headers": [(b"host", b"inventory")],
        "server": ("inventory", 80),
        "client": ("127.0.0.1", 12345),
        "root_path": "",
    }

    async def receive():
        return {"type": "http.request", "body": b"", "more_body": False}

    status = 0

    async def send(message):
        nonlocal status
        if message["type"] == "http.response.start":
            status = message["status"]

    await app(scope, receive, send)
    assert status == 200, status


async def measure(app) -> float:
    for _ in range(200):  # 暖機
        await call(app)
    per_call = []
    for _ in range(ROUNDS):
        start = time.perf_counter()
        for _ in range(N):
            await call(app)
        per_call.append((time.perf_counter() - start) / N * 1e6)
    return statistics.median(per_call)


async def main() -> None:
    logs.configure("inventory", stream=io.StringIO())
    cases = {
        "計装なし": create_app(NoOpTracerProvider(), NoOpMeterProvider(), instrument=False),
        "計装あり・記録しない（割合0）": create_app(*sdk_providers(0.0)),
        "計装あり・すべて記録（割合1）": create_app(*sdk_providers(1.0)),
    }
    print("| 条件 | 1リクエストあたり |")
    print("|---|---|")
    for name, app in cases.items():
        print(f"| {name} | {await measure(app):.0f} µs |")


if __name__ == "__main__":
    asyncio.run(main())
