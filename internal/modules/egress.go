package modules

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/marketplace"
)

// EgressModules reads one current snapshot, including disabled modules. The joined
// approvals avoid per-module queries and stale Installed cache entries.
func (s *Service) EgressModules(ctx context.Context) ([]*Installed, error) {
	rows, err := s.q(ctx).QueryContext(ctx, `SELECT m.id, m.enabled, p.manifest,
 COALESCE(json_agg(mp.scope) FILTER (WHERE mp.scope IS NOT NULL), '[]'),
 (SELECT COALESCE(json_object_agg(ms.key,ms.value), '{}') FROM core.module_settings ms WHERE ms.module_id=m.id)
 FROM core.modules m JOIN core.module_packages p ON p.id=m.package_id
 LEFT JOIN core.module_permissions mp ON mp.module_id=m.id AND mp.decision='approved' AND (mp.scope LIKE 'network:%' OR mp.scope LIKE 'network-setting:%')
 WHERE m.status IN ('installed','disabled') GROUP BY m.id,p.id ORDER BY m.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Installed{}
	for rows.Next() {
		var in Installed
		var enabled int
		var manifest, scopes, saved string
		if err := rows.Scan(&in.ID, &enabled, &manifest, &scopes, &saved); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(manifest), &in.Manifest); err != nil {
			return nil, err
		}
		var approved []string
		if err := json.Unmarshal([]byte(scopes), &approved); err != nil {
			return nil, err
		}
		stored := map[string]string{}
		if err := json.Unmarshal([]byte(saved), &stored); err != nil {
			return nil, err
		}
		in.NetworkSettings = map[string]string{}
		in.Enabled = enabled == one
		in.ApprovedNetwork = []NetworkEntry{}
		grants := map[string]bool{}
		for _, scope := range approved {
			grants[scope] = true
		}
		for _, entry := range in.Manifest.EffectiveNetwork() {
			if grants[entry.approvalScope()] {
				in.ApprovedNetwork = append(in.ApprovedNetwork, entry)
				if entry.HostSetting != "" {
					value, exists := stored[entry.HostSetting]
					if exists {
						for _, spec := range in.Manifest.Settings {
							if spec.Key == entry.HostSetting && spec.Secret {
								value, err = s.open(value)
								if err != nil {
									return nil, err
								}
								break
							}
						}
						in.NetworkSettings[entry.HostSetting] = value
					}
				}
			}
		}
		out = append(out, &in)
	}
	return out, rows.Err()
}

// AuditEgressDenied records at most one refusal per module, host and UTC day. Its
// marker, refusal count and append-only audit row commit together, independently
// of notifications and including across core replicas.
func (s *Service) AuditEgressDenied(ctx context.Context, id, host string) error {
	if id == "" {
		return nil
	}
	host = marketplace.SanitizeEgressHost(host)
	day := s.now().Format("2006-01-02")
	return s.commit(ctx, func(ctx context.Context) error {
		if _, err := s.q(ctx).ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "egress:"+id+":"+day); err != nil {
			return err
		}
		var audited bool
		err := s.q(ctx).QueryRowContext(ctx, `SELECT audited FROM core.module_egress_notices WHERE module_id=$1 AND host=$2 AND day=$3`, id, host, day).Scan(&audited)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		_, err = s.q(ctx).ExecContext(ctx, `INSERT INTO core.module_egress_notices (module_id,host,day,audited,refusals)
 VALUES ($1,$2,$3,TRUE,1) ON CONFLICT (module_id,host,day) DO UPDATE
 SET audited=TRUE, refusals=module_egress_notices.refusals+1`, id, host, day)
		if err != nil || audited {
			return err
		}
		return s.audit(ctx, domain.Principal{UserID: domain.SystemUserID, Source: domain.SourceSystem}, id, "egress_denied", "", host, "The connection was blocked.")
	})
}
