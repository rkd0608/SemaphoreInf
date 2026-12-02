-- Staging's API, controller and gateways connect as the migration role (sema).
-- Set its default for future sessions as well as the pgpool runtime setting.
-- Existing sessions retain their startup parameter until they reconnect.
ALTER ROLE CURRENT_USER SET idle_in_transaction_session_timeout = '5s';
