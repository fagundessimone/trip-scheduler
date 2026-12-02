package trip

import "errors"

var (
	ErrMissingLocation      = errors.New("timezone location is required")
	ErrInvalidLocalDateTime = errors.New("invalid local datetime")
	ErrNonexistentLocalTime = errors.New("nonexistent local time")
	ErrInvalidScheduleDate  = errors.New("invalid schedule date")
	ErrInvalidTripTimes     = errors.New("arrival must be after departure")
	ErrNegativeRest         = errors.New("minimum rest must be non-negative")
	ErrTripNotFound         = errors.New("trip not found")
	ErrTripCancelled        = errors.New("trip is cancelled")
	ErrDriverNotFound       = errors.New("driver not found")
	ErrVehicleNotFound      = errors.New("vehicle not found")
	ErrDriverUnavailable    = errors.New("driver unavailable")
	ErrVehicleUnavailable   = errors.New("vehicle unavailable")
)
