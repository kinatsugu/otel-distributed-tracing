// gateway は注文 API を提供し、在庫を Python の inventory サービスに問い合わせる。
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"

	"github.com/kinatsugu/otel-distributed-tracing/gateway/internal/logging"
	"github.com/kinatsugu/otel-distributed-tracing/gateway/internal/orders"
	"github.com/kinatsugu/otel-distributed-tracing/gateway/internal/telemetry"
)

func main() {
	logger := logging.New(os.Stdout, "gateway")
	if err := run(logger); err != nil {
		logger.Error("gateway_stopped", "error", err.Error())
		os.Exit(1)
	}
}

func run(logger *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	ratio, err := strconv.ParseFloat(getenv("SAMPLE_RATIO", "1"), 64)
	if err != nil {
		return err
	}
	shutdown, err := telemetry.Setup(ctx, telemetry.Config{
		ServiceName:    "gateway",
		SampleRatio:    ratio,
		MetricInterval: 5 * time.Second,
	})
	if err != nil {
		return err
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = shutdown(ctx)
	}()

	client := &http.Client{Transport: otelhttp.NewTransport(http.DefaultTransport), Timeout: 3 * time.Second}
	h, err := orders.NewHandler(getenv("INVENTORY_URL", "http://localhost:8000"), client,
		otel.GetTracerProvider(), otel.GetMeterProvider(), logger)
	if err != nil {
		return err
	}

	mux := http.NewServeMux()
	mux.Handle("GET /orders/{id}", h)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })

	srv := &http.Server{
		Addr: ":" + getenv("PORT", "8080"),
		// otelhttp.NewHandler がリクエストごとにサーバー側のスパンを作り、
		// 届いた traceparent ヘッダーを読み取って親子関係をつなぐ。
		// スパン名は ServeMux のパターンから "GET /orders/{id}" のように付く。
		Handler:           otelhttp.NewHandler(mux, "gateway"),
		ReadHeaderTimeout: 5 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() { errCh <- srv.ListenAndServe() }()
	logger.Info("gateway_started", "addr", srv.Addr)

	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return srv.Shutdown(ctx)
	}
}

func getenv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
