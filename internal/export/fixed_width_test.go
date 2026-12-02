package export

import (
	"bytes"
	"strings"
	"testing"
	"time"
	_ "time/tzdata"

	"trip-scheduler/internal/trip"
)

func TestNum(t *testing.T) {
	for _, tt := range []struct {
		name         string
		value, width int
		want         string
		bad          bool
	}{
		{"padded", 12345, 8, "00012345", false},
		{"zero", 0, 6, "000000", false},
		{"exact width", 999999, 6, "999999", false},
		{"overflow", 1000000, 6, "", true},
		{"negative", -1, 6, "", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := num(tt.value, tt.width)
			if got != tt.want || (err != nil) != tt.bad {
				t.Fatalf("num(%d, %d) = %q, %v; want %q, error=%t", tt.value, tt.width, got, err, tt.want, tt.bad)
			}
		})
	}
}

func TestAlpha(t *testing.T) {
	for _, tt := range []struct {
		name, value, want string
		bad               bool
	}{
		{"padded", "GAR01", "GAR01 ", false},
		{"exact width", "ABCDEF", "ABCDEF", false},
		{"preserves input spaces", " AB ", " AB   ", false},
		{"empty", "", "      ", false},
		{"overflow", "ABCDEFG", "", true},
		{"accent", "É", "", true},
		{"Unicode", "🚌", "", true},
		{"tab", "\t", "", true},
		{"LF", "\n", "", true},
		{"CR", "\r", "", true},
		{"NUL", "\x00", "", true},
		{"DEL", "\x7f", "", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := alpha(tt.value, 6)
			if got != tt.want || (err != nil) != tt.bad {
				t.Fatalf("alpha(%q) = %q, %v; want %q, error=%t", tt.value, got, err, tt.want, tt.bad)
			}
		})
	}
}

func TestGenerateGolden(t *testing.T) {
	allocated := exportTestEntry(t)
	pending, cancelled := allocated, allocated
	pending.Trip.ExternalID, pending.Trip.LineCode, pending.Trip.Allocation = "PEND01", "LINE12", nil
	cancelled.Trip.ExternalID, cancelled.Trip.LineCode, cancelled.Trip.Allocation = "CANCEL", "L1", nil
	cancelled.Trip.Status = trip.StatusCancelled
	instant := time.Date(2026, time.December, 1, 15, 30, 45, 0, allocated.DestinationLocation)
	got, err := Generate("GAR01", "2026-12-01", instant, []Entry{allocated, pending, cancelled})
	if err != nil {
		t.Fatal(err)
	}
	want := "1GAR01 2026120120261201183045" + strings.Repeat(" ", 51) + "\n" +
		"2000001V20261201001L1020 CBAGYN2026120120002026120211000001234540512 A" + strings.Repeat(" ", 10) + "\n" +
		"2000002PEND01      LINE12CBAGYN20261201200020261202110000000000      P" + strings.Repeat(" ", 10) + "\n" +
		"2000003CANCEL      L1    CBAGYN20261201200020261202110000000000      C" + strings.Repeat(" ", 10) + "\n" +
		"9000003000001000001" + strings.Repeat(" ", 61) + "\n"
	if !bytes.Equal(got, []byte(want)) || len(got) != 405 {
		t.Fatalf("golden mismatch (%d bytes):\ngot  %q\nwant %q", len(got), got, want)
	}
	assertRecords(t, got, "12229")
	assertFields(t, got[:80], []fixedField{
		{0, 1, "1"}, {1, 7, "GAR01 "}, {7, 15, "20261201"}, {15, 29, "20261201183045"}, {29, 80, strings.Repeat(" ", 51)},
	})
	assertFields(t, got[81:161], []fixedField{
		{1, 7, "000001"}, {7, 19, "V20261201001"}, {19, 25, "L1020 "}, {25, 28, "CBA"}, {28, 31, "GYN"},
		{31, 43, "202612012000"}, {43, 55, "202612021100"}, {55, 63, "00012345"}, {63, 69, "40512 "}, {69, 70, "A"},
		{70, 80, "          "},
	})
	assertFields(t, got[4*81:4*81+80], []fixedField{
		{1, 7, "000003"}, {7, 13, "000001"}, {13, 19, "000001"}, {19, 80, strings.Repeat(" ", 61)},
	})
}

func TestGenerateEmpty(t *testing.T) {
	at := time.Date(2026, time.December, 1, 18, 30, 45, 0, time.UTC)
	got, err := Generate("GAR01", "2026-12-25", at, nil)
	if err != nil {
		t.Fatal(err)
	}
	assertRecords(t, got, "19")
	if len(got) != 162 || string(got[81:100]) != "9000000000000000000" {
		t.Fatalf("unexpected empty export: %q", got)
	}
}

func TestGenerateRejectsInvalidRecords(t *testing.T) {
	at := time.Date(2026, time.December, 1, 18, 30, 45, 0, time.UTC)
	for _, tt := range []struct {
		name   string
		modify func(*Entry)
	}{
		{"unknown status", func(e *Entry) { e.Trip.Status = "pending" }},
		{"cancelled with allocation", func(e *Entry) { e.Trip.Status = trip.StatusCancelled }},
		{"negative registration", func(e *Entry) { e.Trip.Allocation.DriverRegistration = -1 }},
		{"zero registration with allocation", func(e *Entry) { e.Trip.Allocation.DriverRegistration = 0 }},
		{"registration overflow", func(e *Entry) { e.Trip.Allocation.DriverRegistration = 100000000 }},
		{"missing vehicle prefix", func(e *Entry) { e.Trip.Allocation.VehiclePrefix = "" }},
		{"vehicle prefix overflow", func(e *Entry) { e.Trip.Allocation.VehiclePrefix = "ABCDEFG" }},
		{"external ID overflow", func(e *Entry) { e.Trip.ExternalID = "1234567890123" }},
		{"non-ASCII line code", func(e *Entry) { e.Trip.LineCode = "LÉ" }},
		{"nil location", func(e *Entry) { e.DestinationLocation = nil }},
		{"departure year overflow after conversion", func(e *Entry) { e.Trip.DepartureAt = at.AddDate(8000, 0, 0) }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			invalid := exportTestEntry(t)
			tt.modify(&invalid)
			got, err := Generate("GAR01", "2026-12-01", at, []Entry{exportTestEntry(t), invalid})
			if got != nil || err == nil {
				t.Fatalf("expected no file and an error, got %q %v", got, err)
			}
		})
	}
	for _, date := range []string{"", "2026-12-1", "2026-02-29", "10000-12-01"} {
		if got, err := Generate("GAR01", date, at, nil); got != nil || err == nil {
			t.Errorf("invalid date %q produced %q %v", date, got, err)
		}
	}
	if got, err := Generate("GAR01", "2026-12-01", at.AddDate(8000, 0, 0), nil); got != nil || err == nil {
		t.Errorf("five-digit generation year produced %q %v", got, err)
	}
	if _, err := detailRecord(1000000, exportTestEntry(t), "A"); err == nil {
		t.Error("accepted a sequence greater than 999999")
	}
	pending := exportTestEntry(t)
	pending.Trip.Allocation = nil
	if _, err := detailRecord(1, pending, "A"); err == nil {
		t.Error("accepted an allocated situation without resources")
	}
	cancelled := exportTestEntry(t)
	cancelled.Trip.Status = trip.StatusCancelled
	if _, err := detailRecord(1, cancelled, "A"); err == nil {
		t.Error("accepted an allocated situation for a cancelled trip")
	}
}

func exportTestEntry(t *testing.T) Entry {
	t.Helper()
	origin, err := time.LoadLocation("America/Cuiaba")
	if err != nil {
		t.Fatal(err)
	}
	destination, err := time.LoadLocation("America/Sao_Paulo")
	if err != nil {
		t.Fatal(err)
	}
	return Entry{
		OriginLocation: origin, DestinationLocation: destination,
		Trip: trip.ScheduleEntry{
			ExternalID: "V20261201001", LineCode: "L1020", OriginCode: "CBA", DestinationCode: "GYN",
			DepartureAt: time.Date(2026, time.December, 2, 0, 0, 59, 0, time.UTC),
			ArrivalAt:   time.Date(2026, time.December, 2, 14, 0, 59, 0, time.UTC),
			Status:      trip.StatusScheduled,
			Allocation:  &trip.Allocation{DriverRegistration: 12345, VehiclePrefix: "40512"},
		},
	}
}

type fixedField struct {
	start, end int
	want       string
}

func assertFields(t *testing.T, record []byte, fields []fixedField) {
	t.Helper()
	for _, f := range fields {
		if got := string(record[f.start:f.end]); got != f.want {
			t.Errorf("record[%d:%d]=%q, want %q", f.start, f.end, got, f.want)
		}
	}
}

func assertRecords(t *testing.T, file []byte, kinds string) {
	t.Helper()
	if len(file) != 81*len(kinds) {
		t.Fatalf("got %d bytes, want %d", len(file), 81*len(kinds))
	}
	for i := range kinds {
		record := file[i*81 : (i+1)*81]
		if record[0] != kinds[i] || record[80] != '\n' {
			t.Fatalf("invalid record framing: %q", record)
		}
		for j, b := range record[:80] {
			if b < 0x20 || b > 0x7e {
				t.Fatalf("record %d byte %d = 0x%02x, want printable ASCII", i, j, b)
			}
		}
	}
}
