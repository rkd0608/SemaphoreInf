-- Latest supply diagnostic per controller and placement. Expiry is never extended by a read.
CREATE TABLE IF NOT EXISTS app_provider_supply (
    member_id text NOT NULL REFERENCES app_members(member_id),
    placement text NOT NULL,
    member_epoch bigint NOT NULL,
    observed_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL,
    snapshot jsonb NOT NULL,
    PRIMARY KEY (member_id, placement),
    CHECK (expires_at > observed_at AND expires_at <= observed_at + interval '5 minutes')
);
