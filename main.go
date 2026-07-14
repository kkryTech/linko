package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"os/signal"
	"slices"
	"syscall"
	"time"

	"boot.dev/linko/internal/build"
	"boot.dev/linko/internal/linkoerror"
	"boot.dev/linko/internal/store"
	"github.com/lmittmann/tint"
	"github.com/mattn/go-isatty"
	"github.com/natefinch/lumberjack"

	pkgerrors "github.com/pkg/errors"
)

type stackTracer interface {
	error
	StackTrace() pkgerrors.StackTrace
}

type closeFunc func() error

type multiError interface {
	error
	Unwrap() []error
}

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)

	httpPort := flag.Int("port", 8899, "port to listen on")
	dataDir := flag.String("data", "./data", "directory to store data")
	flag.Parse()

	// fmt.Printf("Linko is running on http://localhost:%d\n", *httpPort)
	status := run(ctx, cancel, *httpPort, *dataDir)
	cancel()
	os.Exit(status)
}

func run(ctx context.Context, cancel context.CancelFunc, httpPort int, dataDir string) int {
	// stdLogger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	// h := otelhttp.NewHandler(mux, "http.server")
	shutdownTracing := func(context.Context) error { return nil }
	f, err := initTracing(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to initialize tracing: %v\n", err)
	} else {
		shutdownTracing = f
	}
	defer func() {
		if err := shutdownTracing(ctx); err != nil {
			fmt.Fprintf(os.Stderr, "%v", err)
		}
	}()
	logger, closer, err := initializeLogger("LINKO_LOG_FILE")
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to open access log: %v\n", err)
		return 1
	}
	defer func() {
		if err := closer(); err != nil {
			fmt.Fprintf(os.Stderr, "%v", err)
		}
	}()

	env := os.Getenv("ENV")
	hostname, _ := os.Hostname()

	logger = logger.With("git_sha", build.GitSHA, "build_time", build.BuildTime, "env", env, "hostname", hostname)

	st, err := store.New(dataDir, logger)
	if err != nil {
		logger.Error(fmt.Sprintf("failed to create store: %v\n", err))
		return 1
	}

	s := newServer(*st, httpPort, logger, cancel)
	var serverErr error
	go func() {
		serverErr = s.start()
	}()

	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	logger.Debug("Linko is shutting down")
	if err := s.shutdown(shutdownCtx); err != nil {
		logger.Error(fmt.Sprintf("failed to shutdown server: %v\n", err))
		return 1
	}
	if serverErr != nil {
		logger.Error(fmt.Sprintf("server error: %v\n", serverErr))
		return 1
	}
	return 0
}

func initializeLogger(envvar string) (*slog.Logger, closeFunc, error) {
	if linkoLogFilename, ok := os.LookupEnv(envvar); ok {
		logger := &lumberjack.Logger{
			Filename:   linkoLogFilename,
			MaxSize:    1,
			MaxAge:     28,
			MaxBackups: 10,
			LocalTime:  false,
			Compress:   true,
		}

		debugHandler := tint.NewHandler(os.Stderr, &tint.Options{
			Level:       slog.LevelDebug,
			ReplaceAttr: errorWithStack,
			NoColor:     !(isatty.IsTerminal(os.Stderr.Fd()) || isatty.IsCygwinTerminal(os.Stderr.Fd())),
		})

		infoHandler := slog.NewJSONHandler(logger, &slog.HandlerOptions{
			Level:       slog.LevelInfo,
			ReplaceAttr: errorWithStack,
		})
		return slog.New(slog.NewMultiHandler(debugHandler, infoHandler)), func() error { return logger.Close() }, nil
	}

	return slog.New(slog.NewTextHandler(os.Stderr, nil)), func() error {
		return nil
	}, nil
}

func errorWithStack(groups []string, a slog.Attr) slog.Attr {
	if a.Key == "error" {
		err, ok := a.Value.Any().(error)
		if !ok {
			return a
		}

		if multiErr, ok := errors.AsType[multiError](err); ok {
			errs := multiErr.Unwrap()
			var errGroups []slog.Attr
			for i, e := range errs {
				attr := someHelper(e)
				errGroups = append(errGroups, slog.GroupAttrs(fmt.Sprintf("error_%d", i+1), attr...))
			}
			return slog.GroupAttrs("errors", errGroups...)
		}

		attr := someHelper(err)
		return slog.GroupAttrs("error", attr...)
	}

	var sensitiveKeys = []string{"password", "key", "apikey", "secret", "pin", "creditcardno", "user"}
	if slices.Contains(sensitiveKeys, a.Key) {
		return slog.String(a.Key, "[REDACTED]")
	}

	if a.Value.Kind() == slog.KindString {
		if u, err := url.Parse(a.Value.String()); err == nil {
			if _, hasPassword := u.User.Password(); hasPassword {
				u.User = url.UserPassword(u.User.Username(), "[REDACTED]")
				return slog.String(a.Key, u.String())
			}
		}
	}

	return a
}

func someHelper(err error) []slog.Attr {
	attr := []slog.Attr{{
		Key:   "message",
		Value: slog.StringValue(err.Error()),
	}}
	attr = append(attr, linkoerror.Attrs(err)...)
	if stackErr, ok := errors.AsType[stackTracer](err); ok {
		attr = append(attr, slog.Attr{
			Key:   "stack_trace",
			Value: slog.StringValue(fmt.Sprintf("%+v", stackErr.StackTrace())),
		})
	}
	return attr
}
