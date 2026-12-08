package logging

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"google.golang.org/grpc/codes"

	"github.com/apus-run/spine/v3/errors"
	"github.com/apus-run/spine/v3/middleware"
	"github.com/apus-run/spine/v3/transport"
	"github.com/apus-run/spine/v3/transport/http/status"
)

// Redacter defines how to log an object
type Redacter interface {
	Redact() string
}

// Server is a server logging middleware.
func Server(logger *slog.Logger) middleware.Middleware {
	if logger == nil {
		logger = slog.Default()
	}
	return func(handler middleware.Handler) middleware.Handler {
		return func(ctx context.Context, req any) (reply any, err error) {
			startTime := time.Now()
			reply, err = handler(ctx, req)
			level := slog.LevelInfo
			if err != nil {
				level = slog.LevelError
			}
			if !logger.Enabled(ctx, level) {
				return
			}

			var (
				code      = int32(status.FromGRPCCode(codes.OK))
				reason    string
				kind      string
				operation string
			)
			if info, ok := transport.FromServerContext(ctx); ok {
				kind = info.Kind().String()
				operation = info.Operation()
			}
			if se := errors.FromError(err); se != nil {
				code = se.Code
				reason = se.Reason
			}
			_, stack := extractError(err)
			attrs := make([]slog.Attr, 0, 9)
			attrs = append(attrs,
				slog.String("kind", "server"),
				slog.String("component", kind),
				slog.String("operation", operation),
				slog.String("args", extractArgs(req)),
				slog.Int64("code", int64(code)),
				slog.String("reason", reason),
				slog.Float64("latency", time.Since(startTime).Seconds()),
			)
			if err != nil {
				attrs = append(attrs, slog.Any("error", err))
				if stack != "" && stack != err.Error() {
					attrs = append(attrs, slog.String("stack", stack))
				}
			}
			logger.LogAttrs(ctx, level, "server request", attrs...)
			return
		}
	}
}

// Client is a client logging middleware.
func Client(logger *slog.Logger) middleware.Middleware {
	if logger == nil {
		logger = slog.Default()
	}
	return func(handler middleware.Handler) middleware.Handler {
		return func(ctx context.Context, req any) (reply any, err error) {
			startTime := time.Now()
			reply, err = handler(ctx, req)
			level := slog.LevelInfo
			if err != nil {
				level = slog.LevelError
			}
			if !logger.Enabled(ctx, level) {
				return
			}

			var (
				code      = int32(status.FromGRPCCode(codes.OK))
				reason    string
				kind      string
				operation string
			)
			if info, ok := transport.FromClientContext(ctx); ok {
				kind = info.Kind().String()
				operation = info.Operation()
			}
			if se := errors.FromError(err); se != nil {
				code = se.Code
				reason = se.Reason
			}
			_, stack := extractError(err)
			attrs := make([]slog.Attr, 0, 9)
			attrs = append(attrs,
				slog.String("kind", "client"),
				slog.String("component", kind),
				slog.String("operation", operation),
				slog.String("args", extractArgs(req)),
				slog.Int64("code", int64(code)),
				slog.String("reason", reason),
				slog.Float64("latency", time.Since(startTime).Seconds()),
			)
			if err != nil {
				attrs = append(attrs, slog.Any("error", err))
				if stack != "" && stack != err.Error() {
					attrs = append(attrs, slog.String("stack", stack))
				}
			}
			logger.LogAttrs(ctx, level, "client request", attrs...)
			return
		}
	}
}

// extractArgs returns the string of the req
func extractArgs(req any) string {
	if redacter, ok := req.(Redacter); ok {
		return redacter.Redact()
	}
	if stringer, ok := req.(fmt.Stringer); ok {
		return stringer.String()
	}
	return fmt.Sprintf("%+v", req)
}

// extractError returns the level and stack to attach for err.
func extractError(err error) (slog.Level, string) {
	if err != nil {
		return slog.LevelError, fmt.Sprintf("%+v", err)
	}
	return slog.LevelInfo, ""
}
