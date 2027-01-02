package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"mime"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/uploader"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

// remoteBase returns the top level folder name used in Telegram captions.
func remoteBase(folder string) string {
	clean := filepath.Clean(folder)
	if clean == "/" || clean == "." || clean == string(filepath.Separator) {
		return "root"
	}
	if clean == "/storage/emulated/0" || clean == "/sdcard" {
		return "sdcard"
	}
	base := filepath.Base(clean)
	if base == "." || base == string(filepath.Separator) || base == "" {
		return "root"
	}
	return base
}

// remotePathFor builds the virtual folder path shown in Telegram captions.
// For the shared Android storage root the path is kept relative to that root
// (e.g. "Download/photo.jpg") so every top-level folder appears directly under
// the device profile in the vault and in the gallery.
func remotePathFor(folder, path string) string {
	rel, err := filepath.Rel(folder, path)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		rel = filepath.Base(path)
	}
	clean := filepath.Clean(folder)
	if clean == "/storage/emulated/0" || clean == "/sdcard" {
		return filepath.ToSlash(rel)
	}
	return remoteBase(folder) + "/" + filepath.ToSlash(rel)
}

// shouldSkipDir reports whether a directory must not be traversed.
func shouldSkipDir(cfg *Config, root, path string) bool {
	name := filepath.Base(path)
	if !cfg.IncludeHidden && strings.HasPrefix(name, ".") {
		return true
	}
	rel, err := filepath.Rel(root, path)
	if err != nil {
		rel = name
	}
	cleanPath := filepath.Clean(path)
	for _, raw := range cfg.SkipFolders {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if filepath.IsAbs(raw) {
			if pathWithin(filepath.Clean(raw), cleanPath) {
				return true
			}
		} else {
			relSkip := strings.ToLower(filepath.ToSlash(filepath.Clean(raw)))
			if relLower := strings.ToLower(filepath.ToSlash(rel)); relLower == relSkip || strings.HasPrefix(relLower, relSkip+"/") {
				return true
			}
		}
	}
	relLower := strings.ToLower(filepath.ToSlash(rel))
	for _, ex := range cfg.Exclude {
		e := strings.ToLower(strings.Trim(filepath.ToSlash(filepath.Clean(ex)), "/"))
		if e == "" || e == "." {
			continue
		}
		if relLower == e || strings.HasPrefix(relLower, e+"/") {
			return true
		}
		if !strings.Contains(e, "/") && strings.EqualFold(name, e) {
			return true
		}
	}
	return false
}

// shouldSkipFile reports whether a directory entry is not a regular file we
// want to back up (hidden files, symlinks, sockets, devices...).
func shouldSkipFile(cfg *Config, d fs.DirEntry) bool {
	if !cfg.IncludeHidden && strings.HasPrefix(d.Name(), ".") {
		return true
	}
	if d.IsDir() {
		return true
	}
	return !d.Type().IsRegular()
}

func mimeTypeFor(name string) string {
	if t := mime.TypeByExtension(strings.ToLower(filepath.Ext(name))); t != "" {
		return t
	}
	return "application/octet-stream"
}

func sanitizeName(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		case r == ' ':
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-_")
	if out == "" {
		return "device"
	}
	return out
}

type scanItem struct {
	Folder string
	Path   string
	Remote string
	Size   int64
	MTime  int64
}

// cfgSnapshot returns a deep copy of the current config.
func (m *Manager) cfgSnapshot() *Config {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfg.clone()
}

// collectPending walks all configured folders and returns files that are new
// or changed since the last backup.
func (m *Manager) collectPending(ctx context.Context, cfg *Config) (items []scanItem, skippedLarge int, scanErrors int) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, folder := range cfg.Folders {
		folder = filepath.Clean(folder)
		if folder == "" || folder == "." {
			continue
		}
		if !cfg.folderBackupEnabled(folder) {
			continue
		}
		info, err := os.Stat(folder)
		if err != nil || !info.IsDir() {
			scanErrors++
			m.logs.Add("⚠️ ফোল্ডার পাওয়া যায়নি: %s", folder)
			continue
		}
		_ = filepath.WalkDir(folder, func(path string, d fs.DirEntry, werr error) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if werr != nil {
				scanErrors++
				if d != nil && d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				if path != folder && shouldSkipDir(cfg, folder, path) {
					return fs.SkipDir
				}
				return nil
			}
			if shouldSkipFile(cfg, d) {
				return nil
			}
			fi, err := d.Info()
			if err != nil {
				scanErrors++
				return nil
			}
			size := fi.Size()
			if cfg.MaxFileMB > 0 && size > int64(cfg.MaxFileMB)*1024*1024 {
				skippedLarge++
				return nil
			}
			mtime := fi.ModTime().Unix()
			if m.st.isBackedUp(path, size, mtime) {
				return nil
			}
			items = append(items, scanItem{
				Folder: folder,
				Path:   path,
				Remote: remotePathFor(folder, path),
				Size:   size,
				MTime:  mtime,
			})
			return nil
		})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Path < items[j].Path })
	return items, skippedLarge, scanErrors
}

// removeAfterBackup enforces delete-after-backup safely: the file is removed
// only when its folder is configured for deletion, it is a regular file (never
// a symlink), and its size/mtime are still exactly what was uploaded. A file
// that changed while uploading is never deleted. It returns (false, nil) when
// deletion is not configured for the file.
func removeAfterBackup(cfg *Config, item scanItem) (bool, error) {
	if !cfg.folderDeleteAfter(item.Path) {
		return false, nil
	}
	cur, err := os.Lstat(item.Path)
	if err != nil {
		return false, err
	}
	if !cur.Mode().IsRegular() || cur.Size() != item.Size || cur.ModTime().Unix() != item.MTime {
		return false, errors.New("আপলোডের সময় ফাইল পরিবর্তিত হয়েছে — মুছে ফেলা হয়নি")
	}
	if err := os.Remove(item.Path); err != nil {
		return false, err
	}
	return true, nil
}

type uploadProgress struct{ m *Manager }

func (p uploadProgress) Chunk(ctx context.Context, state uploader.ProgressState) error {
	p.m.mu.Lock()
	p.m.currentUploaded = state.Uploaded
	p.m.mu.Unlock()
	return nil
}

func extractMessageID(u tg.UpdatesClass) int {
	switch v := u.(type) {
	case *tg.Updates:
		for _, raw := range v.Updates {
			switch x := raw.(type) {
			case *tg.UpdateMessageID:
				if x.ID != 0 {
					return x.ID
				}
			case *tg.UpdateNewChannelMessage:
				if msg, ok := x.Message.(*tg.Message); ok {
					return msg.ID
				}
			case *tg.UpdateNewMessage:
				if msg, ok := x.Message.(*tg.Message); ok {
					return msg.ID
				}
			}
		}
	case *tg.UpdateShortSentMessage:
		return v.ID
	}
	return 0
}

func (m *Manager) sendMediaRetry(ctx context.Context, api *tg.Client, req *tg.MessagesSendMediaRequest) (tg.UpdatesClass, error) {
	var (
		upd tg.UpdatesClass
		err error
	)
	for attempt := 0; attempt < 4; attempt++ {
		upd, err = api.MessagesSendMedia(ctx, req)
		if err == nil {
			return upd, nil
		}
		if d, ok := tgerr.AsFloodWait(err); ok {
			m.logf("⏳ Telegram rate limit — %s অপেক্ষা করা হচ্ছে", d.Round(time.Second))
			select {
			case <-time.After(d + time.Second):
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return nil, err
	}
	return nil, err
}

// uploadOne uploads a single file and posts it into the vault.
func (m *Manager) uploadOne(ctx context.Context, api *tg.Client, up *uploader.Uploader, item scanItem) (int, error) {
	m.mu.Lock()
	m.currentFile = item.Remote
	m.currentUploaded = 0
	m.currentTotal = item.Size
	dev := m.cfg.DeviceName
	m.mu.Unlock()

	inputFile, err := up.FromPath(ctx, item.Path)
	if err != nil {
		return 0, fmt.Errorf("আপলোড ব্যর্থ: %w", err)
	}
	name := filepath.Base(item.Path)
	caption := fmt.Sprintf("📁 MTBackup/%s/%s\n📦 %s • %s", dev, item.Remote, formatBytes(item.Size), time.Unix(item.MTime, 0).Format("2006-01-02 15:04"))
	req := &tg.MessagesSendMediaRequest{
		Peer: m.vaultPeer(),
		Media: &tg.InputMediaUploadedDocument{
			File:      inputFile,
			MimeType:  mimeTypeFor(name),
			ForceFile: true,
			Attributes: []tg.DocumentAttributeClass{
				&tg.DocumentAttributeFilename{FileName: name},
			},
		},
		Message:  caption,
		RandomID: randomInt64(),
		Silent:   true,
	}
	upd, err := m.sendMediaRetry(ctx, api, req)
	if err != nil {
		return 0, err
	}
	return extractMessageID(upd), nil
}

func failSuffix(failed int) string {
	if failed > 0 {
		return fmt.Sprintf(" (ব্যর্থ: %d)", failed)
	}
	return ""
}

func (m *Manager) finishScan() {
	m.mu.Lock()
	if m.authorized {
		if m.cfg.BackupPaused {
			m.phase = "paused"
		} else {
			m.phase = "idle"
		}
	}
	m.currentFile = ""
	m.currentUploaded = 0
	m.currentTotal = 0
	if m.cfg.AutoBackup && !m.cfg.BackupPaused {
		m.nextScanAt = time.Now().Add(time.Duration(m.cfg.IntervalMinutes) * time.Minute)
	} else {
		m.nextScanAt = time.Time{}
	}
	m.mu.Unlock()
}

func (m *Manager) setNextScan() {
	m.mu.Lock()
	if m.cfg.AutoBackup && !m.cfg.BackupPaused {
		m.nextScanAt = time.Now().Add(time.Duration(m.cfg.IntervalMinutes) * time.Minute)
	} else {
		m.nextScanAt = time.Time{}
	}
	m.mu.Unlock()
}

func (m *Manager) autoBackupEnabled() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfg.AutoBackup
}

func (m *Manager) autoBackupConfig() (auto, wifiOnly, wifi bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfg.AutoBackup, m.cfg.WifiOnly, m.wifi
}

// runCycle performs one scan + upload pass.
func (m *Manager) runCycle(ctx context.Context, client *telegram.Client, api *tg.Client, up *uploader.Uploader, manual bool) {
	if ctx.Err() != nil || !m.isAuthorized() {
		return
	}
	m.mu.RLock()
	paused := m.cfg.BackupPaused
	m.mu.RUnlock()
	if paused {
		m.finishScan()
		return
	}

	// Make sure the vault channel exists (retry at most every 30 minutes).
	m.mu.RLock()
	needVault := m.cfg.VaultMode == VaultModeChannel && !m.cfg.UseSaved && m.cfg.VaultChannelID == 0
	lastAttempt := m.lastVaultAttempt
	m.mu.RUnlock()
	if needVault && (lastAttempt.IsZero() || time.Since(lastAttempt) > 30*time.Minute) {
		m.mu.Lock()
		m.lastVaultAttempt = time.Now()
		m.mu.Unlock()
		vctx, vcancel := context.WithTimeout(ctx, 40*time.Second)
		if err := m.ensureVault(vctx, client); err != nil {
			m.logf("⚠️ ভল্ট তৈরি ব্যর্থ: %v", err)
		}
		vcancel()
		m.persistConfig()
	}

	cfg := m.cfgSnapshot()
	m.mu.Lock()
	m.phase = "scanning"
	m.cycleUploaded = 0
	m.cycleUploadedBytes = 0
	m.cycleFailed = 0
	m.lastError = ""
	m.currentFile = ""
	m.currentUploaded = 0
	m.currentTotal = 0
	m.mu.Unlock()
	if manual {
		m.logf("🔍 স্ক্যান শুরু হচ্ছে…")
	}

	items, skippedLarge, scanErrors := m.collectPending(ctx, cfg)
	if ctx.Err() != nil {
		m.finishScan()
		return
	}

	var pendingBytes int64
	for _, it := range items {
		pendingBytes += it.Size
	}
	m.mu.Lock()
	m.pendingFiles = len(items)
	m.pendingBytes = pendingBytes
	m.st.LastScan = time.Now()
	if len(items) > 0 {
		m.phase = "backing_up"
	} else {
		m.phase = "idle"
	}
	m.mu.Unlock()
	m.persistState()

	if scanErrors > 0 {
		m.logf("⚠️ স্ক্যানে %d টি ফোল্ডার/ফাইল পড়া যায়নি (অনুমতি বা লক)", scanErrors)
	}
	if skippedLarge > 0 {
		m.logf("ℹ️ %d টি ফাইল %d MB-এর চেয়ে বড় হওয়ায় বাদ দেওয়া হয়েছে", skippedLarge, cfg.MaxFileMB)
	}
	if len(items) == 0 {
		if manual {
			m.logf("✅ নতুন ফাইল নেই — সবকিছু আপ-টু-ডেট")
		}
		m.finishScan()
		return
	}
	m.logf("📤 %d টি নতুন ফাইল আপলোড হবে (%s)", len(items), formatBytes(pendingBytes))

	uploaded, failed := 0, 0
	var uploadedBytes int64
	for idx, item := range items {
		if ctx.Err() != nil || !m.isAuthorized() || m.isPaused() {
			break
		}
		fi, statErr := os.Stat(item.Path)
		if statErr != nil || !fi.Mode().IsRegular() {
			continue
		}
		m.mu.Lock()
		m.currentFile = item.Remote
		m.currentTotal = item.Size
		m.currentUploaded = 0
		m.pendingFiles = len(items) - idx
		m.mu.Unlock()

		msgID, err := m.uploadOne(ctx, api, up, item)
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			if tgerr.Is(err, "AUTH_KEY_UNREGISTERED", "AUTH_KEY_INVALID", "SESSION_REVOKED") {
				failed++
				m.mu.Lock()
				m.cycleFailed = failed
				m.lastError = "সেশনের মেয়াদ শেষ — আবার লগইন করুন"
				m.mu.Unlock()
				m.logf("❌ সেশন মেয়াদোত্তীর্ণ — আবার লগইন করুন")
				break
			}
			if tgerr.Is(err, "CHANNEL_INVALID", "CHANNEL_PRIVATE") {
				m.logf("⚠️ ভল্ট চ্যানেল পাওয়া যাচ্ছে না — পুনরায় তৈরি করা হবে")
				m.resetVaultChannel()
			}
			failed++
			msg := mapTGError(err).Error()
			m.mu.Lock()
			m.cycleFailed = failed
			m.lastError = msg
			m.mu.Unlock()
			m.logf("❌ %s — %s", item.Remote, msg)
			continue
		}

		uploaded++
		uploadedBytes += item.Size
		now := time.Now()
		kind := classifyKind(item.Path)
		takenAt := item.MTime
		if kind == KindImage {
			takenAt = takenAtFor(item.Path, item.MTime)
		}
		rec := &FileRecord{
			Size:       item.Size,
			MTime:      item.MTime,
			MsgID:      msgID,
			UploadedAt: now,
			RemotePath: item.Remote,
			Kind:       kind,
			MIME:       mimeForName(item.Path),
			TakenAt:    takenAt,
			Device:     cfg.DeviceName,
			Name:       filepath.Base(item.Path),
		}
		// Remember which chat holds the message so the gallery can fetch the
		// file back from Telegram if the local copy is deleted later.
		if cfg.VaultMode != VaultModeSaved && !cfg.UseSaved && cfg.VaultChannelID != 0 {
			rec.ChatID = cfg.VaultChannelID
		}
		m.mu.Lock()
		m.st.Files[item.Path] = rec
		m.st.LastBackup = now
		m.cycleUploaded = uploaded
		m.cycleUploadedBytes = uploadedBytes
		m.mu.Unlock()

		// Build the gallery thumbnail for images right after upload so the
		// gallery is instant even for huge photo libraries. Failures are
		// non-fatal: the gallery falls back to on-demand generation.
		if kind == KindImage {
			if w, h, terr := m.ensureImageThumb(item.Path); terr == nil {
				m.mu.Lock()
				if r := m.st.Files[item.Path]; r != nil {
					r.Thumb = true
					if w > 0 {
						r.Width = w
						r.Height = h
					}
				}
				m.mu.Unlock()
			} else {
				m.logf("ℹ️ থাম্বনেইল তৈরি হয়নি: %s (%v)", filepath.Base(item.Path), terr)
			}
		}

		// Optional delete-after-backup: only after the record is saved and the
		// thumbnail has been generated, and only when the local file still has
		// the exact size/mtime that was uploaded (never delete a file that
		// changed while it was being uploaded). The backup record is kept so
		// the gallery can still fetch the file from Telegram.
		if cfg.folderDeleteAfter(item.Path) {
			deleted, derr := removeAfterBackup(cfg, item)
			if deleted {
				m.removeLocalStatCache(item.Path)
				m.logf("🗑️ ব্যাকআপের পর স্থানীয় ফাইল মুছে ফেলা হয়েছে: %s", item.Remote)
			} else if derr != nil && !errors.Is(derr, os.ErrNotExist) {
				m.logf("⚠️ ব্যাকআপের পর ফাইল মুছতে ব্যর্থ: %s (%v)", item.Remote, derr)
			}
		}

		if uploaded%10 == 0 {
			m.persistState()
		}
		m.logf("✅ %s (%s)", item.Remote, formatBytes(item.Size))
		select {
		case <-time.After(120 * time.Millisecond):
		case <-ctx.Done():
		}
	}
	m.mu.Lock()
	m.cycleFailed = failed
	m.mu.Unlock()
	m.persistState()
	m.fsInvalidate()

	if uploaded > 0 && cfg.Manifest && ctx.Err() == nil {
		mctx, mcancel := context.WithTimeout(ctx, 150*time.Second)
		if err := m.uploadManifest(mctx, api, up, cfg); err != nil {
			m.logf("⚠️ ম্যানিফেস্ট আপলোড ব্যর্থ: %v", err)
		} else {
			m.logf("📋 ম্যানিফেস্ট আপডেট হয়েছে")
		}
		mcancel()
	}
	if ctx.Err() != nil {
		m.finishScan()
		return
	}
	if uploaded > 0 {
		m.logf("🎉 ব্যাকআপ সম্পন্ন: %d টি ফাইল (%s) আপলোড হয়েছে%s", uploaded, formatBytes(uploadedBytes), failSuffix(failed))
	} else if failed > 0 {
		m.logf("⚠️ এই রাউন্ডে কোনো ফাইল আপলোড হয়নি — %d টি ব্যর্থ", failed)
	}
	m.finishScan()
}

type manifestFile struct {
	Path       string    `json:"path"`
	RemotePath string    `json:"remote_path,omitempty"`
	Size       int64     `json:"size"`
	MTime      int64     `json:"mtime"`
	MessageID  int       `json:"message_id,omitempty"`
	UploadedAt time.Time `json:"uploaded_at"`
}

type manifestDoc struct {
	App        string         `json:"app"`
	Version    string         `json:"version"`
	Device     string         `json:"device"`
	UpdatedAt  time.Time      `json:"updated_at"`
	TotalFiles int            `json:"total_files"`
	TotalBytes int64          `json:"total_bytes"`
	Files      []manifestFile `json:"files"`
}

func (m *Manager) buildManifest(cfg *Config) ([]byte, int, int64, error) {
	m.mu.RLock()
	paths := m.st.sortedPaths()
	doc := manifestDoc{
		App:       "MTBackup",
		Version:   m.version,
		Device:    cfg.DeviceName,
		UpdatedAt: time.Now().UTC(),
	}
	for _, p := range paths {
		rec := m.st.Files[p]
		// Vault-indexed records from other devices belong to their own
		// manifests, not to this device's manifest.
		if rec == nil || rec.Remote {
			continue
		}
		doc.Files = append(doc.Files, manifestFile{
			Path:       p,
			RemotePath: rec.RemotePath,
			Size:       rec.Size,
			MTime:      rec.MTime,
			MessageID:  rec.MsgID,
			UploadedAt: rec.UploadedAt,
		})
		doc.TotalFiles++
		doc.TotalBytes += rec.Size
	}
	m.mu.RUnlock()
	data, err := json.MarshalIndent(doc, "", "  ")
	return data, doc.TotalFiles, doc.TotalBytes, err
}

// uploadManifest stores a small JSON index of all backed up files in the vault
// (replacing the previous manifest message) so the backup is browsable from
// any Telegram client.
func (m *Manager) uploadManifest(ctx context.Context, api *tg.Client, up *uploader.Uploader, cfg *Config) error {
	data, count, total, err := m.buildManifest(cfg)
	if err != nil {
		return err
	}
	fileName := "mtbackup-manifest-" + sanitizeName(cfg.DeviceName) + ".json"
	inputFile, err := up.FromBytes(ctx, fileName, data)
	if err != nil {
		return fmt.Errorf("manifest আপলোড: %w", err)
	}
	req := &tg.MessagesSendMediaRequest{
		Peer: m.vaultPeer(),
		Media: &tg.InputMediaUploadedDocument{
			File:      inputFile,
			MimeType:  "application/json",
			ForceFile: true,
			Attributes: []tg.DocumentAttributeClass{
				&tg.DocumentAttributeFilename{FileName: fileName},
			},
		},
		Message:  fmt.Sprintf("📋 MTBackup Manifest • %s • %d files • %s", cfg.DeviceName, count, formatBytes(total)),
		RandomID: randomInt64(),
		Silent:   true,
	}
	upd, err := m.sendMediaRetry(ctx, api, req)
	if err != nil {
		return err
	}
	newID := extractMessageID(upd)
	if newID == 0 {
		return fmt.Errorf("manifest message ID পাওয়া যায়নি")
	}
	m.mu.Lock()
	oldID := m.st.ManifestMsgID
	m.st.ManifestMsgID = newID
	m.mu.Unlock()
	m.persistState()
	if oldID > 0 && oldID != newID {
		if derr := m.deleteVaultMessage(ctx, api, oldID); derr != nil {
			m.logf("ℹ️ পুরনো ম্যানিফেস্ট মুছতে ব্যর্থ: %v", derr)
		}
	}
	return nil
}

// startBackupLoop launches the automatic backup goroutine for one client run.
func (m *Manager) startBackupLoop(loopCtx context.Context, client *telegram.Client, immediate bool) {
	if loopCtx == nil {
		return
	}
	m.mu.Lock()
	if m.backupStarted {
		m.mu.Unlock()
		return
	}
	m.backupStarted = true
	m.backupCtx = loopCtx
	m.mu.Unlock()
	up := client.Uploader().WithProgress(uploadProgress{m: m})
	go m.backupLoop(loopCtx, client, up, immediate)
}

func (m *Manager) isPaused() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfg.BackupPaused
}

// runCycleControlled runs one scan/upload pass with a cancellable context so a
// pause request can stop an in-flight upload immediately.
func (m *Manager) runCycleControlled(ctx context.Context, client *telegram.Client, api *tg.Client, up *uploader.Uploader, manual bool) {
	m.mu.Lock()
	if m.cfg.BackupPaused {
		m.mu.Unlock()
		return
	}
	cctx, cancel := context.WithCancel(ctx)
	m.cycleCancel = cancel
	m.mu.Unlock()

	m.runCycle(cctx, client, api, up, manual)

	cancel()
	m.mu.Lock()
	m.cycleCancel = nil
	if m.authorized {
		if m.cfg.BackupPaused {
			m.phase = "paused"
			m.nextScanAt = time.Time{}
		} else if m.phase == "backing_up" || m.phase == "scanning" {
			m.phase = "idle"
		}
	}
	m.currentFile = ""
	m.currentUploaded = 0
	m.currentTotal = 0
	m.mu.Unlock()
}

func (m *Manager) backupLoop(ctx context.Context, client *telegram.Client, up *uploader.Uploader, immediate bool) {
	api := client.API()
	defer func() {
		m.mu.Lock()
		m.backupStarted = false
		if m.authorized {
			if m.cfg.BackupPaused {
				m.phase = "paused"
			} else if m.phase == "backing_up" || m.phase == "scanning" {
				m.phase = "idle"
			}
		}
		m.mu.Unlock()
	}()
	if immediate && m.autoBackupEnabled() && !m.isPaused() {
		m.runCycleControlled(ctx, client, api, up, true)
	}
	for {
		if ctx.Err() != nil {
			return
		}
		m.mu.RLock()
		auto := m.cfg.AutoBackup
		paused := m.cfg.BackupPaused
		interval := time.Duration(m.cfg.IntervalMinutes) * time.Minute
		next := m.nextScanAt
		last := m.st.LastScan
		m.mu.RUnlock()

		var wait time.Duration
		switch {
		case paused:
			wait = 12 * time.Hour
		case !auto:
			wait = 12 * time.Hour
		case next.IsZero() && last.IsZero():
			wait = time.Second
		case next.IsZero():
			wait = interval
		default:
			wait = time.Until(next)
			if wait < time.Second {
				wait = time.Second
			}
		}

		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-m.scanTriggerCh:
			timer.Stop()
			m.runCycleControlled(ctx, client, api, up, true)
		case <-m.scanResetCh:
			timer.Stop()
		case <-timer.C:
			auto2, wifiOnly, wifi := m.autoBackupConfig()
			if !auto2 || m.isPaused() {
				continue
			}
			if wifiOnly && !wifi {
				m.logf("📶 Wi-Fi সংযোগ নেই — অটো ব্যাকআপ স্কিপ হয়েছে")
				m.setNextScan()
				continue
			}
			m.runCycleControlled(ctx, client, api, up, false)
		}
	}
}
