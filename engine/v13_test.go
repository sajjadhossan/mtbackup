package main

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func testPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 32, 20))
	for y := 0; y < 20; y++ {
		for x := 0; x < 32; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x * 8), G: uint8(y * 12), B: 180, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func testJPEG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 24, 24))
	for y := 0; y < 24; y++ {
		for x := 0; x < 24; x++ {
			img.Set(x, y, color.RGBA{R: 200, G: uint8(x * 10), B: uint8(y * 10), A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 80}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestAutoBackupOptInDefaultAndNoAutoStart(t *testing.T) {
	if defaultConfig(false, "Phone").AutoBackup || defaultConfig(true, "Phone").AutoBackup {
		t.Fatalf("auto backup must default to off on both platforms")
	}

	// Old v1.2.x config with auto_backup=true but no consent marker migrates to off.
	dir := t.TempDir()
	old := `{"device_name":"OldPhone","folders":["/tmp/somefolder"],"auto_backup":true,"interval_minutes":20}`
	if err := os.WriteFile(configPath(dir), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig(dir, false, "X")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AutoBackup {
		t.Errorf("old config without auto_backup_chosen must migrate to auto_backup off")
	}
	if len(cfg.Folders) != 1 || cfg.Folders[0] != "/tmp/somefolder" || cfg.IntervalMinutes != 20 || cfg.DeviceName != "OldPhone" {
		t.Errorf("old config fields not preserved: %+v", cfg)
	}
	// An explicit opt-in is preserved across reloads.
	cfg.AutoBackup = true
	cfg.AutoBackupChosen = true
	if err := saveConfig(dir, cfg); err != nil {
		t.Fatal(err)
	}
	again, err := loadConfig(dir, false, "X")
	if err != nil {
		t.Fatal(err)
	}
	if !again.AutoBackup || !again.AutoBackupChosen {
		t.Errorf("explicit auto backup opt-in lost: %+v", again)
	}

	// Settings/folders changes with auto-backup off must not trigger a scan.
	m, err := newManager("test-1.3", t.TempDir(), false, "tok", "Phone A")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.WaitBackground)
	m.mu.Lock()
	m.authorized = true
	m.phase = "idle"
	m.mu.Unlock()
	h := newServer(m, "tok")
	drain := func() {
		for {
			select {
			case <-m.scanTriggerCh:
			default:
				return
			}
		}
	}
	waitScan := func() bool {
		select {
		case <-m.scanTriggerCh:
			return true
		case <-time.After(80 * time.Millisecond):
			return false
		}
	}
	drain()

	rec := doReq(h, http.MethodPost, "/api/settings", `{"interval_minutes":33,"wifi_only":true}`, "tok")
	if rec.Code != http.StatusOK {
		t.Fatalf("settings status=%d body=%s", rec.Code, rec.Body.String())
	}
	if waitScan() {
		t.Errorf("changing interval with auto backup off must not start a scan")
	}
	tmpFolders := t.TempDir()
	rec = doReq(h, http.MethodPost, "/api/folders", `{"folders":["`+filepath.ToSlash(tmpFolders)+`"]}`, "tok")
	if rec.Code != http.StatusOK {
		t.Fatalf("folders status=%d body=%s", rec.Code, rec.Body.String())
	}
	if waitScan() {
		t.Errorf("editing folders with auto backup off must not start a scan")
	}
	if st := m.Status(); st.AutoBackup || st.NextScan != nil {
		t.Errorf("auto backup should stay off with no next scan: auto=%v next=%v", st.AutoBackup, st.NextScan)
	}

	// Explicit opt-in via settings triggers a scan and persists the consent flag.
	rec = doReq(h, http.MethodPost, "/api/settings", `{"auto_backup":true}`, "tok")
	if rec.Code != http.StatusOK {
		t.Fatalf("enable auto status=%d body=%s", rec.Code, rec.Body.String())
	}
	if !waitScan() {
		t.Errorf("turning auto backup on should trigger a scan")
	}
	if st := m.Status(); !st.AutoBackup {
		t.Errorf("status auto_backup should be true after opt-in")
	}
	raw, err := os.ReadFile(filepath.Join(m.dataDir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !containsAll(string(raw), `"auto_backup": true`, `"auto_backup_chosen": true`) {
		t.Errorf("config.json missing opt-in fields: %s", raw)
	}

	// Switching it back off stops scheduling and editing folders does not scan.
	rec = doReq(h, http.MethodPost, "/api/settings", `{"auto_backup":false}`, "tok")
	if rec.Code != http.StatusOK {
		t.Fatalf("disable auto status=%d body=%s", rec.Code, rec.Body.String())
	}
	drain()
	if st := m.Status(); st.AutoBackup || st.NextScan != nil {
		t.Errorf("auto backup off should clear next scan: auto=%v next=%v", st.AutoBackup, st.NextScan)
	}
	rec = doReq(h, http.MethodPost, "/api/folders", `{"folders":[]}`, "tok")
	if rec.Code != http.StatusOK {
		t.Fatalf("folders status=%d body=%s", rec.Code, rec.Body.String())
	}
	if waitScan() {
		t.Errorf("folders edit after disabling auto backup must not scan")
	}
}

func TestFolderOptionsConfigLogic(t *testing.T) {
	root := filepath.Join(string(filepath.Separator), "storage", "emulated", "0")
	cfg := &Config{Folders: []string{root}, Exclude: defaultExclude()}
	cfg.normalize()
	dcim := filepath.Join(root, "DCIM")
	camera := filepath.Join(dcim, "Camera")

	if !cfg.folderBackupEnabled(dcim) || !cfg.folderBackupEnabled(camera) {
		t.Fatalf("subfolder of configured root must be enabled")
	}
	cfg.setFolderBackup(dcim, false)
	if cfg.folderBackupEnabled(dcim) || cfg.folderBackupEnabled(camera) {
		t.Errorf("disabled folder and its children must report disabled")
	}
	if !cfg.folderBackupEnabled(filepath.Join(root, "Download")) {
		t.Errorf("sibling folder must remain enabled")
	}
	cfg.setFolderBackup(camera, true)
	if !cfg.folderBackupEnabled(camera) {
		t.Errorf("re-enabled subfolder must be enabled")
	}
	if len(cfg.SkipFolders) != 0 {
		t.Errorf("SkipFolders should be clean after re-enabling child, got %v", cfg.SkipFolders)
	}

	// Disabling a directly configured folder removes it from Folders.
	cfg2 := &Config{Folders: []string{dcim, filepath.Join(root, "Download")}, Exclude: defaultExclude()}
	cfg2.normalize()
	cfg2.setFolderBackup(dcim, false)
	if cfg2.folderBackupEnabled(dcim) {
		t.Errorf("removed folder must be disabled")
	}
	if len(cfg2.Folders) != 1 || cfg2.Folders[0] != filepath.Join(root, "Download") {
		t.Errorf("Folders after disable = %v", cfg2.Folders)
	}
	cfg2.setFolderBackup(camera, true)
	if !cfg2.folderBackupEnabled(camera) {
		t.Errorf("enabled nested folder must be covered")
	}
	cfg2.setFolderBackup(dcim, true)
	if !cfg2.folderBackupEnabled(camera) || len(cfg2.Folders) != 2 {
		t.Errorf("enabling parent should replace child entries: %v", cfg2.Folders)
	}

	// Delete-after-backup inheritance and exceptions.
	cfg.setFolderBackup(dcim, true)
	cfg.setFolderDeleteAfter(dcim, true)
	if !cfg.folderDeleteAfter(dcim) || !cfg.folderDeleteAfter(camera) {
		t.Errorf("delete-after must cover folder and descendants")
	}
	if cfg.folderDeleteAfter(filepath.Join(root, "Download")) {
		t.Errorf("delete-after leaked to sibling folder")
	}
	cfg.setFolderDeleteAfter(camera, false)
	if !cfg.folderDeleteAfter(dcim) {
		t.Errorf("parent delete-after should stay enabled when only child is exempt")
	}
	if cfg.folderDeleteAfter(camera) {
		t.Errorf("exempt child must not be deleted after backup")
	}
	cfg.setFolderDeleteAfter(camera, true)
	if !cfg.folderDeleteAfter(camera) || len(cfg.KeepAfterBackup) != 0 {
		t.Errorf("re-enabling child delete-after failed: keep=%v", cfg.KeepAfterBackup)
	}
	cfg.setFolderDeleteAfter(dcim, false)
	if cfg.folderDeleteAfter(camera) {
		t.Errorf("disabling parent must disable descendants")
	}

	// clone must deep copy every slice.
	cp := cfg.clone()
	cp.Folders[0] = "/changed"
	cp.SkipFolders = append(cp.SkipFolders, "/x")
	cp.DeleteAfterBackup = append(cp.DeleteAfterBackup, "/y")
	cp.KeepAfterBackup = append(cp.KeepAfterBackup, "/z")
	if cfg.Folders[0] == "/changed" {
		t.Errorf("clone shares Folders slice")
	}
	if len(cfg.DeleteAfterBackup) != 0 || len(cfg.KeepAfterBackup) != 0 {
		t.Errorf("clone shares folder option slices: %+v", cfg)
	}
}

func TestFileManagerListingAndFolderOptions(t *testing.T) {
	fsRoot := t.TempDir()
	write := func(rel string, data []byte) string {
		p := filepath.Join(fsRoot, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	write("Download/a.jpg", []byte("aaaa"))
	write("Download/b.jpg", []byte("bbbbbb"))
	write("Documents/report.pdf", []byte("pdfdata"))
	write("Documents/sub/note.txt", []byte("hello"))
	write("Android/data/com.app/cache.bin", []byte("skip"))
	write(".hidden/secret.txt", []byte("skip"))
	write("rootfile.txt", []byte("root"))
	if err := os.MkdirAll(filepath.Join(fsRoot, "Empty"), 0o755); err != nil {
		t.Fatal(err)
	}

	m, err := newManager("test-1.3", t.TempDir(), false, "tok", "Phone A")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.WaitBackground)
	m.fsRoot = fsRoot
	downloadDir := filepath.Join(fsRoot, "Download")
	docsDir := filepath.Join(fsRoot, "Documents")
	androidDir := filepath.Join(fsRoot, "Android")
	m.mu.Lock()
	m.cfg.Folders = []string{downloadDir, docsDir, androidDir}
	m.cfg.SkipFolders = nil
	m.cfg.DeleteAfterBackup = nil
	m.cfg.KeepAfterBackup = nil
	m.cfg.Exclude = defaultExclude()
	m.cfg.IncludeHidden = false
	m.cfg.AutoBackup = false
	// Mark Download/a.jpg as backed up with exact size/mtime.
	aPath := filepath.Join(downloadDir, "a.jpg")
	fi, err := os.Stat(aPath)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	m.st.Files[aPath] = &FileRecord{
		Size: fi.Size(), MTime: fi.ModTime().Unix(), MsgID: 7, UploadedAt: now,
		RemotePath: "Download/a.jpg", Kind: KindImage, MIME: "image/jpeg",
		Device: "Phone A", Name: "a.jpg",
	}
	m.mu.Unlock()
	h := newServer(m, "tok")

	type folderResp struct {
		OK                 bool   `json:"ok"`
		Error              string `json:"error"`
		Root               string `json:"root"`
		Path               string `json:"path"`
		Rel                string `json:"rel"`
		IsRoot             bool   `json:"is_root"`
		Parent             string `json:"parent"`
		BackupEnabled      bool   `json:"backup_enabled"`
		DeleteAfter        bool   `json:"delete_after"`
		TotalFiles         int    `json:"total_files"`
		TotalBytes         int64  `json:"total_bytes"`
		BackedFiles        int    `json:"backed_files"`
		Percent            int    `json:"percent"`
		Folders            []fsFolderEntry `json:"folders"`
		Files              []fsFileEntry   `json:"files"`
	}
	getFS := func(path string) folderResp {
		t.Helper()
		u := "/api/fs"
		if path != "" {
			u += "?path=" + url.QueryEscape(path)
		}
		rec := doReq(h, http.MethodGet, u, "", "tok")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status=%d body=%s", u, rec.Code, rec.Body.String())
		}
		var out folderResp
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("GET %s json: %v", u, err)
		}
		return out
	}

	root := getFS("")
	if !root.OK || !root.IsRoot || root.Root != fsRoot || root.Path != fsRoot {
		t.Fatalf("root listing unexpected: %+v", root)
	}
	if root.TotalFiles != 5 || root.BackedFiles != 1 || root.Percent != 20 {
		t.Errorf("root totals = total %d backed %d percent %d, want 5/1/20", root.TotalFiles, root.BackedFiles, root.Percent)
	}
	byName := map[string]fsFolderEntry{}
	for _, f := range root.Folders {
		byName[f.Name] = f
	}
	if _, ok := byName[".hidden"]; ok {
		t.Errorf("hidden folder should not be listed by default")
	}
	dl, ok := byName["Download"]
	if !ok || dl.TotalFiles != 2 || dl.BackedFiles != 1 || dl.Percent != 50 || !dl.BackupEnabled || dl.DeleteAfter {
		t.Errorf("Download folder tile unexpected: %+v", dl)
	}
	docs, ok := byName["Documents"]
	if !ok || docs.TotalFiles != 2 || docs.BackedFiles != 0 || docs.Percent != 0 || !docs.BackupEnabled || docs.Subfolders != 1 {
		t.Errorf("Documents folder tile unexpected: %+v", docs)
	}
	empty, ok := byName["Empty"]
	if !ok || empty.TotalFiles != 0 || empty.Percent != 0 || empty.BackupEnabled {
		t.Errorf("Empty folder tile unexpected: %+v", empty)
	}
	if and, ok := byName["Android"]; !ok || and.TotalFiles != 0 || and.BackedFiles != 0 {
		t.Errorf("Android tile should exclude Android/data: %+v (present=%v)", and, ok)
	}
	if _, ok := byName["rootfile.txt"]; ok {
		t.Errorf("file listed as folder")
	}

	// Inside Download: file entries carry thumb/media URLs and backed flag.
	dlList := getFS(downloadDir)
	if dlList.Rel != "Download" || dlList.Parent != fsRoot || dlList.IsRoot {
		t.Errorf("Download path metadata: rel=%q parent=%q is_root=%v", dlList.Rel, dlList.Parent, dlList.IsRoot)
	}
	if len(dlList.Files) != 2 || dlList.Files[0].Name != "a.jpg" || dlList.Files[1].Name != "b.jpg" {
		t.Fatalf("Download files = %+v", dlList.Files)
	}
	fa := dlList.Files[0]
	if fa.Name != "a.jpg" || !fa.BackedUp || fa.MsgID != 7 || fa.Kind != KindImage || fa.Ext != "jpg" {
		t.Errorf("a.jpg entry unexpected: %+v", fa)
	}
	if fa.ThumbURL == "" || fa.MediaURL == "" || fa.ID == "" || fa.UploadedAt == nil {
		t.Errorf("a.jpg missing URLs/metadata: %+v", fa)
	}
	fb := dlList.Files[1]
	if fb.Name != "b.jpg" || fb.BackedUp || fb.MsgID != 0 {
		t.Errorf("b.jpg entry unexpected: %+v", fb)
	}

	// Search filters files inside the folder.
	rec := doReq(h, http.MethodGet, "/api/fs?path="+url.QueryEscape(downloadDir)+"&q=b.JPG", "", "tok")
	if rec.Code != http.StatusOK {
		t.Fatalf("search status=%d body=%s", rec.Code, rec.Body.String())
	}
	var filtered folderResp
	if err := json.Unmarshal(rec.Body.Bytes(), &filtered); err != nil {
		t.Fatal(err)
	}
	if len(filtered.Files) != 1 || filtered.Files[0].Name != "b.jpg" {
		t.Errorf("search filter failed: %+v", filtered.Files)
	}

	// Toggle backup off/on for Download via the folder ⋮ menu endpoint.
	rec = doReq(h, http.MethodPost, "/api/fs/folder-options", `{"path":"`+filepath.ToSlash(downloadDir)+`","backup_enabled":false}`, "tok")
	if rec.Code != http.StatusOK {
		t.Fatalf("folder-options off status=%d body=%s", rec.Code, rec.Body.String())
	}
	if getFS("").Folders[0].Name == "" {
		t.Fatal("listing broken")
	}
	rootAfter := getFS("")
	for _, f := range rootAfter.Folders {
		if f.Name == "Download" && f.BackupEnabled {
			t.Errorf("Download should be disabled after toggle")
		}
	}
	m.mu.RLock()
	foldersNow := append([]string(nil), m.cfg.Folders...)
	m.mu.RUnlock()
	for _, f := range foldersNow {
		if filepath.Clean(f) == filepath.Clean(downloadDir) {
			t.Errorf("disabled folder still in Folders: %v", foldersNow)
		}
	}
	rec = doReq(h, http.MethodPost, "/api/fs/folder-options", `{"path":"`+filepath.ToSlash(downloadDir)+`","backup_enabled":true}`, "tok")
	if rec.Code != http.StatusOK {
		t.Fatalf("folder-options on status=%d body=%s", rec.Code, rec.Body.String())
	}
	foundDL := false
	for _, f := range getFS("").Folders {
		if f.Name == "Download" {
			foundDL = true
			if !f.BackupEnabled {
				t.Errorf("Download should be enabled again")
			}
		}
	}
	if !foundDL {
		t.Errorf("Download tile missing after re-enable")
	}

	// Delete-after-backup toggle persists and shows in the listing.
	rec = doReq(h, http.MethodPost, "/api/fs/folder-options", `{"path":"`+filepath.ToSlash(docsDir)+`","delete_after":true}`, "tok")
	if rec.Code != http.StatusOK {
		t.Fatalf("delete-after on status=%d body=%s", rec.Code, rec.Body.String())
	}
	docsAfter := false
	for _, f := range getFS("").Folders {
		if f.Name == "Documents" {
			docsAfter = f.DeleteAfter
		}
	}
	if !docsAfter {
		t.Errorf("Documents delete_after flag not shown in listing")
	}
	reloaded, err := loadConfig(m.dataDir, false, "Phone A")
	if err != nil {
		t.Fatal(err)
	}
	if !reloaded.folderDeleteAfter(docsDir) {
		t.Errorf("delete_after not persisted: %+v", reloaded.DeleteAfterBackup)
	}
	rec = doReq(h, http.MethodPost, "/api/fs/folder-options", `{"path":"`+filepath.ToSlash(docsDir)+`","delete_after":false}`, "tok")
	if rec.Code != http.StatusOK {
		t.Fatalf("delete-after off status=%d body=%s", rec.Code, rec.Body.String())
	}
	for _, f := range getFS("").Folders {
		if f.Name == "Documents" && f.DeleteAfter {
			t.Errorf("Documents delete_after should be off")
		}
	}

	// Path traversal and outside paths are rejected.
	for _, bad := range []string{"..", "/etc", filepath.Dir(fsRoot)} {
		rec = doReq(h, http.MethodGet, "/api/fs?path="+url.QueryEscape(bad), "", "tok")
		if rec.Code != http.StatusBadRequest {
			t.Errorf("GET /api/fs?path=%q status=%d, want 400 (%s)", bad, rec.Code, rec.Body.String())
		}
	}
	rec = doReq(h, http.MethodPost, "/api/fs/folder-options", `{"path":"/etc","backup_enabled":true}`, "tok")
	if rec.Code != http.StatusBadRequest {
		t.Errorf("folder-options outside root status=%d, want 400", rec.Code)
	}
	rec = doReq(h, http.MethodGet, "/api/fs/media?path="+url.QueryEscape("/etc/hosts"), "", "tok")
	if rec.Code != http.StatusBadRequest {
		t.Errorf("media outside root status=%d, want 400", rec.Code)
	}
}

func TestFSThumbAndMediaEndpoints(t *testing.T) {
	fsRoot := t.TempDir()
	m, err := newManager("test-1.3", t.TempDir(), false, "tok", "Phone A")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.WaitBackground)
	m.fsRoot = fsRoot
	h := newServer(m, "tok")

	pngPath := filepath.Join(fsRoot, "photo.png")
	if err := os.WriteFile(pngPath, testPNG(t), 0o644); err != nil {
		t.Fatal(err)
	}
	txtPath := filepath.Join(fsRoot, "note.txt")
	if err := os.WriteFile(txtPath, []byte("hello world"), 0o644); err != nil {
		t.Fatal(err)
	}
	htmlPath := filepath.Join(fsRoot, "page.html")
	if err := os.WriteFile(htmlPath, []byte("<script>alert(1)</script>"), 0o644); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	fi, _ := os.Stat(txtPath)
	m.st.Files[txtPath] = &FileRecord{Size: fi.Size(), MTime: fi.ModTime().Unix(), MsgID: 9, Name: "note.txt", Kind: KindDoc}
	m.mu.Unlock()

	// Auth is required.
	rec := doReq(h, http.MethodGet, "/api/fs/thumb?path="+url.QueryEscape(pngPath), "", "")
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("thumb without token status=%d, want 401", rec.Code)
	}

	// Image thumbnails generate on demand.
	rec = doReq(h, http.MethodGet, "/api/fs/thumb?path="+url.QueryEscape(pngPath), "", "tok")
	if rec.Code != http.StatusOK {
		t.Fatalf("image thumb status=%d body=%s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "image/jpeg" {
		t.Errorf("image thumb content-type=%q", ct)
	}
	if !fileExists(m.thumbPath(recordID(pngPath))) {
		t.Errorf("image thumbnail was not cached")
	}

	// Non-image without a browser-generated thumb returns 404.
	rec = doReq(h, http.MethodGet, "/api/fs/thumb?path="+url.QueryEscape(txtPath), "", "tok")
	if rec.Code != http.StatusNotFound {
		t.Errorf("txt thumb before upload status=%d, want 404", rec.Code)
	}

	// Browser-generated thumbnail upload works for any file, even before backup.
	jpg := testJPEG(t)
	if len(jpg) < 64 {
		t.Fatalf("test jpeg too small: %d", len(jpg))
	}
	rec = doReq(h, http.MethodPost, "/api/fs/thumb?path="+url.QueryEscape(txtPath), string(jpg), "tok")
	if rec.Code != http.StatusOK {
		t.Fatalf("thumb upload status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = doReq(h, http.MethodGet, "/api/fs/thumb?path="+url.QueryEscape(txtPath), "", "tok")
	if rec.Code != http.StatusOK {
		t.Errorf("txt thumb after upload status=%d body=%s", rec.Code, rec.Body.String())
	}
	m.mu.RLock()
	thumbFlag := m.st.Files[txtPath].Thumb
	m.mu.RUnlock()
	if !thumbFlag {
		t.Errorf("markThumb did not set Thumb on the record")
	}

	// Media streams files with inline/download headers and sandbox for HTML.
	rec = doReq(h, http.MethodGet, "/api/fs/media?path="+url.QueryEscape(txtPath), "", "tok")
	if rec.Code != http.StatusOK || rec.Body.String() != "hello world" {
		t.Errorf("media stream status=%d body=%q", rec.Code, rec.Body.String())
	}
	rec = doReq(h, http.MethodGet, "/api/fs/media?path="+url.QueryEscape(txtPath)+"&download=1", "", "tok")
	if rec.Code != http.StatusOK || !bytes.Contains(rec.Body.Bytes(), []byte("hello world")) {
		t.Errorf("media download status=%d", rec.Code)
	}
	if cd := rec.Header().Get("Content-Disposition"); cd == "" || cd[:10] != "attachment" {
		t.Errorf("download disposition=%q", cd)
	}
	rec = doReq(h, http.MethodGet, "/api/fs/media?path="+url.QueryEscape(htmlPath), "", "tok")
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Security-Policy") == "" {
		t.Errorf("html media should be sandboxed: code=%d csp=%q", rec.Code, rec.Header().Get("Content-Security-Policy"))
	}
}

func TestRemoveAfterBackupSafety(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "data.bin")
	if err := os.WriteFile(p, []byte("payload"), 0o644); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	item := scanItem{Folder: dir, Path: p, Remote: "data.bin", Size: fi.Size(), MTime: fi.ModTime().Unix()}

	// Not configured: nothing is deleted.
	cfgOff := &Config{}
	if deleted, err := removeAfterBackup(cfgOff, item); deleted || err != nil {
		t.Errorf("unconfigured delete = (%v, %v), want (false, nil)", deleted, err)
	}
	if !fileExists(p) {
		t.Fatalf("file removed without configuration")
	}

	// Configured but the file changed since scanning: never delete.
	cfgOn := &Config{DeleteAfterBackup: []string{dir}}
	changed := item
	changed.Size = item.Size + 1
	if deleted, err := removeAfterBackup(cfgOn, changed); deleted || err == nil {
		t.Errorf("changed file delete = (%v, %v), want (false, error)", deleted, err)
	}
	if !fileExists(p) {
		t.Fatalf("changed file was deleted")
	}

	// Configured and unchanged: deleted after successful upload.
	deleted, err := removeAfterBackup(cfgOn, item)
	if err != nil || !deleted {
		t.Errorf("unchanged delete = (%v, %v), want (true, nil)", deleted, err)
	}
	if fileExists(p) {
		t.Errorf("file still exists after delete-after-backup")
	}

	// Symlinks are never removed even if the folder is configured.
	if runtime.GOOS != "windows" {
		target := filepath.Join(dir, "target.txt")
		link := filepath.Join(dir, "link.txt")
		if err := os.WriteFile(target, []byte("target"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, link); err == nil {
			tfi, _ := os.Stat(link)
			linkItem := scanItem{Folder: dir, Path: link, Size: tfi.Size(), MTime: tfi.ModTime().Unix()}
			if deleted, err := removeAfterBackup(cfgOn, linkItem); deleted || err == nil {
				t.Errorf("symlink delete = (%v, %v), want (false, error)", deleted, err)
			}
			if _, err := os.Lstat(link); err != nil {
				t.Errorf("symlink was removed")
			}
		}
	}
}
