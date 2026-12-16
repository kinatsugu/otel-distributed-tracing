import io
import json

import pytest
import structlog
from fastapi.testclient import TestClient
from opentelemetry.sdk.metrics import MeterProvider
from opentelemetry.sdk.metrics.export import InMemoryMetricReader
from opentelemetry.sdk.trace import TracerProvider
from opentelemetry.sdk.trace.export import SimpleSpanProcessor
from opentelemetry.sdk.trace.export.in_memory_span_exporter import InMemorySpanExporter
from opentelemetry.trace import SpanKind, StatusCode

from inventory import logs
from inventory.app import create_app
from inventory.telemetry import new_sampler

UPSTREAM_TRACE_ID = "4bf92f3577b34da6a3ce929d0e0e4736"
UPSTREAM_SPAN_ID = "00f067aa0ba902b7"


def traceparent(flag: str) -> dict[str, str]:
    return {"traceparent": f"00-{UPSTREAM_TRACE_ID}-{UPSTREAM_SPAN_ID}-{flag}"}


class Env:
    def __init__(self, ratio: float = 1.0) -> None:
        self.spans = InMemorySpanExporter()
        tracer_provider = TracerProvider(sampler=new_sampler(ratio))
        tracer_provider.add_span_processor(SimpleSpanProcessor(self.spans))
        self.metrics = InMemoryMetricReader()
        meter_provider = MeterProvider(metric_readers=[self.metrics])
        self.logs = io.StringIO()
        logs.configure("inventory", stream=self.logs)
        self.client = TestClient(create_app(tracer_provider, meter_provider))

    def finished(self):
        return self.spans.get_finished_spans()

    def log_entries(self) -> list[dict]:
        return [json.loads(line) for line in self.logs.getvalue().splitlines()]


@pytest.fixture(autouse=True)
def _reset_structlog():
    yield
    structlog.reset_defaults()
    structlog.contextvars.clear_contextvars()


def test_continues_trace_from_go():
    """Go から届いた traceparent の続きとしてスパンを作り、親子でつながること。"""
    env = Env()
    res = env.client.get("/stock/SKU-APPLE", headers=traceparent("01"))
    assert res.json() == {"sku": "SKU-APPLE", "in_stock": 40}

    spans = env.finished()
    assert {format(s.context.trace_id, "032x") for s in spans} == {UPSTREAM_TRACE_ID}

    server = next(s for s in spans if s.kind == SpanKind.SERVER)
    query = next(s for s in spans if s.name == "query stock")
    assert server.name == "GET /stock/{sku}"
    assert format(server.parent.span_id, "016x") == UPSTREAM_SPAN_ID
    assert query.parent.span_id == server.context.span_id


@pytest.mark.parametrize(
    ("ratio", "flag", "recorded"),
    [
        (0.0, "01", True),  # 上流が記録するなら、自分の割合が0でも記録する
        (1.0, "00", False),  # 上流が記録しないなら、自分の割合が1でも記録しない
    ],
)
def test_sampling_follows_parent(ratio, flag, recorded):
    env = Env(ratio)
    env.client.get("/stock/SKU-APPLE", headers=traceparent(flag))
    assert (len(env.finished()) > 0) is recorded


def test_logs_carry_trace_id():
    """ログの trace_id が Go 側と同じになり、span_id がサーバー側のスパンを指すこと。"""
    env = Env()
    env.client.get("/stock/SKU-APPLE", headers=traceparent("01"))

    [entry] = [e for e in env.log_entries() if e["msg"] == "stock_found"]
    assert entry["service"] == "inventory"
    assert entry["trace_id"] == UPSTREAM_TRACE_ID
    server = next(s for s in env.finished() if s.kind == SpanKind.SERVER)
    assert entry["span_id"] == format(server.context.span_id, "016x")


def test_unknown_sku_marks_span_as_error():
    env = Env()
    res = env.client.get("/stock/SKU-UNKNOWN", headers=traceparent("01"))
    assert res.status_code == 404

    query = next(s for s in env.finished() if s.name == "query stock")
    assert query.status.status_code == StatusCode.ERROR


def test_query_counter():
    env = Env()
    env.client.get("/stock/SKU-APPLE")
    env.client.get("/stock/SKU-UNKNOWN")

    data = env.metrics.get_metrics_data()
    points = {
        dp.attributes["result"]: dp.value
        for rm in data.resource_metrics
        for sm in rm.scope_metrics
        for m in sm.metrics
        if m.name == "stock.queries"
        for dp in m.data.data_points
    }
    assert points == {"ok": 1, "not_found": 1}


def test_healthz_is_not_traced():
    env = Env()
    env.client.get("/healthz")
    assert env.finished() == ()
