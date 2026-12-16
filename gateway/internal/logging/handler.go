// Package logging は slog のログにトレース ID とスパン ID を付ける。
package logging

import (
	"context"
	"io"
	"log/slog"

	"go.opentelemetry.io/otel/trace"
)

// TraceHandler は、ログを書くときの context にスパンがあれば
// trace_id と span_id を項目として付け足す slog.Handler。
type TraceHandler struct {
	slog.Handler
}

// Handle は trace_id と span_id を付けてから、包んでいるハンドラーに渡す。
func (h TraceHandler) Handle(ctx context.Context, r slog.Record) error {
	if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
		r.AddAttrs(
			slog.String("trace_id", sc.TraceID().String()),
			slog.String("span_id", sc.SpanID().String()),
		)
	}
	return h.Handler.Handle(ctx, r)
}

// WithAttrs と WithGroup は、包み直しても TraceHandler のままでいるために必要。
func (h TraceHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return TraceHandler{h.Handler.WithAttrs(attrs)}
}

func (h TraceHandler) WithGroup(name string) slog.Handler {
	return TraceHandler{h.Handler.WithGroup(name)}
}

// New は JSON で出力し、trace_id と span_id を付けるロガーを返す。
func New(w io.Writer, service string) *slog.Logger {
	return slog.New(TraceHandler{slog.NewJSONHandler(w, nil)}).With("service", service)
}
