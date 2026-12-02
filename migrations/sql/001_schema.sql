-- +goose Up
CREATE EXTENSION IF NOT EXISTS btree_gist;

CREATE TABLE garages (
    id bigint GENERATED ALWAYS AS IDENTITY CONSTRAINT garages_pkey PRIMARY KEY,
    code text NOT NULL CONSTRAINT garages_code_key UNIQUE
        CONSTRAINT garages_code_format CHECK (code COLLATE "C" ~ '^[A-Z0-9]{1,6}$'),
    name text NOT NULL
);

CREATE TABLE terminals (
    code text CONSTRAINT terminals_pkey PRIMARY KEY
        CONSTRAINT terminals_code_format CHECK (code COLLATE "C" ~ '^[A-Z]{3}$'),
    city text NOT NULL,
    timezone text NOT NULL
);

CREATE TABLE drivers (
    id bigint GENERATED ALWAYS AS IDENTITY CONSTRAINT drivers_pkey PRIMARY KEY,
    registration integer NOT NULL CONSTRAINT drivers_registration_key UNIQUE
        CONSTRAINT drivers_registration_range CHECK (registration BETWEEN 1 AND 99999999),
    name text NOT NULL,
    garage_id bigint NOT NULL CONSTRAINT drivers_garage_fkey REFERENCES garages(id)
);

CREATE TABLE vehicles (
    id bigint GENERATED ALWAYS AS IDENTITY CONSTRAINT vehicles_pkey PRIMARY KEY,
    prefix text NOT NULL CONSTRAINT vehicles_prefix_key UNIQUE
        CONSTRAINT vehicles_prefix_format CHECK (prefix COLLATE "C" ~ '^[A-Z0-9]{1,6}$'),
    garage_id bigint NOT NULL CONSTRAINT vehicles_garage_fkey REFERENCES garages(id)
);

CREATE TABLE trips (
    id bigint GENERATED ALWAYS AS IDENTITY CONSTRAINT trips_pkey PRIMARY KEY,
    external_id text NOT NULL CONSTRAINT trips_external_id_key UNIQUE
        CONSTRAINT trips_external_id_format CHECK (external_id COLLATE "C" ~ E'^[\\x21-\\x7E]{1,12}$'),
    garage_id bigint NOT NULL CONSTRAINT trips_garage_fkey REFERENCES garages(id),
    line_code text NOT NULL
        CONSTRAINT trips_line_code_format CHECK (line_code COLLATE "C" ~ E'^[\\x21-\\x7E]{1,6}$'),
    origin_code text NOT NULL CONSTRAINT trips_origin_fkey REFERENCES terminals(code),
    destination_code text NOT NULL CONSTRAINT trips_destination_fkey REFERENCES terminals(code),
    departure_at timestamptz NOT NULL,
    arrival_at timestamptz NOT NULL,
    rest_until timestamptz NOT NULL,
    status text NOT NULL CONSTRAINT trips_status_valid CHECK (status IN ('scheduled', 'cancelled')),
    source_updated_at timestamptz NOT NULL,
    driver_id bigint CONSTRAINT trips_driver_fkey REFERENCES drivers(id),
    vehicle_id bigint CONSTRAINT trips_vehicle_fkey REFERENCES vehicles(id),
    CONSTRAINT trips_arrival_after_departure CHECK (arrival_at > departure_at),
    CONSTRAINT trips_rest_after_arrival CHECK (rest_until >= arrival_at),
    CONSTRAINT trips_allocation_is_pair CHECK ((driver_id IS NULL) = (vehicle_id IS NULL)),
    CONSTRAINT trips_cancelled_has_no_allocation CHECK (status = 'scheduled' OR driver_id IS NULL),
    CONSTRAINT trips_driver_busy EXCLUDE USING gist (
        driver_id WITH =,
        tstzrange(departure_at, rest_until, '[)') WITH &&
    ) WHERE (driver_id IS NOT NULL),
    CONSTRAINT trips_vehicle_busy EXCLUDE USING gist (
        vehicle_id WITH =,
        tstzrange(departure_at, arrival_at, '[)') WITH &&
    ) WHERE (vehicle_id IS NOT NULL)
);

CREATE INDEX trips_garage_departure ON trips (garage_id, departure_at);

-- +goose Down
DROP TABLE trips;
DROP TABLE vehicles;
DROP TABLE drivers;
DROP TABLE terminals;
DROP TABLE garages;
