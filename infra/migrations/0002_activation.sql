-- One authority transaction for placement capacity, launch intent and ownership.
CREATE TABLE IF NOT EXISTS activation_fleet (
    singleton BOOLEAN PRIMARY KEY DEFAULT TRUE CHECK (singleton),
    snapshot JSONB NOT NULL
);
ALTER TABLE sessions ADD COLUMN IF NOT EXISTS activation_request JSONB;
ALTER TABLE sessions ADD COLUMN IF NOT EXISTS activation_receipt JSONB;
