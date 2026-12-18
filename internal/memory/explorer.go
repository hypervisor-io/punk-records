package memory

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/hypervisor-io/punk-records/internal/store"
)

// ExplorerHit is a preview. The full body lives on the exact-key history route.
type ExplorerHit struct {
	RecentFact
	Score float64 `json:"score"`
}

type ExplorerPage struct {
	Facts  []ExplorerHit `json:"facts"`
	More   bool          `json:"more"`
	Method string        `json:"method"`
	Terms  string        `json:"terms"`
	From   string        `json:"from,omitempty"`
	Until  string        `json:"until,omitempty"`
}

// Explore uses lexical scores for an operator's query. Session and date
// selection precede the cutoff. Browsing does not train access-count boosts.
func (s *Store) Explore(ctx context.Context, ns, q string, sessions bool, limit, offset int) (ExplorerPage, error) {
	page := ExplorerPage{Facts: []ExplorerHit{}}
	if limit < 1 || limit > 200 || offset < 0 {
		return page, fmt.Errorf("invalid explorer page")
	}
	now := s.now()
	from, until, clean, window := ParseTemporal(q, now)
	if window && clean != "" {
		page.From, page.Until = store.TimeToDB(from), store.TimeToDB(until)
		q = clean
	}
	// Scores have different scales, but higher is always better in this view.
	source, match, score := "memories_fts JOIN memories m ON m.rowid = memories_fts.rowid", "memories_fts MATCH $2", "-memories_fts.rank"
	page.Method, page.Terms = "BM25", SanitizeFTS(q)
	if s.db.Driver == "postgres" {
		source, match, score = "memories m", "m.body_tsv @@ to_tsquery('english', $2)", "ts_rank(m.body_tsv, to_tsquery('english', $2))"
		page.Method, page.Terms = "ts_rank", SanitizeTSQuery(q)
	}
	if page.Terms == "" {
		return page, nil
	}
	id, ok, err := s.namespaceID(ctx, ns)
	if err != nil || !ok {
		return page, err
	}
	rows, err := s.db.Reader().QueryContext(ctx, s.db.Rebind(`
 SELECT m.key, substr(m.body,1,$9), m.author, m.action, m.created_at, m.importance, `+score+` AS relevance
 FROM `+source+`
 WHERE `+match+` AND m.namespace_id=$1 AND m.action<>'tombstone'
 AND m.id=(SELECT m2.id FROM memories m2
           WHERE m2.namespace_id=m.namespace_id AND m2.key=m.key
           ORDER BY m2.created_at DESC, m2.id DESC LIMIT 1)
 AND (m.expiration_date IS NULL OR m.expiration_date>$3)
 AND ($4=1 OR m.key NOT LIKE '/agent-sessions/%')
 AND ($5='' OR (m.created_at>=$5 AND m.created_at<$6))
 ORDER BY relevance DESC, m.key, m.id LIMIT $7 OFFSET $8`),
		id, page.Terms, store.TimeToDB(now), boolInt(sessions), page.From, page.Until, limit+1, offset, RecentBodyChars)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		if len(page.Facts) == limit {
			page.More = true
			break
		}
		var h ExplorerHit
		if err := rows.Scan(&h.Key, &h.Body, &h.Author, &h.Action, &h.CreatedAt, &h.Importance, &h.Score); err != nil {
			return page, err
		}
		page.Facts = append(page.Facts, h)
	}
	return page, rows.Err()
}

// History returns revisions of exactly one key, including tombstones.
// A prefix read would mix in sibling tasks and silently lose older revisions.
func (s *Store) History(ctx context.Context, ns, key string, limit, offset int) ([]Fact, error) {
	if limit < 1 || limit > 100 || offset < 0 {
		return nil, fmt.Errorf("invalid history page")
	}
	id, ok, err := s.namespaceID(ctx, ns)
	if err != nil || !ok {
		return []Fact{}, err
	}
	rows, err := s.db.Reader().QueryContext(ctx, s.db.Rebind(`SELECT `+factCols+` FROM memories m
 WHERE namespace_id=$1 AND m.key=$2 ORDER BY m.created_at DESC, m.id DESC LIMIT $3 OFFSET $4`), id, key, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return s.scanFacts(ctx, ns, id, rows)
}

type QualityGroup struct {
	Count int      `json:"count"`
	Keys  []string `json:"keys"`
}

type QualityReport struct {
	Stale     QualityGroup `json:"stale"`
	Unused    QualityGroup `json:"unused"`
	Conflicts QualityGroup `json:"conflicts"`
}

// Quality reports evidence for review, never a recommendation to delete.
// Only example keys are bounded. Compute the newest raw write once, matching
// ObservationStale, instead of repeating the query for every observation.
func (s *Store) Quality(ctx context.Context, ns string) (QualityReport, error) {
	var q QualityReport
	id, ok, err := s.namespaceID(ctx, ns)
	if err != nil || !ok {
		return q, err
	}
	rows, err := s.db.Reader().QueryContext(ctx, s.db.Rebind(`
 WITH live AS (
  SELECT m.key, m.created_at, m.access_count,
         CASE WHEN m.key LIKE '/observations/%' THEN m.attributes ELSE '' END AS attrs
  FROM memories m
  WHERE m.namespace_id=$1 AND m.action<>'tombstone'
  AND NOT EXISTS (
    SELECT 1 FROM memories m2 WHERE m2.namespace_id=m.namespace_id AND m2.key=m.key
    AND m2.created_at>=m.created_at AND (m2.created_at>m.created_at OR m2.id>m.id)
  )
  AND (m.expiration_date IS NULL OR m.expiration_date>$2)
 ), raw AS (
  SELECT COALESCE(MAX(created_at),'') AS newest FROM live WHERE key NOT LIKE '/observations/%'
    AND key NOT LIKE '/consolidated/%' AND key NOT LIKE '/mental-models/%' AND key NOT LIKE '/entities/%' AND key NOT LIKE '/summaries/%'
 ), conflicts AS (
  SELECT DISTINCT l.from_key AS key FROM memory_links l
  JOIN live a ON a.key=l.from_key JOIN live b ON b.key=l.to_key
  WHERE l.namespace=$3 AND l.link_type='contradicts' AND l.invalid_at IS NULL
 )
 SELECT f.key, f.created_at, f.attrs, raw.newest, f.access_count, c.key IS NOT NULL
 FROM live f CROSS JOIN raw LEFT JOIN conflicts c ON f.key=c.key
 WHERE f.access_count=0 OR f.key LIKE '/observations/%' OR c.key IS NOT NULL
 ORDER BY f.created_at, f.key`), id, store.TimeToDB(s.now()), ns)
	if err != nil {
		return q, err
	}
	defer rows.Close()
	for rows.Next() {
		var key, at, attrs, newest string
		var hits int64
		var conflict bool
		if err := rows.Scan(&key, &at, &attrs, &newest, &hits, &conflict); err != nil {
			return q, err
		}
		if hits == 0 {
			q.Unused.add(key)
		}
		if conflict {
			q.Conflicts.add(key)
		}
		if attrs != "" {
			var a struct {
				At string `json:"consolidated_at"`
			}
			if json.Unmarshal([]byte(attrs), &a) == nil && a.At != "" {
				if v, e := store.TimeFromDB(a.At); e == nil {
					at = store.TimeToDB(v)
				}
			}
			if newest > at {
				q.Stale.add(key)
			}
		}
	}
	return q, rows.Err()
}

func (g *QualityGroup) add(key string) {
	g.Count++
	if len(g.Keys) < 10 {
		g.Keys = append(g.Keys, key)
	}
}
