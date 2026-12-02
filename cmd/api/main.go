package main

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata"

	"trip-scheduler/internal/httpapi"
	"trip-scheduler/internal/store"
	"trip-scheduler/migrations"
)

type config struct {
	Port        string
	DatabaseURL string
	MinRest     time.Duration
}

func loadConfig(lookup func(string) (string, bool)) (config, error) {
	value := func(name, fallback string) string {
		if v, ok := lookup(name); ok {
			return strings.TrimSpace(v)
		}
		return fallback
	}

	databaseURL := value("DATABASE_URL", "")
	if databaseURL == "" {
		return config{}, errors.New("DATABASE_URL is required")
	}
	parsed, err := url.Parse(databaseURL)
	if err != nil || (parsed.Scheme != "postgres" && parsed.Scheme != "postgresql") || parsed.Hostname() == "" {
		return config{}, errors.New("DATABASE_URL must be a PostgreSQL URL with a host")
	}

	port, err := strconv.Atoi(value("PORT", "8080"))
	if err != nil || port < 1 || port > 65535 {
		return config{}, errors.New("PORT must be an integer between 1 and 65535")
	}

	hours, err := strconv.ParseFloat(value("REST_MIN_HOURS", "8"), 64)
	rest := hours * float64(time.Hour)
	if err != nil || math.IsNaN(rest) || rest < 0 || rest >= float64(math.MaxInt64) {
		return config{}, errors.New("REST_MIN_HOURS must be a non-negative number of hours within range")
	}

	return config{Port: strconv.Itoa(port), DatabaseURL: databaseURL, MinRest: time.Duration(rest)}, nil
}

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(logger); err != nil {
		logger.Error("server stopped with an error", "error", err)
		os.Exit(1)
	}
}

func run(logger *slog.Logger) error {
	cfg, err := loadConfig(os.LookupEnv)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := store.OpenPool(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	startupCtx, cancelStartup := context.WithTimeout(ctx, 30*time.Second)
	defer cancelStartup()
	if err := pool.Ping(startupCtx); err != nil {
		return errors.New("PostgreSQL connection failed; check DATABASE_URL and database availability")
	}
	if err := migrations.Run(startupCtx, pool); err != nil {
		return err
	}
	referenceData, err := store.LoadReferenceData(startupCtx, pool)
	if err != nil {
		return err
	}
	cancelStartup()
	garages, terminals := referenceData.Counts()
	logger.Info("reference data loaded", "garages", garages, "terminals", terminals)

	server := &http.Server{
		Addr:              net.JoinHostPort("", cfg.Port),
		Handler:           httpapi.NewRouter(pool.Ping, logger, referenceData, store.New(pool), cfg.MinRest),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	listener, err := net.Listen("tcp", server.Addr)
	if err != nil {
		return err
	}
	serverDone := make(chan error, 1)
	go func() {
		serverDone <- server.Serve(listener)
	}()
	logger.Info("server listening", "address", listener.Addr().String(), "min_rest", cfg.MinRest.String())

	select {
	case err := <-serverDone:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		stop()
		timeout, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := server.Shutdown(timeout); err != nil {
			_ = server.Close()
			return err
		}
		logger.Info("server shut down")
		return nil
	}
}
