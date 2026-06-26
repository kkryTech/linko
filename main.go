package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"boot.dev/linko/internal/store"
)

type closeFunc func() error

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)

	httpPort := flag.Int("port", 8899, "port to listen on")
	dataDir := flag.String("data", "./data", "directory to store data")
	flag.Parse()

	fmt.Printf("Linko is running on http://localhost:%d\n", *httpPort)
	status := run(ctx, cancel, *httpPort, *dataDir)
	cancel()
	fmt.Println("Linko is shutting down")
	os.Exit(status)
}

func run(ctx context.Context, cancel context.CancelFunc, httpPort int, dataDir string) int {
	stdLogger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	st, err := store.New(dataDir, stdLogger)
	if err != nil {
		stdLogger.Error(fmt.Sprintf("failed to create store: %v\n", err))
		return 1
	}

	accessLogger, closer, err := initializeLogger("LINKO_LOG_FILE")
	if err != nil {
		stdLogger.Error(fmt.Sprintf("failed to open access log: %v\n", err))
		return 1
	}
	defer func() {
		if err := closer(); err != nil {
			stdLogger.Error("%v", err)
		}
	}()

	s := newServer(*st, httpPort, accessLogger, cancel)
	var serverErr error
	go func() {
		serverErr = s.start()
	}()

	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := s.shutdown(shutdownCtx); err != nil {
		stdLogger.Error(fmt.Sprintf("failed to shutdown server: %v\n", err))
		return 1
	}
	if serverErr != nil {
		stdLogger.Error(fmt.Sprintf("server error: %v\n", serverErr))
		return 1
	}
	return 0
}

func initializeLogger(envvar string) (*slog.Logger, closeFunc, error) {
	if linkoLogFilename, ok := os.LookupEnv(envvar); ok {
		linkoLogFile, err := os.OpenFile(linkoLogFilename, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0666)
		if err != nil {
			return nil, nil, err
		}
		bufferedFile := bufio.NewWriterSize(linkoLogFile, 8192)
		target := io.MultiWriter(os.Stderr, bufferedFile)
		return slog.New(slog.NewTextHandler(target, nil)), func() error {
			if err := bufferedFile.Flush(); err != nil {
				return err
			}
			return linkoLogFile.Close()
		}, nil
	}

	return slog.New(slog.NewTextHandler(os.Stderr, nil)), func() error {
		return nil
	}, nil
}
