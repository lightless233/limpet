package main

import (
	"bytes"
	"database/sql"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

const (
	forkRoot   = "aaaaaaaa-aaaa-4aaa-aaaa-aaaaaaaaaaaa"
	forkParent = "bbbbbbbb-bbbb-4bbb-bbbb-bbbbbbbbbbbb"
	forkChild  = "cccccccc-cccc-4ccc-accc-cccccccccccc"
)

func referenceBlob(sid string) []byte {
	return append([]byte{0x32, byte(len(sid))}, sid...)
}

func TestConversationEvidence(t *testing.T) {
	dir, proc := t.TempDir(), t.TempDir()
	if err := os.Mkdir(proc+"/fd", 0700); err != nil {
		t.Fatal(err)
	}
	term := coreTerminal{Labels: map[string]string{"herdr.session_app": "Antigravity", "herdr.session_id": forkRoot}}
	check := func(want string) {
		t.Helper()
		if got := conversationID(dir, proc, term); got != want {
			t.Fatalf("sid %q want %q", got, want)
		}
	}
	check(forkRoot)
	term.Labels["herdr.session_app"] = "codex"
	check("")
	term.Labels["herdr.session_app"] = ""
	for _, bad := range []string{"../bad", "some/path", "a..b", "ab?cd", "a\\bcd"} {
		term.Labels["herdr.session_id"] = bad
		check("")
	}
	for _, flag := range []string{"--conversation", "-r", "--resume"} {
		term.Argv = []string{"agy", flag, forkParent}
		check(forkParent)
		term.Argv = []string{"agy", flag + "=" + forkChild}
		check(forkChild)
	}
	term.Foreground.Argv = []string{"agy", "-r", forkParent}
	check(forkParent)
	if err := os.WriteFile(proc+"/cmdline", []byte("agy\x00--resume\x00"+forkRoot+"\x00"), 0600); err != nil {
		t.Fatal(err)
	}
	check(forkRoot)
	link := func(fd, target string) {
		if err := os.Symlink(target, proc+"/fd/"+fd); err != nil {
			t.Fatal(err)
		}
	}
	link("1", dir+"-other/presence/"+forkChild+".lock")
	check(forkRoot)
	link("2", dir+"/conversations/"+forkParent+".db")
	check(forkParent)
	link("3", dir+"/presence/"+forkChild+".lock")
	check(forkChild)
	link("4", dir+"/presence/"+forkRoot+".lock")
	check(forkParent)
	link("5", dir+"/conversations/"+forkChild+".db")
	check(forkRoot)
}

func TestParentWire(t *testing.T) {
	unknown := []byte{8, 128, 1, 17, 0, 0, 0, 0, 0, 0, 0, 0, 26, 1, 2, 35, 50, 1, 0, 36, 45, 0, 0, 0, 0}
	if got := parentReference(append(unknown, referenceBlob(forkRoot)...)); got != forkRoot {
		t.Fatal(got)
	}
	for _, bad := range [][]byte{{0}, {8, 128}, {17}, {26, 255}, {35}, {36}, {45}, {14}, {50, 36, 1}, referenceBlob("invalid")} {
		if parentReference(append(referenceBlob(forkRoot), bad...)) != "" {
			t.Fatalf("accepted %x", bad)
		}
	}
}

func forkDB(t *testing.T) (*sql.DB, string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("LIMPET_ANTIGRAVITY_DIR", dir)
	if err := os.Mkdir(filepath.Join(dir, "conversations"), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "conversations", forkChild+".db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	return db, path
}

func forkExec(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

const createReferences = "CREATE TABLE parent_references(idx INTEGER PRIMARY KEY,data BLOB)"

func TestForkWAL(t *testing.T) {
	db, path := forkDB(t)
	source := newForkSource()
	read := func(want ...string) {
		t.Helper()
		got := source.read(t.Context(), forkChild)
		if !slices.Equal(got, want) || (want == nil && got != nil) {
			t.Fatalf("got %v want %v", got, want)
		}
	}
	read()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("created absent database")
	}
	forkExec(t, db, "PRAGMA journal_mode=WAL; PRAGMA wal_autocheckpoint=0")
	read()
	if len(source.entries) != 0 {
		t.Fatal("cached missing table")
	}
	forkExec(t, db, createReferences)
	forkExec(t, db, "INSERT INTO parent_references VALUES(2,?)", referenceBlob(forkParent))
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	read(forkParent)
	if len(source.entries) != 1 {
		t.Fatal("missing successful cache")
	}
	forkExec(t, db, "INSERT INTO parent_references VALUES(1,?),(3,?),(4,?)", referenceBlob(forkRoot), referenceBlob(forkChild), referenceBlob(forkParent))
	read(forkRoot, forkParent)
	read(forkRoot, forkParent)
	after, err := os.Stat(path)
	if err != nil || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
		t.Fatal("main database attributes changed")
	}
	contents, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(contents, original) {
		t.Fatal("main database written")
	}
	for _, bad := range [][]byte{{50, 20, 0}, referenceBlob("invalid")} {
		forkExec(t, db, "INSERT OR REPLACE INTO parent_references VALUES(5,?)", bad)
		read()
	}
}

func TestForkLocked(t *testing.T) {
	db, _ := forkDB(t)
	forkExec(t, db, createReferences)
	forkExec(t, db, "INSERT INTO parent_references VALUES(0,?)", referenceBlob(forkRoot))
	source := newForkSource()
	forkExec(t, db, "BEGIN EXCLUSIVE")
	if got := source.read(t.Context(), forkChild); got != nil || len(source.entries) != 0 {
		t.Fatalf("locked: %v", got)
	}
	forkExec(t, db, "ROLLBACK")
	if got := source.read(t.Context(), forkChild); !slices.Equal(got, []string{forkRoot}) {
		t.Fatal(got)
	}
}

func TestForkMissingSHM(t *testing.T) {
	db, path := forkDB(t)
	forkExec(t, db, "PRAGMA journal_mode=WAL")
	forkExec(t, db, createReferences)
	forkExec(t, db, "INSERT INTO parent_references VALUES(0,?)", referenceBlob(forkRoot))
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path + "-shm"); !os.IsNotExist(err) {
		t.Fatal("expected absent shm")
	}
	dir := filepath.Dir(path)
	if err := os.Chmod(dir, 0500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0700)
	source := newForkSource()
	if got := source.read(t.Context(), forkChild); got != nil || len(source.entries) != 0 {
		t.Fatalf("restricted: %v", got)
	}
}
