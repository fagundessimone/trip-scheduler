package trip

import (
	"fmt"
	"time"
)

const (
	localLayout = "2006-01-02T15:04:05"
	dateLayout  = "2006-01-02"
)

func ParseLocal(value string, loc *time.Location) (time.Time, error) {
	if loc == nil {
		return time.Time{}, ErrMissingLocation
	}

	local, err := time.ParseInLocation(localLayout, value, loc)
	if err != nil {
		return time.Time{}, fmt.Errorf("%w: %w", ErrInvalidLocalDateTime, err)
	}
	if local.Year() == 0 {
		return time.Time{}, ErrInvalidLocalDateTime
	}
	if local.Format(localLayout) != value {
		// Go also accepts some noncanonical forms. Parsing without a DST
		// transition distinguishes those forms from a gap in local time.
		wall, err := time.Parse(localLayout, value)
		if err != nil || wall.Format(localLayout) != value {
			return time.Time{}, ErrInvalidLocalDateTime
		}
		return time.Time{}, ErrNonexistentLocalTime
	}
	return local.UTC(), nil
}

func FormatLocal(instant time.Time, loc *time.Location) (string, error) {
	return FormatInLocation(instant, loc, localLayout)
}

func FormatInLocation(instant time.Time, loc *time.Location, layout string) (string, error) {
	if loc == nil {
		return "", ErrMissingLocation
	}
	local := instant.In(loc)
	if local.Year() < 1 || local.Year() > 9999 {
		return "", ErrInvalidLocalDateTime
	}
	return local.Format(layout), nil
}

func ValidateScheduleDate(value string) error {
	date, err := time.Parse(dateLayout, value)
	if err != nil || date.Year() == 0 || date.Format(dateLayout) != value {
		return ErrInvalidScheduleDate
	}
	return nil
}

func ValidateTripTimes(departure, arrival time.Time) error {
	if !arrival.After(departure) {
		return ErrInvalidTripTimes
	}
	return nil
}

func CalculateRestUntil(arrival time.Time, minimumRest time.Duration) (time.Time, error) {
	if minimumRest < 0 {
		return time.Time{}, ErrNegativeRest
	}
	return arrival.UTC().Add(minimumRest), nil
}
