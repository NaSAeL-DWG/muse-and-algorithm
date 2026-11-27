-- +goose Up
CREATE TABLE service_log_settings (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    file_enabled INTEGER NOT NULL DEFAULT 0 CHECK (file_enabled IN (0, 1))
);
INSERT INTO service_log_settings(id, file_enabled) VALUES(1, 0);

-- +goose Down
DROP TABLE service_log_settings;
