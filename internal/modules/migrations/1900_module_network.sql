-- +goose Up
-- Marketplace safety uses 1900-1949, after the alpha release migrations.
-- Network decisions live beside scope decisions. The reserved network: prefix is
-- never issued in an API token. Backfill the running package, not a pending update.
INSERT INTO module_permissions
(id, created_at, updated_at, created_by, module_id, scope, required, decision, decided_by, decided_at)
SELECT md5(m.id || ':network:' || n.entry::text), m.created_at, m.updated_at, m.created_by,
       m.id, 'network:' || (n.entry->>'host') || ':' ||
       CASE WHEN n.entry->>'host' = '*' THEN '0' ELSE COALESCE(n.entry->>'port', '443') END,
       CASE WHEN n.entry->>'required' = 'false' THEN 0 ELSE 1 END,
       'approved', m.created_by, m.updated_at
FROM modules m JOIN module_packages p ON p.id = m.package_id
CROSS JOIN LATERAL jsonb_array_elements(
 CASE WHEN p.manifest::jsonb->'network' IS NULL OR p.manifest::jsonb->'network' = 'null'::jsonb
 THEN '[{"host":"*","reason":"This module does not list the internet addresses it uses."}]'::jsonb
 ELSE p.manifest::jsonb->'network' END) AS n(entry)
WHERE m.status IN ('installed', 'disabled')
ON CONFLICT (module_id, scope) DO NOTHING;

-- Durable notification suppression survives restarts. Audit is still per refusal.
CREATE TABLE module_egress_notices (
 module_id TEXT NOT NULL,
 host TEXT NOT NULL,
 day TEXT NOT NULL,
 PRIMARY KEY (module_id, host, day)
);

-- +goose Down
SELECT 1;
