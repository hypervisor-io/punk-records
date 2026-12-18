package memory

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/hypervisor-io/punk-records/internal/store"
)

// Version 2 keeps revision fields at the top level for existing JSONL
// readers. A line with a link object represents one edge instead. Keys
// and IDs survive a transfer, the namespace always comes from the caller.
const exportVersion = 2

type exportRecord struct {
	Version   int     `json:"version"`
	CreatedAt string  `json:"created_at"`
	ValidAt   string  `json:"valid_at"`
	InvalidAt *string `json:"invalid_at,omitempty"`
	Embedding []byte  `json:"embedding,omitempty"`

	ID             string          `json:"id,omitempty"`
	Key            string          `json:"key,omitempty"`
	Action         string          `json:"action,omitempty"`
	Body           string          `json:"body,omitempty"`
	Attributes     json.RawMessage `json:"attributes,omitempty"`
	Author         string          `json:"author,omitempty"`
	Writer         string          `json:"writer,omitempty"`
	TaskID         string          `json:"task_id,omitempty"`
	SourceRef      string          `json:"source_ref,omitempty"`
	Confidence     float64         `json:"confidence,omitempty"`
	ExpiresAt      *string         `json:"expires_at,omitempty"`
	Importance     float64         `json:"importance,omitempty"`
	AccessCount    int64           `json:"access_count,omitempty"`
	FeedbackWeight *float64        `json:"feedback_weight,omitempty"`
	Reinforcements int64           `json:"reinforcements,omitempty"`

	Link *exportLink `json:"link,omitempty"`
}

type exportLink struct {
	FromKey     string  `json:"from_key"`
	ToKey       string  `json:"to_key"`
	LinkType    string  `json:"link_type"`
	Weight      float64 `json:"weight"`
	Description string  `json:"description,omitempty"`
}

// ExportJSONL streams revisions (including tombstones), then typed links
// (including closed edges). Both reads see the same database snapshot.
func (s *Store) ExportJSONL(ctx context.Context, ns string, w io.Writer) error {
	opts := &sql.TxOptions{ReadOnly: true}
	if s.db.Driver == "postgres" {
		opts.Isolation = sql.LevelRepeatableRead
	}
	tx, err := s.db.Reader().BeginTx(ctx, opts)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	// Links are keyed by namespace name and can predate the first fact.
	var exists bool
	if err := tx.QueryRowContext(ctx, s.db.Rebind(`
		SELECT EXISTS(SELECT 1 FROM namespaces WHERE name = $1)
		    OR EXISTS(SELECT 1 FROM memory_links WHERE namespace = $1)`), ns).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("memory: namespace %q not found", ns)
	}
	enc := json.NewEncoder(w)
	if err := s.exportRevisions(ctx, tx, ns, enc); err != nil {
		return fmt.Errorf("export revisions: %w", err)
	}
	if err := s.exportLinks(ctx, tx, ns, enc); err != nil {
		return fmt.Errorf("export links: %w", err)
	}
	return tx.Commit()
}

// Order text by bytes on both engines, including on Postgres installations
// with a locale-specific collation. This keeps verification deterministic.
func (s *Store) exportOrder(column string) string {
	if s.db.Driver == "postgres" {
		return column + ` COLLATE "C"`
	}
	return column
}

func (s *Store) exportRevisions(ctx context.Context, tx *sql.Tx, ns string, enc *json.Encoder) error {
	rows, err := tx.QueryContext(ctx, s.db.Rebind(`
		SELECT `+factCols+`, m.embedding
		FROM memories m WHERE m.namespace_id = (SELECT id FROM namespaces WHERE name = $1)
		ORDER BY m.created_at, `+s.exportOrder("m.id")), ns)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		rec := exportRecord{Version: exportVersion}
		var attrs string
		if err := rows.Scan(&rec.ID, &rec.Key, &rec.Action, &rec.Body, &attrs, &rec.Author,
			&rec.CreatedAt, &rec.Writer, &rec.TaskID, &rec.SourceRef, &rec.Confidence,
			&rec.ValidAt, &rec.InvalidAt, &rec.ExpiresAt, &rec.Importance, &rec.AccessCount,
			&rec.FeedbackWeight, &rec.Reinforcements, &rec.Embedding); err != nil {
			return err
		}
		if attrs != "" && attrs != "{}" {
			rec.Attributes = json.RawMessage(attrs)
		}
		if err := enc.Encode(rec); err != nil {
			return err
		}
	}
	return rows.Err()
}

func (s *Store) exportLinks(ctx context.Context, tx *sql.Tx, ns string, enc *json.Encoder) error {
	rows, err := tx.QueryContext(ctx, s.db.Rebind(`
		SELECT created_at, COALESCE(valid_at, created_at), invalid_at, embedding,
		       from_key, to_key, link_type, weight, COALESCE(description, '')
		FROM memory_links WHERE namespace = $1
		ORDER BY `+s.exportOrder("from_key")+", "+s.exportOrder("to_key")+", "+s.exportOrder("link_type")), ns)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var edge exportLink
		rec := exportRecord{Version: exportVersion, Link: &edge}
		if err := rows.Scan(&rec.CreatedAt, &rec.ValidAt, &rec.InvalidAt, &rec.Embedding,
			&edge.FromKey, &edge.ToKey, &edge.LinkType, &edge.Weight, &edge.Description); err != nil {
			return err
		}
		if err := enc.Encode(rec); err != nil {
			return err
		}
	}
	return rows.Err()
}

// ImportReport counts records (revisions plus links). Legacy rows lack
// information that cannot be reconstructed, such as original expiry.
type ImportReport struct {
	Imported, Skipped, Blocked int
	Legacy, Redacted           int
}

func (s *Store) ImportJSONL(ctx context.Context, ns string, r io.Reader) (imported, skipped, blocked int, err error) {
	result, err := s.ImportJSONLWithReport(ctx, ns, r)
	return result.Imported, result.Skipped, result.Blocked, err
}

// ImportJSONLWithReport applies one transaction, including the destination
// policy and its defense audits. A malformed line rolls back every record.
func (s *Store) ImportJSONLWithReport(ctx context.Context, ns string, r io.Reader) (ImportReport, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 64*1024*1024)
	var report ImportReport
	err := s.db.WithTx(ctx, func(tx *sql.Tx) error {
		nsID, err := s.ensureNamespace(ctx, tx, ns)
		if err != nil {
			return err
		}
		line := 0
		for sc.Scan() {
			line++
			if len(sc.Bytes()) == 0 {
				continue
			}
			var rec exportRecord
			if err := json.Unmarshal(sc.Bytes(), &rec); err != nil {
				return fmt.Errorf("line %d: %w", line, err)
			}
			if err := s.importRecord(ctx, tx, ns, nsID, &rec, &report); err != nil {
				return fmt.Errorf("line %d: %w", line, err)
			}
		}
		if err := sc.Err(); err != nil {
			return fmt.Errorf("line %d: %w", line+1, err)
		}
		return nil
	})
	if err != nil {
		return ImportReport{}, err
	}
	return report, nil
}

func (rec *exportRecord) validate() error {
	switch rec.Version {
	case 0, 1: // original exports were unversioned
		if rec.ValidAt == "" {
			rec.ValidAt = rec.CreatedAt
		}
	case exportVersion:
	default:
		return fmt.Errorf("unsupported JSONL version %d", rec.Version)
	}
	for _, stamp := range []*string{&rec.CreatedAt, &rec.ValidAt, rec.InvalidAt, rec.ExpiresAt} {
		if stamp != nil {
			if _, err := store.TimeFromDB(*stamp); err != nil {
				return err
			}
		}
	}
	if edge := rec.Link; edge != nil {
		if rec.Version != exportVersion || rec.ID != "" || rec.Key != "" || rec.Action != "" {
			return errors.New("expected one versioned link or one revision")
		}
		if err := ValidateKey(edge.FromKey); err != nil {
			return err
		}
		if err := ValidateKey(edge.ToKey); err != nil {
			return err
		}
		// Entity extraction stores a running count on co_occurs edges.
		if edge.Weight <= 0 || edge.Weight > 1 && edge.LinkType != "co_occurs" {
			return errors.New("invalid link weight")
		}
		return ValidateLinkType(edge.LinkType)
	}
	if rec.ID == "" {
		return errors.New("missing revision id")
	}
	if err := ValidateKey(rec.Key); err != nil {
		return err
	}
	switch rec.Action {
	case "add", "update", "tombstone":
	default:
		return fmt.Errorf("bad action %q", rec.Action)
	}
	if len(rec.Attributes) == 0 {
		rec.Attributes = json.RawMessage("{}")
	} else if rec.Attributes[0] != '{' {
		return errors.New("attributes must be a JSON object")
	}
	return nil
}

func (s *Store) importRecord(ctx context.Context, tx *sql.Tx, ns string, nsID int64, rec *exportRecord, report *ImportReport) error {
	if err := rec.validate(); err != nil {
		return err
	}
	if rec.Version < exportVersion {
		report.Legacy++
	}
	key, text := rec.Key, &rec.Body
	if rec.Link != nil {
		key, text = rec.Link.FromKey, &rec.Link.Description
	}
	var audit defenseAudit
	*text, audit = s.defendBody(ns, *text)
	if audit.blocked {
		report.Blocked++
		return s.auditDefenseTx(ctx, tx, ns, key, audit)
	}
	if len(audit.labels) > 0 {
		rec.Embedding = nil // computed from the original, unredacted text
	}

	var res sql.Result
	var err error
	if edge := rec.Link; edge != nil {
		res, err = tx.ExecContext(ctx, s.db.Rebind(`
			INSERT INTO memory_links (namespace, from_key, to_key, link_type, weight,
				description, created_at, valid_at, invalid_at, embedding)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
			ON CONFLICT (namespace, from_key, to_key, link_type) DO NOTHING`),
			ns, edge.FromKey, edge.ToKey, edge.LinkType, edge.Weight, nullableString(edge.Description),
			rec.CreatedAt, rec.ValidAt, rec.InvalidAt, rec.Embedding)
	} else {
		res, err = s.importRevision(ctx, tx, nsID, rec)
	}
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		report.Skipped++
		return nil
	}
	report.Imported++
	if len(audit.labels) > 0 {
		report.Redacted++
	}
	return s.auditDefenseTx(ctx, tx, ns, key, audit)
}

func (s *Store) importRevision(ctx context.Context, tx *sql.Tx, nsID int64, rec *exportRecord) (sql.Result, error) {
	// Legacy exports omitted both interval endpoints. Use creation order
	// per key, including tombstones, even across out-of-order batches.
	if rec.Version < exportVersion && rec.InvalidAt == nil {
		if err := tx.QueryRowContext(ctx, s.db.Rebind(`
			SELECT MIN(created_at) FROM memories
			WHERE namespace_id = $1 AND key = $2 AND (created_at, id) > ($3, $4)`),
			nsID, rec.Key, rec.CreatedAt, rec.ID).Scan(&rec.InvalidAt); err != nil {
			return nil, err
		}
	}
	attrs := string(rec.Attributes)
	res, err := tx.ExecContext(ctx, s.db.Rebind(`
		INSERT INTO memories (id, namespace_id, key, action, body, attributes, author, created_at,
			writer, task_id, source_ref, confidence, valid_at, invalid_at, expiration_date,
			importance, access_count, feedback_weight, reinforcements, embedding, content_hash)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,COALESCE($18,0.5),$19,$20,$21)
		ON CONFLICT (id) DO NOTHING`),
		rec.ID, nsID, rec.Key, rec.Action, rec.Body, attrs, rec.Author, rec.CreatedAt,
		rec.Writer, nullableString(rec.TaskID), rec.SourceRef, rec.Confidence, rec.ValidAt, rec.InvalidAt, rec.ExpiresAt,
		rec.Importance, rec.AccessCount, rec.FeedbackWeight, rec.Reinforcements, rec.Embedding,
		contentHash(rec.Key, rec.Body, attrs))
	if err != nil {
		return nil, err
	}
	if rec.Version < exportVersion {
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return res, err
		}
		_, err = tx.ExecContext(ctx, s.db.Rebind(`
			UPDATE memories SET invalid_at = $1 WHERE namespace_id = $2 AND key = $3
			  AND (created_at, id) < ($4, $5) AND (invalid_at IS NULL OR invalid_at > $1)`),
			rec.ValidAt, nsID, rec.Key, rec.CreatedAt, rec.ID)
	}
	return res, err
}

// VerifyJSONL compares an unmodified current-format export with the full
// destination snapshot. Hashing both streams keeps memory use independent
// of namespace size and avoids printing sensitive records on a mismatch.
func (s *Store) VerifyJSONL(ctx context.Context, ns string, source io.Reader) error {
	want, got := sha256.New(), sha256.New()
	if _, err := io.Copy(want, source); err != nil {
		return fmt.Errorf("read original export: %w", err)
	}
	if err := s.ExportJSONL(ctx, ns, got); err != nil {
		return err
	}
	if !bytes.Equal(want.Sum(nil), got.Sum(nil)) {
		return fmt.Errorf("namespace %q differs from the supplied export. Check for skipped, blocked, redacted or changed records and use an unmodified v%d export", ns, exportVersion)
	}
	return nil
}
