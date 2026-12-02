package main

import (
	"strings"
	"testing"
	"time"
)

func TestConfig(t *testing.T) {
	const databaseURL = "postgresql://postgres:secret@localhost/trip_scheduler"
	tests := []struct {
		name, key, value, invalid string
	}{
		{name: "defaults"},
		{name: "port", key: "PORT", value: "54321"},
		{name: "fractional rest", key: "REST_MIN_HOURS", value: "7.5"},
		{name: "zero rest", key: "REST_MIN_HOURS", value: "0"},
		{name: "missing URL", key: "DATABASE_URL", invalid: "DATABASE_URL"},
		{name: "malformed URL", key: "DATABASE_URL", value: "postgresql://postgres:secret@localhost:wrong/db", invalid: "DATABASE_URL"},
		{name: "wrong scheme", key: "DATABASE_URL", value: "https://localhost/db", invalid: "DATABASE_URL"},
		{name: "port out of range", key: "PORT", value: "65536", invalid: "PORT"},
		{name: "negative rest", key: "REST_MIN_HOURS", value: "-1", invalid: "REST_MIN_HOURS"},
		{name: "invalid rest", key: "REST_MIN_HOURS", value: "NaN", invalid: "REST_MIN_HOURS"},
		{name: "rest overflow", key: "REST_MIN_HOURS", value: "3000000", invalid: "REST_MIN_HOURS"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := map[string]string{"DATABASE_URL": databaseURL}
			want := config{Port: "8080", DatabaseURL: databaseURL, MinRest: 8 * time.Hour}
			if tt.key != "" {
				env[tt.key] = tt.value
			}
			switch tt.name {
			case "port":
				want.Port = "54321"
			case "fractional rest":
				want.MinRest = 7*time.Hour + 30*time.Minute
			case "zero rest":
				want.MinRest = 0
			}

			got, err := loadConfig(func(key string) (string, bool) {
				val, ok := env[key]
				return val, ok
			})
			if tt.invalid != "" {
				if err == nil || !strings.Contains(err.Error(), tt.invalid) || strings.Contains(err.Error(), "secret") {
					t.Fatalf("expected safe error mentioning %s, got %v", tt.invalid, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != want {
				t.Errorf("got %#v, want %#v", got, want)
			}
		})
	}
}
