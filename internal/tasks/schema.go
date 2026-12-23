package tasks

import (
	"database/sql"
	"fmt"
)

// Additive migrations preserve work receipts and never replay model input.
// Open owns the database lock, so schema changes cannot race another owner.
func migrateSchema(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	additions := map[string][]struct{ name, declaration string }{
		"agents": {{"parent_destination", "TEXT NOT NULL DEFAULT ''"}, {"model", "TEXT NOT NULL DEFAULT ''"}, {"thinking", "TEXT NOT NULL DEFAULT ''"}, {"memory", "TEXT NOT NULL DEFAULT ''"}, {"progress", "TEXT NOT NULL DEFAULT ''"}, {"progress_notified_ns", "INTEGER NOT NULL DEFAULT 0"}, {"deferred_work", "TEXT NOT NULL DEFAULT ''"}, {"parent_epoch", "INTEGER NOT NULL DEFAULT 0"}},
		"jobs":   {{"cancelled", "INTEGER NOT NULL DEFAULT 0"}, {"kind", "TEXT NOT NULL DEFAULT 'once'"}, {"cron", "TEXT NOT NULL DEFAULT ''"}, {"overlap_policy", "TEXT NOT NULL DEFAULT 'skip'"}, {"dst_policy", "TEXT NOT NULL DEFAULT 'cron_standard'"}, {"watch_spec", "TEXT NOT NULL DEFAULT ''"}, {"watch_state", "TEXT NOT NULL DEFAULT ''"}, {"watch_initialized", "INTEGER NOT NULL DEFAULT 0"}, {"delivery_mode", "TEXT NOT NULL DEFAULT 'follow_up'"}, {"source", "TEXT NOT NULL DEFAULT 'agent'"}},
		"work":   {{"sender_id", "TEXT NOT NULL DEFAULT ''"}, {"dedup_key", "TEXT"}, {"job_id", "TEXT NOT NULL DEFAULT ''"}, {"destination", "TEXT NOT NULL DEFAULT ''"}, {"delivery_status", "TEXT NOT NULL DEFAULT ''"}, {"delivery_error", "TEXT NOT NULL DEFAULT ''"}, {"delivery_text", "TEXT NOT NULL DEFAULT ''"}, {"delivery_after_ns", "INTEGER NOT NULL DEFAULT 0"}, {"kind", "TEXT NOT NULL DEFAULT 'engine'"}, {"watch_spec", "TEXT NOT NULL DEFAULT ''"}, {"notified", "INTEGER NOT NULL DEFAULT 0"}, {"notify_parent", "INTEGER NOT NULL DEFAULT 0"}, {"available_ns", "INTEGER NOT NULL DEFAULT 0"}, {"delivery_mode", "TEXT NOT NULL DEFAULT 'follow_up'"}, {"started_ns", "INTEGER NOT NULL DEFAULT 0"}, {"finished_ns", "INTEGER NOT NULL DEFAULT 0"}, {"source", "TEXT NOT NULL DEFAULT ''"}, {"epoch", "INTEGER NOT NULL DEFAULT 0"}, {"failed_seq", "INTEGER NOT NULL DEFAULT 0"}, {"requeued", "INTEGER NOT NULL DEFAULT 0"}},
	}
	for table, columns := range additions {
		rows, err := tx.Query("PRAGMA table_info(" + table + ")")
		if err != nil {
			return err
		}
		present := map[string]bool{}
		for rows.Next() {
			var cid, notNull, pk int
			var name, kind string
			var defaultValue any
			if err = rows.Scan(&cid, &name, &kind, &notNull, &defaultValue, &pk); err != nil {
				rows.Close()
				return err
			}
			present[name] = true
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		for _, column := range columns {
			if !present[column.name] {
				if _, err = tx.Exec("ALTER TABLE " + table + " ADD COLUMN " + column.name + " " + column.declaration); err != nil {
					return fmt.Errorf("tasks migrate %s.%s: %w", table, column.name, err)
				}
			}
		}
	}
	// Older databases gain the outbox columns above. Keep idle polling off completed history.
	if _, err = tx.Exec(`CREATE INDEX IF NOT EXISTS work_delivery ON work(created_ns) WHERE delivery_status='pending';
 CREATE INDEX IF NOT EXISTS work_notify ON work(status,created_ns) WHERE notify_parent<>0 AND notified=0;
 CREATE INDEX IF NOT EXISTS work_failed_jobs ON work(conversation_id,failed_seq) WHERE failed_seq>0;`); err != nil {
		return err
	}
	return tx.Commit()
}
