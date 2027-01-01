package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gotd/td/tg"
)

func TestCleanDeviceName(t *testing.T) {
	cases := map[string]string{
		"  Xiaomi Redmi Note  ": "Xiaomi Redmi Note",
		"Samsung/A54":          "Samsung-A54",
		"Phone\n📁 Evil":       "Phone-- Evil",
		"":                     "",
	}
	for in, want := range cases {
		if got := cleanDeviceName(in); got != want {
			t.Errorf("cleanDeviceName(%q) = %q, want %q", in, got, want)
		}
	}
	long := cleanDeviceName("১২৩৪৫৬৭৮৯০১২৩৪৫৬৭৮৯০১২৩৪৫৬৭৮৯০১২৩৪৫৬৭৮৯০১২৩৪৫৬৭৮৯০")
	if len([]rune(long)) > 40 {
		t.Errorf("cleanDeviceName did not cap length: %d", len([]rune(long)))
	}
}

func TestAndroidFoldersUnder(t *testing.T) {
	root := t.TempDir()
	for _, rel := range []string{"Download", "DCIM", "Documents", "NotIncluded"} {
		if err := os.MkdirAll(filepath.Join(root, rel), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	got := androidFoldersUnder(root)
	want := []string{
		filepath.Join(root, "Download"),
		filepath.Join(root, "DCIM"),
		filepath.Join(root, "Documents"),
	}
	if len(got) != len(want) {
		t.Fatalf("androidFoldersUnder = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("folder[%d] = %q, want %q", i, got[i], want[i])
		}
	}
	empty := t.TempDir()
	if f := androidFoldersUnder(empty); len(f) != 1 || f[0] != empty {
		t.Errorf("empty root fallback = %v, want [%s]", f, empty)
	}
}

func TestParseVaultCaptionAndMTime(t *testing.T) {
	dev, remote, ok := parseVaultCaption("📁 MTBackup/Redmi Note 12/Download/a b.jpg\n📦 2.0 MB • 2026-01-01 10:00")
	if !ok || dev != "Redmi Note 12" || remote != "Download/a b.jpg" {
		t.Fatalf("parseVaultCaption = (%q, %q, %v)", dev, remote, ok)
	}
	if _, _, ok := parseVaultCaption("📋 MTBackup Manifest • Phone • 2 files"); ok {
		t.Errorf("manifest caption must not parse as a file")
	}
	if _, _, ok := parseVaultCaption("📁 MTBackup/OnlyDevice"); ok {
		t.Errorf("caption without remote path must not parse")
	}
	got := parseCaptionMTime("📁 MTBackup/Phone/Documents/tax.pdf\n📦 5.0 KB • 2026-01-02 03:04", 0)
	want := time.Date(2026, 1, 2, 3, 4, 0, 0, time.Local).Unix()
	if got != want {
		t.Errorf("parseCaptionMTime = %d, want %d", got, want)
	}
	if got := parseCaptionMTime("no size line", 123); got != 123 {
		t.Errorf("parseCaptionMTime fallback = %d, want 123", got)
	}
}

func TestVaultRecordFromMessage(t *testing.T) {
	caption := "📁 MTBackup/Phone B/Download/pic.jpg\n📦 123 B • 2026-01-02 03:04"
	msg := &tg.Message{
		ID:      55,
		Date:    1767320000,
		Message: caption,
		Media: &tg.MessageMediaDocument{
			Document: &tg.Document{
				ID:       777,
				Size:     123,
				MimeType: "image/jpeg",
				Attributes: []tg.DocumentAttributeClass{
					&tg.DocumentAttributeFilename{FileName: "pic.jpg"},
				},
			},
		},
	}
	key, rec, ok := vaultRecordFromMessage("c:99", 99, msg)
	if !ok {
		t.Fatal("vaultRecordFromMessage returned ok=false")
	}
	if key != "tg:c:99:55" {
		t.Errorf("key = %q", key)
	}
	if rec.Device != "Phone B" || rec.RemotePath != "Download/pic.jpg" || rec.Name != "pic.jpg" {
		t.Errorf("unexpected record: %+v", rec)
	}
	if !rec.Remote || rec.MsgID != 55 || rec.ChatID != 99 || rec.Size != 123 || rec.Kind != KindImage {
		t.Errorf("unexpected record metadata: %+v", rec)
	}
	wantMTime := time.Date(2026, 1, 2, 3, 4, 0, 0, time.Local).Unix()
	if rec.TakenAt != wantMTime || rec.MTime != wantMTime {
		t.Errorf("taken/mtime = %d/%d, want %d", rec.TakenAt, rec.MTime, wantMTime)
	}

	// A non-MTBackup message (e.g. manifest) must be ignored.
	manifest := &tg.Message{ID: 56, Date: 1767320000, Message: "📋 MTBackup Manifest • Phone", Media: msg.Media}
	if _, _, ok := vaultRecordFromMessage("c:99", 99, manifest); ok {
		t.Errorf("manifest message should be ignored")
	}
}

func TestGalleryDeviceFilterAndDedup(t *testing.T) {
	dir := t.TempDir()
	m, err := newManager("test-1.2", dir, false, "", "Phone A")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.WaitBackground)
	now := time.Now()
	m.mu.Lock()
	m.cfg.DeviceName = "Phone A"
	m.st.Files["/local/photo.jpg"] = &FileRecord{
		Size: 100, MTime: now.Unix(), TakenAt: now.Unix(), MsgID: 10, UploadedAt: now,
		RemotePath: "DCIM/photo.jpg", Kind: KindImage, MIME: "image/jpeg",
		Device: "Phone A", Name: "photo.jpg",
	}
	// Duplicate vault-indexed copy of the same Telegram message: must be deduped.
	m.st.Files["tg:c:1:10"] = &FileRecord{
		Size: 100, MTime: now.Unix(), TakenAt: now.Unix(), MsgID: 10, UploadedAt: now,
		RemotePath: "DCIM/photo.jpg", Kind: KindImage, MIME: "image/jpeg",
		Device: "Phone A", Name: "photo.jpg", Remote: true,
	}
	m.st.Files["tg:c:1:20"] = &FileRecord{
		Size: 200, MTime: now.Add(-time.Hour).Unix(), TakenAt: now.Add(-time.Hour).Unix(), MsgID: 20, UploadedAt: now,
		RemotePath: "Download/doc.pdf", Kind: KindDoc, MIME: "application/pdf",
		Device: "Phone B", Name: "doc.pdf", Remote: true,
	}
	m.mu.Unlock()
	h := newServer(m, "")

	type galleryResp struct {
		OK      bool            `json:"ok"`
		Total   int             `json:"total"`
		Devices []deviceSummary `json:"devices"`
		Counts  map[string]any  `json:"counts"`
		Items   []galleryItem   `json:"items"`
	}
	get := func(path string) galleryResp {
		t.Helper()
		rec := doReq(h, http.MethodGet, path, "", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status=%d body=%s", path, rec.Code, rec.Body.String())
		}
		var out galleryResp
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("%s json: %v", path, err)
		}
		return out
	}

	all := get("/api/gallery")
	if all.Total != 2 || len(all.Items) != 2 {
		t.Fatalf("combined gallery total=%d items=%d body=%+v", all.Total, len(all.Items), all)
	}
	if len(all.Devices) != 2 {
		t.Fatalf("devices = %+v, want 2 profiles", all.Devices)
	}
	if all.Items[0].Name != "photo.jpg" || all.Items[0].Remote || all.Items[0].Path != "/local/photo.jpg" || all.Items[0].Device != "Phone A" {
		t.Errorf("local record should be preferred in dedup: %+v", all.Items[0])
	}

	// Filter to Phone B only.
	onlyB := get("/api/gallery?device=Phone%20B")
	if onlyB.Total != 1 || len(onlyB.Items) != 1 || onlyB.Items[0].Device != "Phone B" {
		t.Fatalf("Phone B filter failed: %+v", onlyB)
	}
	if onlyB.Items[0].Name != "doc.pdf" || onlyB.Items[0].Remote != true || onlyB.Items[0].Path != "" {
		t.Errorf("unexpected remote item: %+v", onlyB.Items[0])
	}
	if onlyB.Items[0].ID == "" || onlyB.Items[0].ThumbURL == "" || onlyB.Items[0].MediaURL == "" {
		t.Errorf("remote item missing URLs: %+v", onlyB.Items[0])
	}

	// Device counts respect the kind filter.
	images := get("/api/gallery?kind=image")
	if images.Total != 1 || len(images.Items) != 1 || images.Items[0].Kind != KindImage {
		t.Fatalf("kind filter failed: %+v", images)
	}
	for _, d := range images.Devices {
		if d.Name == "Phone B" && d.Count != 0 {
			t.Errorf("Phone B image count = %d, want 0", d.Count)
		}
		if d.Name == "Phone A" && d.Count != 1 {
			t.Errorf("Phone A image count = %d, want 1", d.Count)
		}
	}

	// "all" is accepted as the combined view.
	asAll := get("/api/gallery?device=all")
	if asAll.Total != 2 {
		t.Errorf("device=all total = %d, want 2", asAll.Total)
	}
}

func TestBackupPauseStartAPI(t *testing.T) {
	dir := t.TempDir()
	m, err := newManager("test-1.2", dir, false, "tok", "Phone A")
	if err != nil {
		t.Fatal(err)
	}
	h := newServer(m, "tok")

	// Pausing before login must fail cleanly.
	rec := doReq(h, http.MethodPost, "/api/backup/pause", "{}", "tok")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("pause before auth status = %d body=%s", rec.Code, rec.Body.String())
	}

	m.mu.Lock()
	m.authorized = true
	m.phase = "idle"
	m.cfg.AutoBackup = true
	m.st.Files["/local/a.jpg"] = &FileRecord{Size: 1, Device: "Phone A", MsgID: 1}
	m.mu.Unlock()

	rec = doReq(h, http.MethodPost, "/api/backup/pause", "{}", "tok")
	if rec.Code != http.StatusOK {
		t.Fatalf("pause status = %d body=%s", rec.Code, rec.Body.String())
	}
	var pausedResp struct {
		OK     bool    `json:"ok"`
		Status *Status `json:"status"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &pausedResp); err != nil || !pausedResp.OK || pausedResp.Status == nil {
		t.Fatalf("pause response: %v body=%s", err, rec.Body.String())
	}
	if !pausedResp.Status.BackupPaused || pausedResp.Status.Phase != "paused" {
		t.Errorf("after pause: paused=%v phase=%q", pausedResp.Status.BackupPaused, pausedResp.Status.Phase)
	}
	// Paused state is persisted to config.json.
	cfgRaw, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !containsAll(string(cfgRaw), `"backup_paused": true`) {
		t.Errorf("config.json missing backup_paused: %s", cfgRaw)
	}

	// Manual backup while paused resumes the schedule.
	rec = doReq(h, http.MethodPost, "/api/backup/now", "{}", "tok")
	if rec.Code != http.StatusOK {
		t.Fatalf("backup/now while paused status = %d body=%s", rec.Code, rec.Body.String())
	}
	if m.isPaused() {
		t.Errorf("backup/now should clear paused state")
	}

	rec = doReq(h, http.MethodPost, "/api/backup/pause", "{}", "tok")
	if rec.Code != http.StatusOK || !m.isPaused() {
		t.Fatalf("second pause failed: code=%d", rec.Code)
	}
	rec = doReq(h, http.MethodPost, "/api/backup/start", "{}", "tok")
	if rec.Code != http.StatusOK {
		t.Fatalf("start status = %d body=%s", rec.Code, rec.Body.String())
	}
	if m.isPaused() {
		t.Errorf("start should clear paused state")
	}
	var startResp struct {
		Status *Status `json:"status"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &startResp); err != nil || startResp.Status == nil || startResp.Status.BackupPaused {
		t.Errorf("start response status unexpected: %s", rec.Body.String())
	}
	select {
	case <-m.scanTriggerCh:
	default:
		t.Errorf("start did not trigger a scan")
	}

	// Renaming the device profile moves local records to the new profile.
	rec = doReq(h, http.MethodPost, "/api/settings", `{"device_name":"নতুন ফোন"}`, "tok")
	if rec.Code != http.StatusOK {
		t.Fatalf("settings status = %d body=%s", rec.Code, rec.Body.String())
	}
	m.mu.RLock()
	gotDev := m.st.Files["/local/a.jpg"].Device
	curDev := m.cfg.DeviceName
	m.mu.RUnlock()
	if curDev != "নতুন ফোন" || gotDev != "নতুন ফোন" {
		t.Errorf("profile rename: cfg=%q record=%q", curDev, gotDev)
	}
}

func TestFolderStatsSkipRemote(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "Download")
	m, err := newManager("test-1.2", dir, false, "", "Phone A")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.WaitBackground)
	m.mu.Lock()
	m.cfg.Folders = []string{root}
	m.st.Files[filepath.Join(root, "a.jpg")] = &FileRecord{Size: 10, Device: "Phone A", MsgID: 1}
	m.st.Files[filepath.Join(root, "b.jpg")] = &FileRecord{Size: 15, Device: "Phone A", MsgID: 2}
	m.st.Files["tg:c:1:3"] = &FileRecord{Size: 100, Device: "Phone B", MsgID: 3, Remote: true, RemotePath: "Download/c.jpg"}
	m.mu.Unlock()
	st := m.Status()
	fs, ok := st.FolderStats[root]
	if !ok || fs.Count != 2 || fs.Bytes != 25 {
		t.Errorf("folder stats = %+v, want count=2 bytes=25", st.FolderStats)
	}
}
