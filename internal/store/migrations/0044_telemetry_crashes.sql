-- Crashes: exceptions the app reports, kept unless a person turns it off.
ALTER TABLE telemetry_settings ADD COLUMN crashes INTEGER NOT NULL DEFAULT 1;
