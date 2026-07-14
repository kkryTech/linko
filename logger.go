package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var httpRequestsTotal = promauto.NewCounterVec(
	prometheus.CounterOpts{
		Name: "http_requests_total",
		Help: "Total number of HTTP requests.",
	},
	[]string{"method", "path", "status"},
)

const logContextKey contextKey = "log_context"

type LogContext struct {
	Username string
	Error    error
}

type spyReadCloser struct {
	io.ReadCloser
	bytesRead int
}

type responseWriterSpy struct {
	http.ResponseWriter
	bytesWritten int
	statusCode   int
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (s *spyReadCloser) Read(p []byte) (int, error) {
	n, err := s.ReadCloser.Read(p)
	s.bytesRead += n
	return n, err
}

func (s *responseWriterSpy) Write(p []byte) (int, error) {
	if s.statusCode == 0 {
		s.statusCode = http.StatusOK
	}
	n, err := s.ResponseWriter.Write(p)
	s.bytesWritten += n
	return n, err
}

func (s *responseWriterSpy) WriteHeader(statusCode int) {
	s.statusCode = statusCode
	s.ResponseWriter.WriteHeader(statusCode)
}

func requestLogger(logger *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			logContext := &LogContext{}
			r = r.WithContext(context.WithValue(r.Context(), logContextKey, logContext))
			spyBody := &spyReadCloser{ReadCloser: r.Body}
			r.Body = spyBody
			spyWriter := &responseWriterSpy{ResponseWriter: w}
			start := time.Now()
			defer func() {
				duration := time.Since(start)
				attrs := []any{
					slog.String("method", r.Method),
					slog.String("path", r.URL.Path),
					slog.String("client_ip", redactIP(r.RemoteAddr)),
					slog.Duration("duration", duration),
					slog.Int("request_body_bytes", spyBody.bytesRead),
					slog.Int("response_body_bytes", spyWriter.bytesWritten),
					slog.Int("response_status", spyWriter.statusCode),
					slog.String("request_id", spyWriter.Header().Get(requestIdHeader)),
				}
				if logContext.Username != "" {
					attrs = append(attrs, slog.String("user", logContext.Username))
				}
				if logContext.Error != nil {
					attrs = append(attrs, slog.Any("error", logContext.Error))
				}
				logger.Info("Served request", attrs...)
			}()
			next.ServeHTTP(spyWriter, r)
		})
	}
}

func httpError(ctx context.Context, w http.ResponseWriter, status int, err error) {
	if logCtx, ok := ctx.Value(logContextKey).(*LogContext); ok {
		logCtx.Error = err
	}
	var respErr string
	switch status {
	case 401:
		respErr = "Unauthorized"
	case 403:
		respErr = "Forbidden"
	case 500:
		respErr = "Internal Server Error"
	default:
		respErr = err.Error()
	}
	http.Error(w, respErr, status)
}

func redactIP(addr string) string {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return addr
	}
	ip := net.ParseIP(host)

	if ip4 := ip.To4(); ip4 != nil {
		return fmt.Sprintf("%d.%d.%d.x", ip4[0], ip4[1], ip4[2])
	}
	return ip.String()
}

func metricsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		recorder := &statusRecorder{
			ResponseWriter: w,
			status:         http.StatusOK,
		}

		next.ServeHTTP(recorder, r)

		path := r.URL.Path
		method := r.Method
		status := strconv.Itoa(recorder.status)

		httpRequestsTotal.WithLabelValues(method, path, status).Inc()
	})

}
