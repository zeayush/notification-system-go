-- The four categories and their default channel matrix. Re-runnable.
-- Templates are NOT seeded here: cmd/migrate loads them through the validator (A21).

-- +goose Up

INSERT INTO categories (name, mandatory) VALUES
  ('security',      true),
  ('transactional', false),
  ('reminders',     false),
  ('marketing',     false)
ON CONFLICT (name) DO NOTHING;

INSERT INTO category_defaults (category, channel, enabled) VALUES
  ('security',      'push',  true), ('security',      'email', true), ('security',      'sms', true),
  ('transactional', 'push',  true), ('transactional', 'email', true), ('transactional', 'sms', true),
  ('reminders',     'push',  true), ('reminders',     'email', true), ('reminders',     'sms', false),
  ('marketing',     'push',  true), ('marketing',     'email', true), ('marketing',     'sms', false)
ON CONFLICT (category, channel) DO NOTHING;

-- +goose Down

DELETE FROM category_defaults WHERE category IN ('security','transactional','reminders','marketing');
DELETE FROM categories WHERE name IN ('security','transactional','reminders','marketing');
