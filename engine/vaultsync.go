package main

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
)

const vaultCaptionPrefix = "MTBackup/"

// vaultPeerForSync returns the history peer, a stable vault key and the chat
// id stored on records for the currently configured destination.
func (m *Manager) vaultPeerForSync() (tg.InputPeerClass, string, int64, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.cfg.VaultMode == VaultModeSaved || m.cfg.UseSaved {
		return &tg.InputPeerSelf{}, "saved", 0, true
	}
	if m.cfg.VaultChannelID == 0 {
		return nil, "", 0, false
	}
	return &tg.InputPeerChannel{ChannelID: m.cfg.VaultChannelID, AccessHash: m.cfg.VaultAccessHash},
		"c:" + strconv.FormatInt(m.cfg.VaultChannelID, 10), m.cfg.VaultChannelID, true
}

// parseVaultCaption extracts the device profile and remote folder path from a
// backup caption line like "📁 MTBackup/<Profile>/Download/photo.jpg".
func parseVaultCaption(caption string) (device, remote string, ok bool) {
	for _, line := range strings.Split(caption, "\n") {
		line = strings.TrimSpace(line)
		line = strings.TrimSpace(strings.TrimPrefix(line, "📁"))
		if !strings.HasPrefix(line, vaultCaptionPrefix) {
			continue
		}
		rest := strings.TrimPrefix(line, vaultCaptionPrefix)
		i := strings.Index(rest, "/")
		if i <= 0 || i+1 >= len(rest) {
			return "", "", false
		}
		dev := strings.TrimSpace(rest[:i])
		rem := strings.TrimSpace(rest[i+1:])
		if dev == "" || rem == "" {
			return "", "", false
		}
		return dev, rem, true
	}
	return "", "", false
}

// parseCaptionMTime reads the original file modification time embedded in the
// caption line "📦 1.2 MB • 2026-01-01 10:00".
func parseCaptionMTime(caption string, fallback int64) int64 {
	for _, line := range strings.Split(caption, "\n") {
		if !strings.Contains(line, "📦") || !strings.Contains(line, "•") {
			continue
		}
		parts := strings.Split(line, "•")
		if len(parts) < 2 {
			continue
		}
		raw := strings.TrimSpace(parts[len(parts)-1])
		if t, err := time.ParseInLocation("2006-01-02 15:04", raw, time.Local); err == nil {
			return t.Unix()
		}
	}
	return fallback
}

// vaultRecordFromMessage converts a Telegram vault message into a gallery
// FileRecord. Only document messages with a valid MTBackup caption are kept.
func vaultRecordFromMessage(vaultKey string, chatID int64, msg *tg.Message) (string, *FileRecord, bool) {
	if msg == nil || msg.ID <= 0 {
		return "", nil, false
	}
	md, ok := msg.Media.(*tg.MessageMediaDocument)
	if !ok || md == nil {
		return "", nil, false
	}
	doc, ok := md.Document.(*tg.Document)
	if !ok || doc == nil {
		return "", nil, false
	}
	device, remote, ok := parseVaultCaption(msg.Message)
	if !ok {
		return "", nil, false
	}
	name := ""
	for _, attr := range doc.Attributes {
		if fn, ok := attr.(*tg.DocumentAttributeFilename); ok && fn != nil && strings.TrimSpace(fn.FileName) != "" {
			name = filepath.Base(strings.TrimSpace(fn.FileName))
			break
		}
	}
	if name == "" || name == "." || name == "/" {
		name = filepath.Base(remote)
	}
	if name == "" || name == "." || name == "/" {
		return "", nil, false
	}
	uploaded := time.Unix(int64(msg.Date), 0)
	if msg.Date <= 0 {
		uploaded = time.Now()
	}
	mtime := parseCaptionMTime(msg.Message, uploaded.Unix())
	mime := strings.TrimSpace(doc.MimeType)
	if mime == "" {
		mime = mimeForName(name)
	}
	key := "tg:" + vaultKey + ":" + strconv.Itoa(msg.ID)
	rec := &FileRecord{
		Name:       name,
		Device:     device,
		Remote:     true,
		Size:       doc.Size,
		MTime:      mtime,
		MsgID:      msg.ID,
		ChatID:     chatID,
		UploadedAt: uploaded,
		RemotePath: remote,
		Kind:       classifyKind(name),
		MIME:       mime,
		TakenAt:    mtime,
	}
	return key, rec, true
}

// SyncVault indexes backup messages stored in the Telegram vault (including
// files uploaded by other phones of the same account) into the local state so
// the gallery can show every device combined or filtered per profile.
func (m *Manager) SyncVault(parent context.Context) error {
	if !m.isAuthorized() {
		return errors.New("আগে Telegram-এ লগইন করুন")
	}
	m.syncMu.Lock()
	defer m.syncMu.Unlock()
	if parent == nil {
		parent = context.Background()
	}
	ctx, client, cancel, err := m.apiContext(parent, 4*time.Minute)
	if err != nil {
		return err
	}
	defer cancel()

	peer, vkey, chatID, ok := m.vaultPeerForSync()
	if !ok {
		return nil
	}
	api := client.API()

	m.mu.Lock()
	if m.st.VaultKey != "" && m.st.VaultKey != vkey {
		for k, rec := range m.st.Files {
			if rec != nil && rec.Remote {
				delete(m.st.Files, k)
			}
		}
		m.st.VaultTopID = 0
	}
	m.st.VaultKey = vkey
	top := m.st.VaultTopID
	known := make(map[int]bool, len(m.st.Files))
	for _, rec := range m.st.Files {
		if rec != nil && rec.MsgID > 0 {
			known[rec.MsgID] = true
		}
	}
	m.mu.Unlock()

	added := 0
	offsetID := 0
	newest := top
	complete := false
	for page := 0; page < 300; page++ {
		if ctx.Err() != nil {
			break
		}
		res, gerr := api.MessagesGetHistory(ctx, &tg.MessagesGetHistoryRequest{
			Peer:     peer,
			OffsetID: offsetID,
			Limit:    100,
		})
		if gerr != nil {
			if added > 0 {
				m.persistState()
			}
			return mapTGError(gerr)
		}
		msgs := messagesOf(res)
		if len(msgs) == 0 {
			complete = true
			break
		}
		lastID := 0
		reachedOld := false
		type pendingRec struct {
			key string
			rec *FileRecord
		}
		var batch []pendingRec
		for _, mc := range msgs {
			msg, ok := mc.(*tg.Message)
			if !ok || msg == nil {
				continue
			}
			lastID = msg.ID
			if msg.ID > newest {
				newest = msg.ID
			}
			if top > 0 && msg.ID <= top {
				reachedOld = true
				break
			}
			if known[msg.ID] {
				continue
			}
			key, rec, ok := vaultRecordFromMessage(vkey, chatID, msg)
			if !ok {
				continue
			}
			known[msg.ID] = true
			batch = append(batch, pendingRec{key: key, rec: rec})
		}
		if len(batch) > 0 {
			m.mu.Lock()
			for _, nr := range batch {
				if _, exists := m.st.Files[nr.key]; !exists {
					m.st.Files[nr.key] = nr.rec
					added++
				}
			}
			m.mu.Unlock()
		}
		if reachedOld || len(msgs) < 100 || lastID == 0 || lastID == offsetID {
			complete = true
			break
		}
		if ctx.Err() != nil {
			break
		}
		offsetID = lastID
	}

	m.mu.Lock()
	// Only advance the newest cursor when the scan reached the end (or the
	// previous cursor). If it was cut short by time/page limits the next sync
	// resumes from the top and skips already indexed messages.
	if complete && newest > 0 {
		m.st.VaultTopID = newest
	}
	m.st.VaultKey = vkey
	if ctx.Err() == nil || added > 0 {
		m.st.VaultSyncedAt = time.Now()
	}
	m.mu.Unlock()
	m.persistState()
	if added > 0 {
		m.logf("☁️ ভল্ট থেকে %d টি ফাইল ইনডেক্স হয়েছে — সব ডিভাইস মিলিয়ে গ্যালারিতে দেখা যাবে", added)
	}
	return nil
}

// startVaultSyncLoop periodically syncs the vault index for the active client
// session. It ends automatically when the client context is cancelled.
func (m *Manager) startVaultSyncLoop(loopCtx context.Context, client *telegram.Client) {
	if loopCtx == nil {
		return
	}
	go func() {
		run := func() {
			ctx, cancel := context.WithTimeout(loopCtx, 4*time.Minute)
			err := m.SyncVault(ctx)
			cancel()
			if err != nil && loopCtx.Err() == nil {
				m.syncMu.Lock()
				shouldLog := time.Since(m.lastSyncErrLog) > 10*time.Minute
				if shouldLog {
					m.lastSyncErrLog = time.Now()
				}
				m.syncMu.Unlock()
				if shouldLog {
					m.logf("⚠️ ভল্ট ইনডেক্স আপডেট ব্যর্থ: %v", err)
				}
			}
		}
		run()
		t := time.NewTicker(3 * time.Minute)
		defer t.Stop()
		for {
			select {
			case <-loopCtx.Done():
				return
			case <-t.C:
				run()
			}
		}
	}()
}
