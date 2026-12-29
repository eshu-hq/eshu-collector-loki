// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	sdk "github.com/eshu-hq/eshu-sdk/collector"
	"github.com/eshu-hq/eshu-sdk/collector/health"
	sdkseed "github.com/eshu-hq/eshu-sdk/collector/seed"
	sdkotel "github.com/eshu-hq/eshu-sdk/otel"
	"github.com/eshu-hq/eshu-sdk/runtimecontract/telemetrycontract"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	collector "github.com/eshu-hq/eshu-collector-loki"
	"github.com/eshu-hq/eshu-collector-loki/grant"
	"github.com/eshu-hq/eshu-collector-loki/loki"
)

// deps are the process inputs the command reads, injectable for tests.
type deps struct {
	getenv                 func(string) string
	now                    func() time.Time
	httpClient             loki.HTTPDoer
	executable             func() (string, error)
	newMetrics             func(metric.Meter) (loki.MetricsRecorder, error)
	disableGlobalProviders bool
	spanProcessor          sdktrace.SpanProcessor
}

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.Stdin, os.Stdout, os.Stderr, deps{
		getenv:     os.Getenv,
		executable: os.Executable,
	}))
}

// run executes the command and returns the process exit code: 0 for a written
// Result of any state, 1 for a protocol or I/O failure, 2 for a usage error.
func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, d deps) int {
	if len(args) > 0 && args[0] == "seed" {
		return runSeed(args[1:], stdout, stderr, d)
	}
	flags := flag.NewFlagSet("collector", flag.ContinueOnError)
	flags.SetOutput(stderr)
	// --sdk-stdio is accepted for activation files that name it explicitly;
	// reading the Request from standard input is the only serving mode.
	_ = flags.Bool("sdk-stdio", false, "read one collector SDK host request from stdin (the default)")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() > 0 {
		_, _ = fmt.Fprintf(stderr, "collector: unexpected argument %q\n", flags.Arg(0))
		return 2
	}
	return serve(ctx, stdin, stdout, stderr, d)
}

func serve(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, d deps) int {
	monitor := health.NewMonitor(collector.DefaultResourceUse())
	request, err := collector.DecodeRequest(stdin)
	if err != nil {
		logBootstrapError(ctx, stderr, "collector.decode_request_failed", "decode SDK request failed", err)
		return 1
	}
	signalCtx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	tracedCtx, rt, err := sdkotel.BootstrapCollector(signalCtx, sdkotel.CollectorConfig{
		ServiceName:            collector.ServiceName,
		ServiceVersion:         grant.Version,
		Component:              "collector",
		RuntimeRole:            "collector",
		LogWriter:              stderr,
		DisableGlobalProviders: d.disableGlobalProviders,
	}, request.SDKRequest())
	if err != nil {
		logBootstrapError(signalCtx, stderr, "collector.telemetry_bootstrap_failed", "bootstrap collector telemetry failed", err)
		return 1
	}
	defer func() { _ = rt.Shutdown(context.Background()) }()
	if d.spanProcessor != nil {
		rt.TracerProvider.RegisterSpanProcessor(d.spanProcessor)
	}

	tracer := rt.Tracer("")
	claimCtx, claimSpan := tracer.Start(tracedCtx, telemetrycontract.SpanCollectorClaimedRun, trace.WithAttributes(
		attribute.String(telemetrycontract.MetricDimensionCollectorKind, collector.CollectorKind),
		attribute.String(telemetrycontract.MetricDimensionSourceSystem, collector.SourceSystem),
	))

	buildMetrics := d.newMetrics
	if buildMetrics == nil {
		buildMetrics = loki.NewOTelMetrics
	}
	metrics, err := buildMetrics(rt.Meter(""))
	if err != nil {
		rt.Logger.WarnContext(claimCtx, "initialize otel metrics recorder failed",
			telemetrycontract.EventAttr("collector.metrics_init_failed"),
			slog.String(telemetrycontract.LogKeyCollectorKind, collector.CollectorKind),
			slog.String("error", err.Error()),
		)
		metrics = loki.DiscardMetrics()
	}

	handler := collector.Handler{
		Getenv:  d.getenv,
		Now:     d.now,
		Metrics: metrics,
		Tracer:  tracer,
	}
	if d.httpClient != nil {
		handler.HTTPClient = d.httpClient
	}
	result, summary := handler.Handle(claimCtx, request)
	maxResultBytes := summary.MaxResultBytes
	if maxResultBytes <= 0 {
		maxResultBytes = collector.DefaultMaxResultBytes
	}
	monitor.SetResource(collector.ResourceUse{MaxResultBytes: maxResultBytes})
	if summary.FailureClass != "" {
		monitor.ObserveFailure(summary.FailureClass)
	} else {
		monitor.ObserveSuccess(summary.FreshnessHint, nowUTC(d.now))
	}

	telemetry, err := rt.CollectTelemetry(claimCtx)
	if err != nil {
		rt.Logger.WarnContext(claimCtx, "collect telemetry delta failed",
			telemetrycontract.EventAttr("collector.telemetry_collect_failed"),
			slog.String("error", err.Error()),
		)
	} else if telemetry != nil {
		result.Telemetry = telemetry
	}

	encoded, err := finalizeResultBytes(claimCtx, rt.Logger, &result, maxResultBytes)
	if err != nil {
		rt.Logger.ErrorContext(claimCtx, "encode collector result failed",
			telemetrycontract.EventAttr("collector.result_write_failed"),
			slog.String("error", err.Error()),
		)
		claimSpan.SetStatus(codes.Error, "result_encode_failed")
		claimSpan.End()
		_ = rt.Shutdown(context.Background())
		return 1
	}
	summary.ResultBytes = len(encoded)

	claimSpan.SetAttributes(
		attribute.String("state", string(summary.State)),
		attribute.Int("fact_count", summary.FactCount),
		attribute.Int("warning_count", summary.WarningCount),
	)
	if summary.FailureClass != "" {
		claimSpan.SetAttributes(attribute.String("failure_class", summary.FailureClass))
		claimSpan.SetStatus(codes.Error, summary.FailureClass)
	} else {
		claimSpan.SetStatus(codes.Ok, "")
	}
	logSummary(claimCtx, rt.Logger, monitor, summary)
	claimSpan.End()
	_ = rt.Shutdown(context.Background())

	if _, err := stdout.Write(encoded); err != nil {
		cause := errors.Unwrap(err)
		if cause == nil {
			cause = err
		}
		rt.Logger.ErrorContext(claimCtx, "write collector result failed",
			telemetrycontract.EventAttr("collector.result_write_failed"),
			slog.String("error", cause.Error()),
		)
		return 1
	}
	return 0
}

func encodeResult(result sdk.Result) ([]byte, error) {
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(result); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// finalizeResultBytes encodes the final Result after Result.Telemetry is
// attached and enforces the effective max_result_bytes budget. If telemetry
// pushes the encoded payload over max_result_bytes, telemetry is dropped with
// a bounded WARN log so facts survive within budget.
func finalizeResultBytes(ctx context.Context, logger *slog.Logger, result *sdk.Result, maxResultBytes int) ([]byte, error) {
	encoded, err := encodeResult(*result)
	if err != nil {
		return nil, err
	}
	if len(encoded) > maxResultBytes && result.Telemetry != nil {
		overBytes := len(encoded)
		result.Telemetry = nil
		encoded, err = encodeResult(*result)
		if err != nil {
			return nil, err
		}
		logger.WarnContext(ctx, "dropped result telemetry to stay within max_result_bytes",
			telemetrycontract.EventAttr("collector.telemetry_dropped_over_budget"),
			slog.String(telemetrycontract.LogKeyCollectorKind, collector.CollectorKind),
			slog.Int("result_bytes_with_telemetry", overBytes),
			slog.Int("result_bytes", len(encoded)),
			slog.Int("max_result_bytes", maxResultBytes),
		)
	}
	return encoded, nil
}

func nowUTC(clock func() time.Time) time.Time {
	if clock != nil {
		return clock().UTC()
	}
	return time.Now().UTC()
}

// logSummary emits one canonical structured JSON log record to stderr via the
// bootstrapped telemetrycontract logger. The payload carries counts and
// bounded identifiers only: never a token, tenant ID, URL, or provider body.
func logSummary(ctx context.Context, logger *slog.Logger, monitor *health.Monitor[collector.ResourceUse], summary collector.Summary) {
	snapshot, resource := monitor.Snapshot()
	attrs := []any{
		telemetrycontract.EventAttr("collector.claim_completed"),
		telemetrycontract.PhaseAttr(telemetrycontract.PhaseEmission),
		slog.String(telemetrycontract.LogKeyCollectorKind, collector.CollectorKind),
		slog.String("state", string(summary.State)),
		slog.Int("fact_count", summary.FactCount),
		slog.Int("warning_count", summary.WarningCount),
		slog.Int("result_bytes", summary.ResultBytes),
		slog.Int64("duration_ms", summary.DurationMS),
		slog.Any("health", snapshot),
		slog.Any("resource", resource),
	}
	if summary.FailureClass != "" {
		attrs = append(attrs, telemetrycontract.FailureClassAttr(summary.FailureClass))
	}
	if summary.FailureOperation != "" {
		attrs = append(attrs, slog.String("failure_operation", summary.FailureOperation))
	}
	if summary.HTTPStatus != 0 {
		attrs = append(attrs, slog.Int("http_status", summary.HTTPStatus))
	}
	if summary.FreshnessHint != "" {
		attrs = append(attrs, slog.String("freshness_hint", summary.FreshnessHint))
	}
	if len(summary.FactsByKind) > 0 {
		attrs = append(attrs, slog.Any("facts_by_kind", summary.FactsByKind))
	}
	logger.InfoContext(ctx, "collector claim completed", attrs...)
}

func logBootstrapError(ctx context.Context, stderr io.Writer, event, msg string, err error) {
	b, bErr := telemetrycontract.NewBootstrap(collector.ServiceName)
	if bErr != nil {
		return
	}
	tracedCtx := sdkotel.ExtractTraceContextFromEnv(ctx)
	logger := telemetrycontract.NewLoggerWithWriter(b, "collector", "collector", stderr)
	logger.ErrorContext(tracedCtx, msg,
		telemetrycontract.EventAttr(event),
		slog.String(telemetrycontract.LogKeyCollectorKind, collector.CollectorKind),
		slog.String("error", err.Error()),
	)
}

// runSeed implements the `seed` subcommand used by the component-extension
// host init container: it stages this binary and the embedded component
// manifest into the --dest directory through the shared SDK seed command,
// stamping --image-ref (or COLLECTOR_IMAGE_REF) into the manifest. It returns
// 2 for a usage or image-reference mistake and 1 for any other failure.
func runSeed(args []string, stdout, stderr io.Writer, d deps) int {
	exe, err := d.executable()
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "collector: locate executable: %v\n", err)
		return 1
	}
	if err := sdkseed.Run(args, stdout, d.getenv, exe, collector.ManifestYAML()); err != nil {
		_, _ = fmt.Fprintf(stderr, "collector: %v\n", err)
		if errors.Is(err, sdkseed.ErrUsage) || errors.Is(err, sdkseed.ErrInvalidImageRef) {
			return 2
		}
		return 1
	}
	return 0
}
