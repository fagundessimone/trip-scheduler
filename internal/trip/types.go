package trip

import "time"

type Garage struct {
	ID   int64
	Code string
	Name string
}

type Terminal struct {
	Code     string
	City     string
	Timezone string
	Location *time.Location
}

const (
	StatusScheduled = "scheduled"
	StatusCancelled = "cancelled"
)

type SyncTrip struct {
	ExternalID, LineCode, OriginCode, DestinationCode, Status string
	GarageID                                                  int64
	DepartureAt, ArrivalAt, RestUntil, SourceUpdatedAt        time.Time
}

type Allocation struct {
	DriverRegistration int32
	DriverName         string
	VehiclePrefix      string
}

type ScheduleEntry struct {
	ID                                                int64
	ExternalID, LineCode, OriginCode, DestinationCode string
	OriginTimezone, DestinationTimezone               string
	DepartureAt, ArrivalAt                            time.Time
	Status                                            string
	Allocation                                        *Allocation
}

func (entry ScheduleEntry) Situation() string {
	if entry.Status == StatusCancelled {
		return "C"
	}
	if entry.Allocation != nil {
		return "A"
	}
	return "P"
}
