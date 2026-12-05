package store

import (
	"database/sql"
	"path/filepath"
	"testing"
)

func TestSchemaFiveHarnessMigrationAndReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TABLE sessions(id TEXT PRIMARY KEY,room TEXT NOT NULL,cc TEXT,state TEXT NOT NULL,created INTEGER NOT NULL);
CREATE TABLE adopted_topics(native TEXT PRIMARY KEY, user TEXT NOT NULL, room TEXT UNIQUE, session TEXT, thread TEXT NOT NULL DEFAULT '', root TEXT UNIQUE, work TEXT NOT NULL, holder_pid INTEGER NOT NULL DEFAULT 0, holder_started INTEGER NOT NULL DEFAULT 0, state TEXT NOT NULL, harness TEXT NOT NULL DEFAULT '', created INTEGER NOT NULL, updated INTEGER NOT NULL);
INSERT INTO sessions VALUES ('local-a','room-a','native-a','open',1),('local-c','room-c','native-c','open',1);
INSERT INTO adopted_topics (native,user,room,session,work,state,harness,created,updated) VALUES ('native-a','owner','room-a','local-a','/project','open','agy',1,1);
PRAGMA user_version=5;`)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	agy, err := s.SessionForHarness("room-a", "codex")
	if err != nil || agy.Harness != "agy" || agy.CCID != "native-a" {
		t.Fatal(agy, err)
	}
	ordinary, err := s.SessionForHarness("room-c", "codex")
	if err != nil || ordinary.Harness != "claude" {
		t.Fatal(ordinary, err)
	}
	fresh, err := s.NewHarnessSession("room-c", "codex")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.NewHarnessSession("room-c", "invalid"); err == nil {
		t.Fatal("invalid harness accepted")
	}
	if err = s.SetHarnessModel("room-c", fresh.ID, "codex", "gpt-test"); err != nil {
		t.Fatal(err)
	}
	for _, bad := range [][3]string{{"room-a", fresh.ID, "codex"}, {"room-c", fresh.ID, "agy"}, {"room-c", ordinary.ID, "claude"}} {
		if err = s.SetHarnessModel(bad[0], bad[1], bad[2], "other"); err == nil {
			t.Fatal("selection accepted outside active session", bad)
		}
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	current, err := s.SessionForHarness("room-c", "agy")
	if err != nil || current.Harness != "codex" || current.ID != fresh.ID || current.HarnessModel != "gpt-test" {
		t.Fatal(current, err)
	}
	original, err := s.Resume("room-c", ordinary.ID)
	if err != nil || original.Harness != "claude" || original.CCID != "native-c" {
		t.Fatal(original, err)
	}
}
