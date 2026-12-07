-- +goose Up
-- Each pending email has its own host set. Sent batches remain immutable, so
-- later refusals can start another batch without resending earlier hosts.
CREATE TABLE module_egress_mail_batches (
 mail_id TEXT PRIMARY KEY REFERENCES mail_outbox(id),
 module_id TEXT NOT NULL,
 day TEXT NOT NULL,
 user_id TEXT NOT NULL,
 hosts TEXT NOT NULL
);
CREATE INDEX module_egress_mail_batches_day ON module_egress_mail_batches(module_id,day,user_id);

-- +goose Down
DROP TABLE module_egress_mail_batches;
