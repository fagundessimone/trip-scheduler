package store

import (
	"context"
	"fmt"

	"trip-scheduler/internal/trip"
)

const dailyScheduleSQL = `
SELECT t.id, t.external_id, t.line_code, t.origin_code, t.destination_code,
	t.departure_at, t.arrival_at, t.status, o.timezone, dest.timezone,
	d.registration, d.name, v.prefix
FROM trips t
JOIN terminals o ON o.code = t.origin_code
JOIN terminals dest ON dest.code = t.destination_code
LEFT JOIN drivers d ON d.id = t.driver_id
LEFT JOIN vehicles v ON v.id = t.vehicle_id
WHERE t.garage_id = $1
	AND (t.departure_at AT TIME ZONE o.timezone)::date = $2::text::date
ORDER BY t.departure_at, t.external_id
`

func (s *Store) DailySchedule(ctx context.Context, garageID int64, date string) ([]trip.ScheduleEntry, error) {
	rows, err := s.pool.Query(ctx, dailyScheduleSQL, garageID, date)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	entries := make([]trip.ScheduleEntry, 0)
	for rows.Next() {
		var entry trip.ScheduleEntry
		var registration *int32
		var driverName, vehiclePrefix *string
		if err := rows.Scan(&entry.ID, &entry.ExternalID, &entry.LineCode, &entry.OriginCode, &entry.DestinationCode,
			&entry.DepartureAt, &entry.ArrivalAt, &entry.Status, &entry.OriginTimezone, &entry.DestinationTimezone,
			&registration, &driverName, &vehiclePrefix); err != nil {
			return nil, err
		}
		if registration != nil || driverName != nil || vehiclePrefix != nil {
			if registration == nil || driverName == nil || vehiclePrefix == nil {
				return nil, fmt.Errorf("trip %d has an incomplete allocation", entry.ID)
			}
			entry.Allocation = &trip.Allocation{
				DriverRegistration: *registration,
				DriverName:         *driverName,
				VehiclePrefix:      *vehiclePrefix,
			}
		}
		entries = append(entries, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return entries, nil
}
