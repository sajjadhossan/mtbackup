package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestRemotePathFor(t *testing.T) {
	cases := []struct{ folder, path, want string }{
		{"/storage/emulated/0", "/storage/emulated/0/Download/a.jpg", "Download/a.jpg"},
		{"/storage/emulated/0", "/storage/emulated/0/note.txt", "note.txt"},
		{"/storage/emulated/0/DCIM/Camera", "/storage/emulated/0/DCIM/Camera/a.jpg", "Camera/a.jpg"},
		{"/storage/emulated/0/DCIM", "/storage/emulated/0/DCIM/Camera/a.jpg", "DCIM/Camera/a.jpg"},
		{"/home/u/Documents", "/home/u/Documents/tax/2026.pdf", "Documents/tax/2026.pdf"},
		{"/home/u/Documents", "/other/file.txt", "Documents/file.txt"},
		{"/", "/etc/hosts", "root/etc/hosts"},
	}
	for _, c := range cases {
		if got := remotePathFor(c.folder, c.path); got != c.want {
			t.Errorf("remotePathFor(%q, %q) = %q, want %q", c.folder, c.path, got, c.want)
		}
	}
}

func TestShouldSkipDir(t *testing.T) {
	cfg := &Config{Exclude: defaultExclude()}
	root := "/storage/emulated/0"
	skip := []string{
		"/storage/emulated/0/Android/data",
		"/storage/emulated/0/Android/obb",
		"/storage/emulated/0/DCIM/.thumbnails",
		"/storage/emulated/0/.trashed",
		"/storage/emulated/0/LOST.DIR",
	}
	for _, p := range skip {
		if !shouldSkipDir(cfg, root, p) {
			t.Errorf("shouldSkipDir(%q) = false, want true", p)
		}
	}
	keep := []string{
		"/storage/emulated/0/DCIM",
		"/storage/emulated/0/Documents",
		"/storage/emulated/0/Android/media",
	}
	for _, p := range keep {
		if shouldSkipDir(cfg, root, p) {
			t.Errorf("shouldSkipDir(%q) = true, want false", p)
		}
	}
	cfg.IncludeHidden = true
	if !shouldSkipDir(cfg, root, "/storage/emulated/0/DCIM/.thumbnails") {
		t.Errorf("explicit exclude should still apply even when IncludeHidden is true")
	}
	if !shouldSkipDir(cfg, root, "/storage/emulated/0/.trashed") {
		t.Errorf("explicit exclude should still apply even when IncludeHidden is true")
	}
	cfg.IncludeHidden = false
	cfg.Exclude = []string{"Documents/private"}
	if !shouldSkipDir(cfg, "/home/u", "/home/u/Documents/private") {
		t.Errorf("nested exclude did not match")
	}
	if shouldSkipDir(cfg, "/home/u", "/home/u/Documents/public") {
		t.Errorf("nested exclude matched sibling")
	}
}

func newTestManager(t *testing.T) *Manager {
	t.Helper()
	return &Manager{
		logs: newLogBuf(100),
		st:   newState(),
	}
}

func TestCollectPendingScan(t *testing.T) {
	root := t.TempDir()
	mustWrite := func(rel string, data []byte) string {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	mustWrite("Documents/report.pdf", []byte("hello"))
	mustWrite("DCIM/photo.jpg", []byte("jpegdata"))
	mustWrite("Android/data/com.app/cache.bin", []byte("skip"))
	mustWrite("DCIM/.thumbnails/thumb.jpg", []byte("skip"))
	mustWrite(".hidden", []byte("skip"))
	mustWrite("big.bin", make([]byte, 2*1024*1024))

	m := newTestManager(t)
	cfg := &Config{
		Folders:       []string{root},
		Exclude:       defaultExclude(),
		IncludeHidden: false,
		MaxFileMB:     1,
	}
	items, skippedLarge, scanErrors := m.collectPending(context.Background(), cfg)
	if scanErrors != 0 {
		t.Errorf("scanErrors = %d", scanErrors)
	}
	if skippedLarge != 1 {
		t.Errorf("skippedLarge = %d, want 1", skippedLarge)
	}
	if len(items) != 2 {
		t.Fatalf("expected 2 pending files, got %d: %+v", len(items), items)
	}
	names := map[string]bool{}
	for _, it := range items {
		names[filepath.Base(it.Path)] = true
	}
	if !names["report.pdf"] || !names["photo.jpg"] {
		t.Errorf("unexpected pending items: %+v", items)
	}

	// Mark one as backed up, rescan: only the other remains.
	for _, it := range items {
		if filepath.Base(it.Path) == "report.pdf" {
			m.st.Files[it.Path] = &FileRecord{Size: it.Size, MTime: it.MTime, MsgID: 10}
		}
	}
	items2, _, _ := m.collectPending(context.Background(), cfg)
	if len(items2) != 1 || filepath.Base(items2[0].Path) != "photo.jpg" {
		t.Fatalf("expected only photo.jpg, got %+v", items2)
	}

	// Changing size/mtime makes the file pending again.
	p := filepath.Join(root, "Documents", "report.pdf")
	if err := os.WriteFile(p, []byte("hello world changed"), 0o644); err != nil {
		t.Fatal(err)
	}
	items3, _, _ := m.collectPending(context.Background(), cfg)
	found := false
	for _, it := range items3 {
		if filepath.Base(it.Path) == "report.pdf" {
			found = true
		}
	}
	if !found {
		t.Errorf("changed file was not detected as pending")
	}
}

func TestStatePersistenceAndStats(t *testing.T) {
	dir := t.TempDir()
	st := newState()
	st.Files["/a/b.txt"] = &FileRecord{Size: 100, MTime: 12345, MsgID: 7, RemotePath: "b/b.txt"}
	st.Files["/a/c.txt"] = &FileRecord{Size: 50, MTime: 999, MsgID: 8, RemotePath: "a/c.txt"}
	st.ManifestMsgID = 9
	if err := saveState(dir, st); err != nil {
		t.Fatalf("saveState: %v", err)
	}
	loaded, err := loadState(dir)
	if err != nil {
		t.Fatalf("loadState: %v", err)
	}
	if len(loaded.Files) != 2 || loaded.ManifestMsgID != 9 {
		t.Fatalf("state not persisted correctly: %+v", loaded)
	}
	count, bytes := loaded.backupStats()
	if count != 2 || bytes != 150 {
		t.Errorf("backupStats = (%d, %d), want (2, 150)", count, bytes)
	}
	if !loaded.isBackedUp("/a/b.txt", 100, 12345) {
		t.Errorf("isBackedUp should be true for unchanged file")
	}
	if loaded.isBackedUp("/a/b.txt", 101, 12345) || loaded.isBackedUp("/a/b.txt", 100, 12346) {
		t.Errorf("isBackedUp should be false when size or mtime differs")
	}
	paths := loaded.sortedPaths()
	if len(paths) != 2 || paths[0] != "/a/b.txt" || paths[1] != "/a/c.txt" {
		t.Errorf("sortedPaths = %v", paths)
	}
}

func TestCleanFolders(t *testing.T) {
	got := cleanFolders([]string{" /storage/emulated/0/ ", "/storage/emulated/0", "", ".", "/sdcard/DCIM/", "relative/dir"})
	want := []string{"/storage/emulated/0", "/sdcard/DCIM", "relative/dir"}
	if len(got) != len(want) {
		t.Fatalf("cleanFolders = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("cleanFolders[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestServerHealthAndAuth(t *testing.T) {
	dir := t.TempDir()
	m, err := newManager("1.2.3-test", dir, true, "secret-token", "TestDevice")
	if err != nil {
		t.Fatal(err)
	}
	h := newServer(m, "secret-token")

	rec := doReq(h, "GET", "/api/health", "", "")
	if rec.Code != 200 {
		t.Errorf("health status = %d", rec.Code)
	}
	rec = doReq(h, "GET", "/api/status", "", "")
	if rec.Code != 401 {
		t.Errorf("status without token = %d, want 401", rec.Code)
	}
	rec = doReq(h, "GET", "/api/status", "", "secret-token")
	if rec.Code != 200 {
		t.Errorf("status with token = %d, want 200", rec.Code)
	}
	if body := rec.Body.String(); !containsAll(body, `"version":"1.2.3-test"`, `"android":true`, `"folders"`) {
		t.Errorf("unexpected status body: %s", body)
	}
	rec = doReq(h, "GET", "/", "", "")
	if rec.Code != 200 {
		t.Errorf("index status = %d", rec.Code)
	}
	if body := rec.Body.String(); !containsAll(body, "MTBackup", "v1.2.3-test", "<!doctype html>") {
		t.Errorf("index page missing expected content")
	}
}
