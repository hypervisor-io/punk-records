package region

import (
	"context"
	"strings"

	"github.com/hypervisor-io/punk-records/internal/store"
)

// Handoff is one event from the durable claim, inbox or task history.
// A message ACK is distinct from a task outcome and never changes the inbox.
type Handoff struct {
	At     string `json:"at"`
	Kind   string `json:"kind"`
	Actor  string `json:"actor"`
	Key    string `json:"key,omitempty"`
	Peer   string `json:"peer,omitempty"`
	Detail string `json:"detail,omitempty"`
}

func (s *Store) Handoffs(ctx context.Context, ns string, limit int) ([]Handoff, error) {
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	rows, err := s.db.Reader().QueryContext(ctx, s.db.Rebind(`
 SELECT at, kind, actor, item, peer, detail FROM (
  SELECT claimed_at AS at, 'claimed' AS kind, holder AS actor, key AS item, '' AS peer, '' AS detail
    FROM work_claims WHERE namespace=$1
  UNION ALL
  SELECT CASE WHEN released_at IS NULL OR expires_at<released_at THEN expires_at ELSE released_at END,
    CASE WHEN released_at IS NULL OR expires_at<released_at THEN 'expired' ELSE 'released' END, holder, key, '', ''
    FROM work_claims WHERE namespace=$1 AND (released_at IS NOT NULL OR expires_at<=$2)
  UNION ALL
  SELECT created_at, 'sent', sender, task_id, recipient, substr(body,1,240) FROM agent_messages WHERE namespace=$1
  UNION ALL
  SELECT acked_at, 'acknowledged', recipient, task_id, sender, '' FROM agent_messages
    WHERE namespace=$1 AND acked_at IS NOT NULL
  UNION ALL
  SELECT m.created_at, 'status', COALESCE(NULLIF(m.author,''),m.writer), m.key, '',
         CASE WHEN m.action='tombstone' THEN 'Status removed' ELSE substr(m.body,1,240) END
    FROM memories m JOIN namespaces n ON n.id=m.namespace_id
    WHERE n.name=$1 AND m.key LIKE '/tasks/%/status'
 ) events ORDER BY at DESC, kind, item, actor, peer, detail LIMIT $3`), ns, store.TimeToDB(s.now()), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := []Handoff{}
	for rows.Next() {
		var e Handoff
		if err := rows.Scan(&e.At, &e.Kind, &e.Actor, &e.Key, &e.Peer, &e.Detail); err != nil {
			return nil, err
		}
		switch e.Kind {
		case "sent", "acknowledged":
			if e.Key != "" && !strings.HasPrefix(e.Key, "/tasks/") {
				e.Key = "/tasks/" + e.Key
			}
		case "status":
			e.Key = strings.TrimSuffix(e.Key, "/status")
		}
		events = append(events, e)
	}
	return events, rows.Err()
}
