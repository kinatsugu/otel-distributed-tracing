"""structlog のログに trace_id と span_id を付ける。"""

import sys
from typing import Any, TextIO

import structlog
from opentelemetry import trace


def add_trace_ids(_logger: Any, _method: str, event_dict: dict[str, Any]) -> dict[str, Any]:
    """いま動いているスパンがあれば、その trace_id と span_id をログに足す。"""
    ctx = trace.get_current_span().get_span_context()
    if ctx.is_valid:
        event_dict["trace_id"] = format(ctx.trace_id, "032x")
        event_dict["span_id"] = format(ctx.span_id, "016x")
    return event_dict


def configure(service: str, stream: TextIO = sys.stdout) -> None:
    """JSON で1行ずつ出力する。Go 側の slog と同じ項目名にそろえる。"""
    structlog.configure(
        processors=[
            structlog.contextvars.merge_contextvars,
            structlog.processors.add_log_level,
            structlog.processors.TimeStamper(fmt="iso", key="time"),
            add_trace_ids,
            structlog.processors.EventRenamer("msg"),
            structlog.processors.JSONRenderer(),
        ],
        logger_factory=structlog.PrintLoggerFactory(stream),
        cache_logger_on_first_use=False,
    )
    structlog.contextvars.bind_contextvars(service=service)
