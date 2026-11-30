package tasks

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

// Shape observed in the authorized installed V1 database. All rows below are synthetic.
func TestInstalledSchemaUpgradePreservesReceiptsAndSpawns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tasks.sqlite")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TABLE agents (id TEXT PRIMARY KEY,parent_id TEXT NOT NULL,name TEXT NOT NULL,status TEXT NOT NULL,result TEXT NOT NULL DEFAULT '',error TEXT NOT NULL DEFAULT '',parent_destination TEXT NOT NULL DEFAULT '',UNIQUE(parent_id,name));
CREATE TABLE jobs (id TEXT PRIMARY KEY,name TEXT NOT NULL,prompt TEXT NOT NULL,conversation_id TEXT NOT NULL,destination TEXT NOT NULL,timezone TEXT NOT NULL,missed_policy TEXT NOT NULL,interval_ns INTEGER NOT NULL,next_ns INTEGER NOT NULL,enabled INTEGER NOT NULL,cancelled INTEGER NOT NULL DEFAULT 0,kind TEXT NOT NULL DEFAULT 'once',cron TEXT NOT NULL DEFAULT '',overlap_policy TEXT NOT NULL DEFAULT 'skip',dst_policy TEXT NOT NULL DEFAULT 'cron_standard',watch_spec TEXT NOT NULL DEFAULT '',watch_state TEXT NOT NULL DEFAULT '',watch_initialized INTEGER NOT NULL DEFAULT 0);
CREATE TABLE work (id TEXT PRIMARY KEY,sender_id TEXT NOT NULL DEFAULT '',conversation_id TEXT NOT NULL,dedup_key TEXT,job_id TEXT NOT NULL DEFAULT '',prompt TEXT NOT NULL,status TEXT NOT NULL,result TEXT NOT NULL DEFAULT '',error TEXT NOT NULL DEFAULT '',scheduled_ns INTEGER NOT NULL,created_ns INTEGER NOT NULL,destination TEXT NOT NULL DEFAULT '',delivery_status TEXT NOT NULL DEFAULT '',delivery_error TEXT NOT NULL DEFAULT '',delivery_text TEXT NOT NULL DEFAULT '',delivery_after_ns INTEGER NOT NULL DEFAULT 0,kind TEXT NOT NULL DEFAULT 'engine',watch_spec TEXT NOT NULL DEFAULT '',notified INTEGER NOT NULL DEFAULT 0,UNIQUE(sender_id,conversation_id,dedup_key));
 INSERT INTO agents(id,parent_id,name,status,result) VALUES('prior-child','parent','prior','completed','preserved');
 INSERT INTO work(id,conversation_id,prompt,status,scheduled_ns,created_ns,result) VALUES('receipt','prior-child','synthetic','completed',1,1,'preserved');`)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	cfg := Config{Path: path, Engine: newFake()}
	for i := 0; i < 2; i++ {
		s, err := Open(cfg)
		if err != nil {
			t.Fatal(err)
		}
		got, err := s.Collect(context.Background(), "parent")
		if err != nil || len(got) < 1 || got[0].Result != "preserved" {
			t.Fatalf("receipt lost: %+v %v", got, err)
		}
		if i == 0 {
			if _, err = s.Spawn(context.Background(), "new-parent", "probe", "synthetic prompt"); err != nil {
				t.Fatal(err)
			}
			if err = s.notifyParents(context.Background()); err != nil {
				t.Fatal(err)
			}
		}
		if err = s.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
