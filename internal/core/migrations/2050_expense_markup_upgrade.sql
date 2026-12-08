-- +goose Up
-- Expense markup became the firm's option (billing.expense_markup_enabled, default off).
-- Before it, every new expense took billing.expense_markup_percent. A firm that had stored
-- a nonzero percent keeps marking up: this one-time step stores the option as on for it.
-- It cannot be read from the settings later, because the registry deletes a setting that
-- is set back to its default. No expense record changes. A new installation has no
-- settings rows when the migrations run, so markup stays off there.
INSERT INTO settings (id, created_at, updated_at, created_by, key, value)
SELECT '01a252f3-3400-7001-8000-000000000802', 1796688000000000, 1796688000000000,
       '019b76da-a800-7000-8000-000000000001', 'billing.expense_markup_enabled', 'true'
WHERE EXISTS (SELECT 1 FROM settings WHERE key = 'billing.expense_markup_percent' AND value ~ '[1-9]')
  AND NOT EXISTS (SELECT 1 FROM settings WHERE key = 'billing.expense_markup_enabled');

-- +goose Down
DELETE FROM settings WHERE id = '01a252f3-3400-7001-8000-000000000802';
