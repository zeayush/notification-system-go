-- The demo scope (Day 6): an API key the web push demo page can ship to the
-- browser. It may only register devices for demo_ users (internal/httpapi).

-- +goose Up

ALTER TABLE api_clients DROP CONSTRAINT api_clients_scopes_check;
ALTER TABLE api_clients ADD CONSTRAINT api_clients_scopes_check
  CHECK (scopes <@ ARRAY['send','admin','demo']::TEXT[]);

-- +goose Down

DELETE FROM api_clients WHERE 'demo' = ANY (scopes);
ALTER TABLE api_clients DROP CONSTRAINT api_clients_scopes_check;
ALTER TABLE api_clients ADD CONSTRAINT api_clients_scopes_check
  CHECK (scopes <@ ARRAY['send','admin']::TEXT[]);
