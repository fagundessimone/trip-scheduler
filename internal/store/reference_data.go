package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"trip-scheduler/internal/trip"
)

type ReferenceData struct {
	garages   map[string]trip.Garage
	terminals map[string]trip.Terminal
}

func NewReferenceData(garages []trip.Garage, terminals []trip.Terminal) ReferenceData {
	reference := ReferenceData{
		garages:   make(map[string]trip.Garage, len(garages)),
		terminals: make(map[string]trip.Terminal, len(terminals)),
	}
	for _, garage := range garages {
		reference.garages[garage.Code] = garage
	}
	for _, terminal := range terminals {
		reference.terminals[terminal.Code] = terminal
	}
	return reference
}

func (r ReferenceData) Garage(code string) (trip.Garage, bool) {
	garage, ok := r.garages[code]
	return garage, ok
}

func (r ReferenceData) Terminal(code string) (trip.Terminal, bool) {
	terminal, ok := r.terminals[code]
	return terminal, ok
}

func (r ReferenceData) Counts() (garages, terminals int) {
	return len(r.garages), len(r.terminals)
}

func LoadReferenceData(ctx context.Context, pool *pgxpool.Pool) (ReferenceData, error) {
	garages, err := loadGarages(ctx, pool)
	if err != nil {
		return ReferenceData{}, fmt.Errorf("load garages: %w", err)
	}
	terminals, err := loadTerminals(ctx, pool)
	if err != nil {
		return ReferenceData{}, fmt.Errorf("load terminals: %w", err)
	}
	return NewReferenceData(garages, terminals), nil
}

func loadGarages(ctx context.Context, pool *pgxpool.Pool) ([]trip.Garage, error) {
	rows, err := pool.Query(ctx, "SELECT id, code, name FROM garages")
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var garages []trip.Garage
	for rows.Next() {
		var garage trip.Garage
		if err := rows.Scan(&garage.ID, &garage.Code, &garage.Name); err != nil {
			return nil, err
		}
		garages = append(garages, garage)
	}
	return garages, rows.Err()
}

func loadTerminals(ctx context.Context, pool *pgxpool.Pool) ([]trip.Terminal, error) {
	rows, err := pool.Query(ctx, "SELECT code, city, timezone FROM terminals")
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var terminals []trip.Terminal
	for rows.Next() {
		var terminal trip.Terminal
		if err := rows.Scan(&terminal.Code, &terminal.City, &terminal.Timezone); err != nil {
			return nil, err
		}
		// LoadLocation treats these values as special cases rather than IANA names.
		if terminal.Timezone == "" || terminal.Timezone == "Local" {
			return nil, fmt.Errorf("terminal %s has invalid IANA timezone %q", terminal.Code, terminal.Timezone)
		}
		terminal.Location, err = time.LoadLocation(terminal.Timezone)
		if err != nil {
			return nil, fmt.Errorf("terminal %s has invalid IANA timezone %q: %w", terminal.Code, terminal.Timezone, err)
		}
		terminals = append(terminals, terminal)
	}
	return terminals, rows.Err()
}
