package trip

import (
	"errors"
	"testing"
	"time"
	_ "time/tzdata"
)

func TestLocalTimeRoundTrip(t *testing.T) {
	const input = "2026-12-01T20:30:00"
	for _, tt := range []struct {
		city, timezone  string
		utcDay, utcHour int
	}{
		{"Brasília", "America/Sao_Paulo", 1, 23},
		{"Goiânia", "America/Sao_Paulo", 1, 23},
		{"Fortaleza", "America/Fortaleza", 1, 23},
		{"Cuiabá", "America/Cuiaba", 2, 0},
		{"Porto Velho", "America/Porto_Velho", 2, 0},
		{"Manaus", "America/Manaus", 2, 0},
	} {
		t.Run(tt.city, func(t *testing.T) {
			loc := loadTestLocation(t, tt.timezone)
			want := time.Date(2026, time.December, tt.utcDay, tt.utcHour, 30, 0, 0, time.UTC)
			got, err := ParseLocal(input, loc)
			if err != nil || got != want {
				t.Fatalf("ParseLocal got %v, %v, want %v", got, err, want)
			}
			formatted, err := FormatLocal(want, loc)
			if err != nil || formatted != input {
				t.Fatalf("FormatLocal got %q, %v, want %q", formatted, err, input)
			}
		})
	}
}

func TestParseLocalRejectsInvalidInput(t *testing.T) {
	loc := loadTestLocation(t, "America/Sao_Paulo")
	for _, tt := range []struct {
		name, input string
		loc         *time.Location
		want        error
	}{
		{"empty", "", loc, ErrInvalidLocalDateTime},
		{"nonexistent date", "2026-02-29T20:00:00", loc, ErrInvalidLocalDateTime},
		{"invalid day", "2026-12-32T20:00:00", loc, ErrInvalidLocalDateTime},
		{"invalid month", "2026-13-01T20:00:00", loc, ErrInvalidLocalDateTime},
		{"year zero", "0000-12-01T20:00:00", loc, ErrInvalidLocalDateTime},
		{"invalid hour", "2026-12-01T24:00:00", loc, ErrInvalidLocalDateTime},
		{"invalid minute", "2026-12-01T20:60:00", loc, ErrInvalidLocalDateTime},
		{"wrong separator", "2026-12-01 20:00:00", loc, ErrInvalidLocalDateTime},
		{"missing zero padding", "2026-12-01T2:00:00", loc, ErrInvalidLocalDateTime},
		{"fractional seconds", "2026-12-01T20:00:00.0", loc, ErrInvalidLocalDateTime},
		{"offset", "2026-12-01T20:00:00-03:00", loc, ErrInvalidLocalDateTime},
		{"Z", "2026-12-01T20:00:00Z", loc, ErrInvalidLocalDateTime},
		{"nil location", "2026-12-01T20:00:00", nil, ErrMissingLocation},
		{"DST gap", "2018-11-04T00:30:00", loc, ErrNonexistentLocalTime},
		{"noncanonical DST gap", "2018-11-04T00:30:00.1", loc, ErrInvalidLocalDateTime},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseLocal(tt.input, tt.loc)
			if !got.IsZero() || !errors.Is(err, tt.want) {
				t.Fatalf("ParseLocal(%q) got %v, %v, want zero time and %v", tt.input, got, err, tt.want)
			}
		})
	}
}

func TestFormatLocalRejectsInvalidInput(t *testing.T) {
	if got, err := FormatLocal(time.Time{}, nil); got != "" || !errors.Is(err, ErrMissingLocation) {
		t.Fatalf("FormatLocal got %q, %v", got, err)
	}
	instant := time.Date(10000, time.January, 1, 0, 0, 0, 0, time.UTC)
	if got, err := FormatLocal(instant, time.UTC); got != "" || !errors.Is(err, ErrInvalidLocalDateTime) {
		t.Fatalf("FormatLocal with five-digit year got %q, %v", got, err)
	}
}

func TestValidateScheduleDate(t *testing.T) {
	for _, tt := range []struct {
		name, input string
		want        error
	}{
		{"valid date", "2026-12-01", nil},
		{"leap year", "2024-02-29", nil},
		{"non-leap year", "2026-02-29", ErrInvalidScheduleDate},
		{"nonexistent date", "2026-04-31", ErrInvalidScheduleDate},
		{"year zero", "0000-12-01", ErrInvalidScheduleDate},
		{"invalid separators", "2026/12/01", ErrInvalidScheduleDate},
		{"missing zero padding", "2026-12-1", ErrInvalidScheduleDate},
		{"full timestamp", "2026-12-01T20:00:00", ErrInvalidScheduleDate},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if err := ValidateScheduleDate(tt.input); !errors.Is(err, tt.want) {
				t.Fatalf("ValidateScheduleDate(%q) got %v, want %v", tt.input, err, tt.want)
			}
		})
	}
}

func TestValidateTripTimes(t *testing.T) {
	departure := parseTestLocal(t, "2026-12-01T12:00:00", loadTestLocation(t, "America/Sao_Paulo"))
	destination := loadTestLocation(t, "America/Cuiaba")
	for _, tt := range []struct {
		name, arrival string
		want          error
	}{
		{"arrival later despite earlier local time", "2026-12-01T11:30:00", nil},
		{"equal instants", "2026-12-01T11:00:00", ErrInvalidTripTimes},
		{"earlier arrival", "2026-12-01T10:59:00", ErrInvalidTripTimes},
	} {
		t.Run(tt.name, func(t *testing.T) {
			arrival := parseTestLocal(t, tt.arrival, destination)
			if err := ValidateTripTimes(departure, arrival); !errors.Is(err, tt.want) {
				t.Fatalf("ValidateTripTimes got %v, want %v", err, tt.want)
			}
		})
	}
}

func TestCalculateRestUntil(t *testing.T) {
	arrival := time.Date(2026, time.December, 2, 11, 0, 0, 0, loadTestLocation(t, "America/Sao_Paulo"))
	for _, tt := range []struct {
		name         string
		rest         time.Duration
		hour, minute int
		wantErr      error
	}{
		{"eight hours", 8 * time.Hour, 22, 0, nil},
		{"five hours", 5 * time.Hour, 19, 0, nil},
		{"fractional hours", 5*time.Hour + 30*time.Minute, 19, 30, nil},
		{"no rest", 0, 14, 0, nil},
		{"negative rest", -time.Minute, 0, 0, ErrNegativeRest},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var want time.Time
			if tt.wantErr == nil {
				want = time.Date(2026, time.December, 2, tt.hour, tt.minute, 0, 0, time.UTC)
			}
			got, err := CalculateRestUntil(arrival, tt.rest)
			if got != want || !errors.Is(err, tt.wantErr) {
				t.Fatalf("CalculateRestUntil got %v, %v, want %v, %v", got, err, want, tt.wantErr)
			}
		})
	}
}

func TestCuiabaToGoianiaReferenceTrip(t *testing.T) {
	origin := loadTestLocation(t, "America/Cuiaba")
	destination := loadTestLocation(t, "America/Sao_Paulo")
	departure := parseTestLocal(t, "2026-12-01T20:00:00", origin)
	arrival := parseTestLocal(t, "2026-12-02T11:00:00", destination)
	if err := ValidateTripTimes(departure, arrival); err != nil {
		t.Fatal(err)
	}
	rest, err := CalculateRestUntil(arrival, 8*time.Hour)
	wantDeparture := time.Date(2026, time.December, 2, 0, 0, 0, 0, time.UTC)
	if err != nil || departure != wantDeparture || arrival != wantDeparture.Add(14*time.Hour) ||
		arrival.Sub(departure) != 14*time.Hour || rest != wantDeparture.Add(22*time.Hour) {
		t.Fatalf("reference trip got departure=%v arrival=%v duration=%v rest=%v err=%v",
			departure, arrival, arrival.Sub(departure), rest, err)
	}
	localDeparture, err := FormatLocal(departure, origin)
	if err != nil || localDeparture != "2026-12-01T20:00:00" {
		t.Fatalf("local departure got %q, %v", localDeparture, err)
	}
	localArrival, err := FormatLocal(arrival, destination)
	if err != nil || localArrival != "2026-12-02T11:00:00" {
		t.Fatalf("local arrival got %q, %v", localArrival, err)
	}
}

func loadTestLocation(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func parseTestLocal(t *testing.T, value string, loc *time.Location) time.Time {
	t.Helper()
	instant, err := ParseLocal(value, loc)
	if err != nil {
		t.Fatal(err)
	}
	return instant
}
