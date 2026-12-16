"""OpenTelemetry のトレースとメトリクスを初期化する。"""

from opentelemetry.exporter.otlp.proto.grpc.metric_exporter import OTLPMetricExporter
from opentelemetry.exporter.otlp.proto.grpc.trace_exporter import OTLPSpanExporter
from opentelemetry.sdk.metrics import MeterProvider
from opentelemetry.sdk.metrics.export import PeriodicExportingMetricReader
from opentelemetry.sdk.resources import Resource
from opentelemetry.sdk.trace import TracerProvider
from opentelemetry.sdk.trace.export import BatchSpanProcessor
from opentelemetry.sdk.trace.sampling import ParentBased, TraceIdRatioBased


def new_sampler(ratio: float) -> ParentBased:
    """上流の判断に従い、自分が起点なら ratio の割合で記録するサンプラー。"""
    return ParentBased(TraceIdRatioBased(ratio))


def setup(service_name: str, sample_ratio: float) -> tuple[TracerProvider, MeterProvider]:
    """送り先は OTEL_EXPORTER_OTLP_ENDPOINT 環境変数で決まる。"""
    resource = Resource.create({"service.name": service_name})

    tracer_provider = TracerProvider(resource=resource, sampler=new_sampler(sample_ratio))
    tracer_provider.add_span_processor(BatchSpanProcessor(OTLPSpanExporter()))

    reader = PeriodicExportingMetricReader(OTLPMetricExporter(), export_interval_millis=5000)
    meter_provider = MeterProvider(resource=resource, metric_readers=[reader])
    return tracer_provider, meter_provider
