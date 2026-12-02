-- +goose Up
INSERT INTO garages (code, name) VALUES
    ('GAR01', 'Garagem Centro-Oeste'),
    ('GAR02', 'Garagem Norte'),
    ('GAR03', 'Garagem Nordeste');

INSERT INTO terminals (code, city, timezone) VALUES
    ('BSB', 'Brasília', 'America/Sao_Paulo'),
    ('GYN', 'Goiânia', 'America/Sao_Paulo'),
    ('FOR', 'Fortaleza', 'America/Fortaleza'),
    ('CBA', 'Cuiabá', 'America/Cuiaba'),
    ('PVH', 'Porto Velho', 'America/Porto_Velho'),
    ('MAO', 'Manaus', 'America/Manaus');

INSERT INTO drivers (registration, name, garage_id)
SELECT 12345, 'Alex Exemplo', id FROM garages WHERE code = 'GAR01'
UNION ALL
SELECT 20000 + n, 'Motorista Demo ' || n, g.id
FROM generate_series(1, 29) AS s(n)
JOIN garages g ON g.code = 'GAR0' || (1 + (n - 1) % 3);

INSERT INTO vehicles (prefix, garage_id)
SELECT '40512', id FROM garages WHERE code = 'GAR01'
UNION ALL
SELECT (41000 + n)::text, g.id
FROM generate_series(1, 19) AS s(n)
JOIN garages g ON g.code = 'GAR0' || (1 + (n - 1) % 3);

INSERT INTO trips (
    external_id, garage_id, line_code, origin_code, destination_code,
    departure_at, arrival_at, rest_until, status, source_updated_at
)
SELECT
    'V20261201001', id, 'L1020', 'CBA', 'GYN',
    TIMESTAMPTZ '2026-12-02 00:00:00+00',
    TIMESTAMPTZ '2026-12-02 14:00:00+00',
    TIMESTAMPTZ '2026-12-02 22:00:00+00',
    'scheduled', TIMESTAMPTZ '2026-11-30 14:05:00+00'
FROM garages WHERE code = 'GAR01';

-- Three trips per slot, eight hours between slots. Each allocated pair is
-- reused at least three slots later, after the five-hour trip and eight-hour rest.
WITH routes (slot_group, garage_code, line_code, origin_code, destination_code) AS (
    VALUES
        (0, 'GAR01', 'L1020', 'CBA', 'GYN'),
        (1, 'GAR02', 'L2040', 'PVH', 'MAO'),
        (2, 'GAR03', 'L3060', 'FOR', 'BSB')
), slots AS (
    SELECT n, (n - 1) / 3 AS slot,
        TIMESTAMPTZ '2026-12-01 10:00:00+00' + ((n - 1) / 3) * INTERVAL '8 hours' AS departure_at
    FROM generate_series(1, 59) AS s(n)
)
INSERT INTO trips (
    external_id, garage_id, line_code, origin_code, destination_code,
    departure_at, arrival_at, rest_until, status, source_updated_at, driver_id, vehicle_id
)
SELECT
    'DEMO' || lpad(n::text, 5, '0'), g.id, r.line_code, r.origin_code, r.destination_code,
    s.departure_at, s.departure_at + INTERVAL '5 hours', s.departure_at + INTERVAL '13 hours',
    CASE WHEN n >= 50 THEN 'cancelled' ELSE 'scheduled' END,
    TIMESTAMPTZ '2026-11-30 14:05:00+00', d.id, v.id
FROM slots s
JOIN routes r ON r.slot_group = s.slot % 3
JOIN garages g ON g.code = r.garage_code
LEFT JOIN drivers d ON n <= 20 AND d.registration = 20001 + (n - 1) % 10
LEFT JOIN vehicles v ON n <= 20 AND v.prefix = (41001 + (n - 1) % 10)::text;

-- +goose Down
DELETE FROM trips
WHERE external_id = 'V20261201001'
    OR external_id IN (SELECT 'DEMO' || lpad(n::text, 5, '0') FROM generate_series(1, 59) AS s(n));

DELETE FROM vehicles
WHERE prefix = '40512'
    OR prefix IN (SELECT (41000 + n)::text FROM generate_series(1, 19) AS s(n));

DELETE FROM drivers
WHERE registration = 12345 OR registration BETWEEN 20001 AND 20029;

DELETE FROM terminals WHERE code IN ('BSB', 'GYN', 'FOR', 'CBA', 'PVH', 'MAO');
DELETE FROM garages WHERE code IN ('GAR01', 'GAR02', 'GAR03');
