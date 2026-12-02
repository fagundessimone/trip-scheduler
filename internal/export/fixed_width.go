package export

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"trip-scheduler/internal/trip"
)

const (
	recordWidth       = 80
	maxDetails        = 999999
	localMinuteLayout = "200601021504"
	generationLayout  = "20060102150405"
)

type Entry struct {
	Trip                                trip.ScheduleEntry
	OriginLocation, DestinationLocation *time.Location
}

func Generate(garageCode, date string, generatedAt time.Time, entries []Entry) ([]byte, error) {
	if len(entries) > maxDetails {
		return nil, errors.New("detail count exceeds six digits")
	}
	if err := trip.ValidateScheduleDate(date); err != nil {
		return nil, err
	}
	if garageCode == "" {
		return nil, errors.New("garage code is required")
	}
	garage, err := alpha(garageCode, 6)
	if err != nil {
		return nil, err
	}
	generation, err := trip.FormatInLocation(generatedAt, time.UTC, generationLayout)
	if err != nil {
		return nil, err
	}

	var file strings.Builder
	file.Grow((recordWidth + 1) * (len(entries) + 2))
	header := "1" + garage + strings.ReplaceAll(date, "-", "") + generation + strings.Repeat(" ", 51)
	if err := appendRecord(&file, header); err != nil {
		return nil, err
	}

	var cancelled, pending int
	for i, entry := range entries {
		situation := entry.Trip.Situation()
		record, err := detailRecord(i+1, entry, situation)
		if err != nil {
			return nil, fmt.Errorf("detail %d: %w", i+1, err)
		}
		if err := appendRecord(&file, record); err != nil {
			return nil, err
		}
		switch situation {
		case "C":
			cancelled++
		case "P":
			pending++
		}
	}

	trailer := "9"
	for _, count := range []int{len(entries), cancelled, pending} {
		value, err := num(count, 6)
		if err != nil {
			return nil, err
		}
		trailer += value
	}
	if err := appendRecord(&file, trailer+strings.Repeat(" ", 61)); err != nil {
		return nil, err
	}
	return []byte(file.String()), nil
}

func detailRecord(sequence int, entry Entry, situation string) (string, error) {
	item := entry.Trip
	if item.Status != trip.StatusScheduled && item.Status != trip.StatusCancelled {
		return "", errors.New("invalid trip status")
	}
	if situation != item.Situation() {
		return "", errors.New("inconsistent trip situation")
	}
	if item.ExternalID == "" || item.LineCode == "" || len(item.OriginCode) != 3 || len(item.DestinationCode) != 3 {
		return "", errors.New("missing or invalid trip codes")
	}

	number, err := num(sequence, 6)
	if err != nil {
		return "", err
	}
	var codes strings.Builder
	for _, field := range []struct {
		value string
		width int
	}{{item.ExternalID, 12}, {item.LineCode, 6}, {item.OriginCode, 3}, {item.DestinationCode, 3}} {
		formatted, err := alpha(field.value, field.width)
		if err != nil {
			return "", err
		}
		codes.WriteString(formatted)
	}
	departure, err := trip.FormatInLocation(item.DepartureAt, entry.OriginLocation, localMinuteLayout)
	if err != nil {
		return "", fmt.Errorf("departure: %w", err)
	}
	arrival, err := trip.FormatInLocation(item.ArrivalAt, entry.DestinationLocation, localMinuteLayout)
	if err != nil {
		return "", fmt.Errorf("arrival: %w", err)
	}
	var registration int
	var prefix string
	if allocation := item.Allocation; allocation != nil {
		if situation != "A" || allocation.DriverRegistration <= 0 || allocation.VehiclePrefix == "" {
			return "", errors.New("inconsistent trip allocation")
		}
		registration, prefix = int(allocation.DriverRegistration), allocation.VehiclePrefix
	}
	driver, err := num(registration, 8)
	if err != nil {
		return "", err
	}
	vehicle, err := alpha(prefix, 6)
	if err != nil {
		return "", err
	}
	return "2" + number + codes.String() + departure + arrival + driver + vehicle + situation + strings.Repeat(" ", 10), nil
}

func num(value, width int) (string, error) {
	digits := strconv.Itoa(value)
	if value < 0 || len(digits) > width {
		return "", fmt.Errorf("number %d does not fit in %d digits", value, width)
	}
	return strings.Repeat("0", width-len(digits)) + digits, nil
}

func alpha(value string, width int) (string, error) {
	if len(value) > width {
		return "", fmt.Errorf("text exceeds %d bytes", width)
	}
	for i := 0; i < len(value); i++ {
		if value[i] < 0x20 || value[i] > 0x7e {
			return "", errors.New("text contains a byte outside printable ASCII")
		}
	}
	return value + strings.Repeat(" ", width-len(value)), nil
}

func appendRecord(file *strings.Builder, record string) error {
	if len(record) != recordWidth {
		return fmt.Errorf("record has %d bytes, expected %d", len(record), recordWidth)
	}
	file.WriteString(record)
	file.WriteByte('\n')
	return nil
}
