package websocket

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"
)

// context returns the context the connection's records are written with:
// the upgrade request's values without its cancellation.
func (record *connectionRecord) context() context.Context {
	if record.logCtx == nil {
		return context.Background()
	}
	return record.logCtx
}

func logConnectionOpen(record *connectionRecord) {
	if record.logger == nil {
		return
	}
	record.logger.LogAttrs(
		record.context(),
		slog.LevelDebug,
		"websocket: connection opened",
		connectionAttrs(record, "open", -1, 0)...,
	)
}

func logConnectionTerminal(record *connectionRecord, handlerErr error, panicInfo *handlerPanic) {
	if record.logger == nil {
		return
	}
	classification := record.classification
	code := record.closeCode
	level := slog.LevelDebug
	message := "websocket: connection closed"
	if panicInfo != nil {
		classification = "panic"
	}
	switch classification {
	case "peer_policy", "read_limit":
		level = slog.LevelWarn
	case "application_error", "transport_error", "panic":
		level = slog.LevelError
		message = "websocket: connection failed"
	}
	lifetime := time.Since(record.startedAt)
	if lifetime <= 0 {
		lifetime = time.Nanosecond
	}
	attrs := connectionAttrs(record, classification, code, lifetime)
	if panicInfo != nil && classification == "panic" {
		attrs = append(attrs,
			slog.String("panic_type", panicInfo.typeName),
			slog.String("stack", panicInfo.stack),
		)
	} else if handlerErr != nil && (classification == "application_error" || classification == "transport_error") {
		attrs = append(attrs, slog.String("error_type", safeErrorType(handlerErr)))
		if refused := CloseStatus(handlerErr); refused >= 0 {
			attrs = append(attrs, slog.Int("unsendable_close_code", int(refused)))
		}
	}
	record.logger.LogAttrs(record.context(), level, message, attrs...)
}

func logConnectionFailure(record *connectionRecord, classification string, err error) {
	if record.logger == nil {
		return
	}
	lifetime := time.Since(record.startedAt)
	if lifetime <= 0 {
		lifetime = time.Nanosecond
	}
	attrs := connectionAttrs(record, classification, record.closeCode, lifetime)
	attrs = append(attrs, slog.String("error_type", safeErrorType(err)))
	record.logger.LogAttrs(
		record.context(), slog.LevelError, "websocket: connection close failed", attrs...,
	)
}

func connectionAttrs(
	record *connectionRecord,
	classification string,
	code StatusCode,
	lifetime time.Duration,
) []slog.Attr {
	attrs := make([]slog.Attr, 0, 5)
	attrs = append(attrs, slog.String("classification", classification))
	if record.route != "" {
		attrs = append(attrs, slog.String("route", record.route))
	}
	if record.subprotocol != "" {
		attrs = append(attrs, slog.String("subprotocol", record.subprotocol))
	}
	if code >= 0 {
		attrs = append(attrs, slog.Int("close_code", int(code)))
	}
	if lifetime > 0 {
		attrs = append(attrs, slog.Duration("lifetime", lifetime))
	}
	return attrs
}

func safeErrorType(err error) string {
	if operationErr, ok := errors.AsType[*operationError](err); ok {
		return fmt.Sprintf("%T", operationErr.cause)
	}
	return fmt.Sprintf("%T", err)
}

func isOperationError(err error) bool {
	_, ok := errors.AsType[*operationError](err)
	return ok
}

func classifyPeerClose(code StatusCode) string {
	switch code {
	case StatusNormalClosure, StatusGoingAway, StatusNoStatusReceived:
		return "peer_normal"
	case StatusMessageTooBig:
		return "read_limit"
	default:
		return "peer_policy"
	}
}
