package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gotd/td/telegram/downloader"
	"github.com/gotd/td/tg"
)

// galleryItem is one entry of the /api/gallery response.
type galleryItem struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Path       string    `json:"path"`
	RemotePath string    `json:"remote_path,omitempty"`
	Device     string    `json:"device"`
	Remote     bool      `json:"remote,omitempty"`
	Kind       string    `json:"kind"`
	Ext        string    `json:"ext"`
	MIME       string    `json:"mime"`
	Size       int64     `json:"size"`
	TakenAt    int64     `json:"taken_at"`
	UploadedAt time.Time `json:"uploaded_at"`
	MsgID      int       `json:"msg_id"`
	HasThumb   bool      `json:"has_thumb"`
	HasLocal   bool      `json:"has_local"`
	Width      int       `json:"width,omitempty"`
	Height     int       `json:"height,omitempty"`
	ThumbURL   string    `json:"thumb_url"`
	MediaURL   string    `json:"media_url"`
}

// deviceSummary is one entry of the devices list in /api/gallery.
type deviceSummary struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
	Bytes int64  `json:"bytes"`
}

type localCheck struct {
	ok bool
	at time.Time
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

// localExists caches filesystem existence checks for a short time so gallery
// listing stays fast on Android's FUSE storage.
func (m *Manager) localExists(path string) bool {
	m.statMu.Lock()
	if m.statCache == nil {
		m.statCache = map[string]localCheck{}
	}
	if c, ok := m.statCache[path]; ok && time.Since(c.at) < 45*time.Second {
		m.statMu.Unlock()
		return c.ok
	}
	m.statMu.Unlock()

	ok := fileExists(path)

	m.statMu.Lock()
	if len(m.statCache) > 50000 {
		m.statCache = map[string]localCheck{}
	}
	m.statCache[path] = localCheck{ok: ok, at: time.Now()}
	m.statMu.Unlock()
	return ok
}

// removeLocalStatCache drops one cached existence check after a file is
// deleted locally (delete-after-backup).
func (m *Manager) removeLocalStatCache(path string) {
	m.statMu.Lock()
	if m.statCache != nil {
		delete(m.statCache, path)
	}
	m.statMu.Unlock()
}

// startEnrich kicks off a one-time background pass that fills gallery metadata
// (kind, MIME, EXIF taken date) for files backed up by older versions.
func (m *Manager) startEnrich() {
	m.enrichOnce.Do(func() {
		m.bgWG.Add(1)
		go func() {
			defer m.bgWG.Done()
			m.enrichGalleryMetadata()
		}()
	})
}

// WaitBackground blocks until the background metadata enrichment pass finished.
func (m *Manager) WaitBackground() {
	m.bgWG.Wait()
}

func (m *Manager) enrichGalleryMetadata() {
	type todo struct {
		path  string
		mtime int64
		kind  string
		taken int64
	}
	m.mu.RLock()
	list := make([]todo, 0, len(m.st.Files))
	for path, rec := range m.st.Files {
		if rec == nil || rec.MsgID == 0 || rec.Remote {
			continue
		}
		if rec.TakenAt == 0 || rec.Kind == "" || rec.MIME == "" {
			list = append(list, todo{path: path, mtime: rec.MTime, kind: rec.Kind, taken: rec.TakenAt})
		}
	}
	m.mu.RUnlock()
	if len(list) == 0 {
		return
	}
	changed := 0
	for _, t := range list {
		kind := t.kind
		if kind == "" {
			kind = classifyKind(t.path)
		}
		taken := t.taken
		if taken == 0 {
			taken = t.mtime
			if kind == KindImage && fileExists(t.path) {
				if ts := exifTakenAt(t.path); ts > 0 {
					taken = ts
				}
			}
		}
		m.mu.Lock()
		if rec := m.st.Files[t.path]; rec != nil {
			if rec.Kind == "" {
				rec.Kind = kind
			}
			if rec.MIME == "" {
				rec.MIME = mimeForName(t.path)
			}
			if rec.TakenAt == 0 {
				rec.TakenAt = taken
			}
			if rec.RemotePath == "" {
				rec.RemotePath = filepath.Base(t.path)
			}
			changed++
		}
		m.mu.Unlock()
		if changed > 0 && changed%100 == 0 {
			m.persistState()
		}
	}
	if changed > 0 {
		m.persistState()
	}
}

// completeRecord fills gallery metadata for records created before the gallery
// existed. The caller must hold m.mu (read or write).
func completeRecordLocked(path string, rec *FileRecord) {
	if rec.Kind == "" {
		rec.Kind = classifyKind(path)
	}
	if rec.MIME == "" {
		rec.MIME = mimeForName(path)
	}
	if rec.TakenAt == 0 {
		if rec.MTime > 0 {
			rec.TakenAt = rec.MTime
		} else if !rec.UploadedAt.IsZero() {
			rec.TakenAt = rec.UploadedAt.Unix()
		}
	}
	if rec.RemotePath == "" {
		rec.RemotePath = filepath.Base(path)
	}
	if rec.Name == "" {
		if rec.Remote {
			rec.Name = filepath.Base(rec.RemotePath)
		} else {
			rec.Name = filepath.Base(path)
		}
	}
}

func (m *Manager) findRecordByID(id string) (string, FileRecord, bool) {
	if len(id) != 20 {
		return "", FileRecord{}, false
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	for path, rec := range m.st.Files {
		if rec == nil {
			continue
		}
		if recordID(path) == id {
			return path, *rec, true
		}
	}
	return "", FileRecord{}, false
}

// markThumb records that a thumbnail now exists for path and persists state at
// most once every few seconds.
func (m *Manager) markThumb(path string) {
	m.mu.Lock()
	if rec := m.st.Files[path]; rec != nil {
		rec.Thumb = true
	}
	needPersist := time.Since(m.lastThumbPersist) > 5*time.Second
	if needPersist {
		m.lastThumbPersist = time.Now()
	}
	m.mu.Unlock()
	if needPersist {
		m.persistState()
	}
}

// setTakenAt updates the EXIF taken date of a record after its file has been
// downloaded from Telegram (used for remote-only photos).
func (m *Manager) setTakenAt(path string, ts int64) {
	if ts <= 0 {
		return
	}
	m.mu.Lock()
	changed := false
	if rec := m.st.Files[path]; rec != nil && rec.TakenAt != ts {
		rec.TakenAt = ts
		changed = true
	}
	m.mu.Unlock()
	if changed {
		m.persistState()
	}
}

// ensureMediaCached makes sure the original bytes of a record are available in
// the local cache, downloading them from Telegram when needed. Concurrent
// requests for the same record are serialized.
func (m *Manager) ensureMediaCached(parent context.Context, rec FileRecord, path, id string) (string, error) {
	name := rec.Name
	if name == "" {
		name = filepath.Base(path)
	}
	if !rec.Remote && fileExists(path) {
		return path, nil
	}
	cached := m.mediaCachePath(id, extOf(name))
	if fileExists(cached) {
		return cached, nil
	}
	v, _ := m.mediaLocks.LoadOrStore(id, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	defer mu.Unlock()
	if fileExists(cached) {
		return cached, nil
	}
	if err := m.downloadFromTelegram(parent, rec, cached); err != nil {
		return "", err
	}
	if classifyKind(name) == KindImage {
		if ts := exifTakenAt(cached); ts > 0 {
			m.setTakenAt(path, ts)
		}
	}
	return cached, nil
}

func (s *Server) handleGallery(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	q := r.URL.Query()
	kindFilter := strings.ToLower(strings.TrimSpace(q.Get("kind")))
	if kindFilter == "" {
		kindFilter = "all"
	}
	deviceFilter := strings.TrimSpace(q.Get("device"))
	if strings.EqualFold(deviceFilter, "all") {
		deviceFilter = ""
	}
	sortBy := strings.ToLower(strings.TrimSpace(q.Get("sort")))
	if sortBy == "" {
		sortBy = "taken"
	}
	order := strings.ToLower(strings.TrimSpace(q.Get("order")))
	search := strings.ToLower(strings.TrimSpace(q.Get("q")))
	offset, _ := strconv.Atoi(q.Get("offset"))
	if offset < 0 {
		offset = 0
	}
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 {
		limit = 60
	}
	if limit > 200 {
		limit = 200
	}

	m := s.m
	// Lazily upgrade old records (EXIF dates, kinds) in the background.
	m.startEnrich()
	m.mu.RLock()
	curDevice := m.cfg.DeviceName
	type snapshot struct {
		path string
		rec  FileRecord
	}
	all := make([]snapshot, 0, len(m.st.Files))
	byMsg := make(map[int]int)
	for path, rec := range m.st.Files {
		if rec == nil || rec.MsgID == 0 {
			continue
		}
		cp := *rec
		completeRecordLocked(path, &cp)
		if cp.Device == "" {
			cp.Device = curDevice
		}
		// The same Telegram message can exist both as a local record and as a
		// vault-indexed remote record; show it once, preferring the local one.
		if cp.MsgID > 0 {
			if idx, ok := byMsg[cp.MsgID]; ok {
				if all[idx].rec.Remote && !cp.Remote {
					all[idx] = snapshot{path: path, rec: cp}
				}
				continue
			}
			byMsg[cp.MsgID] = len(all)
		}
		all = append(all, snapshot{path: path, rec: cp})
	}
	m.mu.RUnlock()

	counts := map[string]int{KindImage: 0, KindVideo: 0, KindAudio: 0, KindDoc: 0}
	devCounts := map[string]int{}
	devBytes := map[string]int64{}
	allDevices := map[string]bool{}
	type filtered struct {
		item galleryItem
		rec  FileRecord
	}
	matched := make([]filtered, 0, len(all))
	for _, sn := range all {
		rec := sn.rec
		name := rec.Name
		if name == "" {
			name = filepath.Base(sn.path)
		}
		hay := strings.ToLower(name + " " + sn.path + " " + rec.RemotePath + " " + rec.Device)
		if search != "" && !strings.Contains(hay, search) {
			continue
		}
		allDevices[rec.Device] = true
		// Kind counters respect the selected device profile and search.
		if deviceFilter == "" || rec.Device == deviceFilter {
			counts[rec.Kind]++
		}
		// Device counters respect the selected kind and search.
		if kindFilter == "all" || rec.Kind == kindFilter {
			devCounts[rec.Device]++
			devBytes[rec.Device] += rec.Size
		}
		if deviceFilter != "" && rec.Device != deviceFilter {
			continue
		}
		if kindFilter != "all" && kindFilter != "by" && rec.Kind != kindFilter {
			continue
		}
		id := recordID(sn.path)
		item := galleryItem{
			ID:         id,
			Name:       name,
			RemotePath: rec.RemotePath,
			Device:     rec.Device,
			Remote:     rec.Remote,
			Kind:       rec.Kind,
			Ext:        extOf(name),
			MIME:       rec.MIME,
			Size:       rec.Size,
			TakenAt:    rec.TakenAt,
			UploadedAt: rec.UploadedAt,
			MsgID:      rec.MsgID,
			HasThumb:   rec.Thumb || fileExists(m.thumbPath(id)),
			Width:      rec.Width,
			Height:     rec.Height,
			ThumbURL:   "/api/thumb/" + id,
			MediaURL:   "/api/media/" + id,
		}
		if !rec.Remote {
			item.Path = sn.path
			item.HasLocal = m.localExists(sn.path)
		}
		matched = append(matched, filtered{item: item, rec: rec})
	}

	asc := order == "asc"
	switch sortBy {
	case "uploaded":
		sort.SliceStable(matched, func(i, j int) bool {
			if asc {
				return matched[i].item.UploadedAt.Before(matched[j].item.UploadedAt)
			}
			return matched[i].item.UploadedAt.After(matched[j].item.UploadedAt)
		})
	case "name":
		sort.SliceStable(matched, func(i, j int) bool {
			a, b := strings.ToLower(matched[i].item.Name), strings.ToLower(matched[j].item.Name)
			if asc {
				return a < b
			}
			return a > b
		})
	case "size":
		sort.SliceStable(matched, func(i, j int) bool {
			if asc {
				return matched[i].item.Size < matched[j].item.Size
			}
			return matched[i].item.Size > matched[j].item.Size
		})
	default: // taken
		sort.SliceStable(matched, func(i, j int) bool {
			if matched[i].item.TakenAt != matched[j].item.TakenAt {
				if asc {
					return matched[i].item.TakenAt < matched[j].item.TakenAt
				}
				return matched[i].item.TakenAt > matched[j].item.TakenAt
			}
			if asc {
				return matched[i].item.UploadedAt.Before(matched[j].item.UploadedAt)
			}
			return matched[i].item.UploadedAt.After(matched[j].item.UploadedAt)
		})
	}

	var totalBytes int64
	for _, f := range matched {
		totalBytes += f.item.Size
	}
	total := len(matched)
	var items []galleryItem
	hasMore := false
	if offset >= total {
		items = []galleryItem{}
	} else {
		end := offset + limit
		if end < total {
			hasMore = true
		} else {
			end = total
		}
		items = make([]galleryItem, 0, end-offset)
		for _, f := range matched[offset:end] {
			items = append(items, f.item)
		}
	}
	if items == nil {
		items = []galleryItem{}
	}

	devices := make([]deviceSummary, 0, len(allDevices))
	for name := range allDevices {
		devices = append(devices, deviceSummary{Name: name, Count: devCounts[name], Bytes: devBytes[name]})
	}
	sort.Slice(devices, func(i, j int) bool {
		if devices[i].Count != devices[j].Count {
			return devices[i].Count > devices[j].Count
		}
		return devices[i].Name < devices[j].Name
	})

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"total":    total,
		"offset":   offset,
		"limit":    limit,
		"has_more": hasMore,
		"devices":  devices,
		"counts": map[string]any{
			"all":   counts[KindImage] + counts[KindVideo] + counts[KindAudio] + counts[KindDoc],
			"image": counts[KindImage],
			"video": counts[KindVideo],
			"audio": counts[KindAudio],
			"doc":   counts[KindDoc],
			"bytes": totalBytes,
		},
		"items": items,
	})
}

func (s *Server) handleThumb(w http.ResponseWriter, r *http.Request) {
	id := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/thumb/"), "/")
	if len(id) != 20 {
		writeErr(w, http.StatusNotFound, "থাম্বনেইল পাওয়া যায়নি")
		return
	}
	switch r.Method {
	case http.MethodGet:
		path, rec, ok := s.m.findRecordByID(id)
		if !ok {
			writeErr(w, http.StatusNotFound, "ফাইল পাওয়া যায়নি")
			return
		}
		name := rec.Name
		if name == "" {
			name = filepath.Base(path)
		}
		tp := s.m.thumbPath(id)
		if !fileExists(tp) {
			kind := rec.Kind
			if kind == "" {
				kind = classifyKind(name)
			}
			if kind != KindImage {
				writeErr(w, http.StatusNotFound, "থাম্বনেইল নেই")
				return
			}
			src, err := s.m.ensureMediaCached(r.Context(), rec, path, id)
			if err != nil {
				writeErr(w, http.StatusBadGateway, err.Error())
				return
			}
			if _, _, err := makeImageThumb(src, tp); err != nil {
				writeErr(w, http.StatusInternalServerError, "থাম্বনেইল তৈরি করা যায়নি")
				return
			}
			s.m.markThumb(path)
		}
		serveThumbFile(w, r, tp)

	case http.MethodPost:
		path, _, ok := s.m.findRecordByID(id)
		if !ok {
			writeErr(w, http.StatusNotFound, "ফাইল পাওয়া যায়নি")
			return
		}
		data, err := io.ReadAll(io.LimitReader(r.Body, 800<<10))
		if err != nil || len(data) < 64 {
			writeErr(w, http.StatusBadRequest, "থাম্বনেইল ডেটা সঠিক নয়")
			return
		}
		ct := http.DetectContentType(data)
		if ct != "image/jpeg" && ct != "image/png" && ct != "image/webp" {
			writeErr(w, http.StatusBadRequest, "শুধু JPEG/PNG/WebP থাম্বনেইল গ্রহণযোগ্য")
			return
		}
		if err := atomicWrite(s.m.thumbPath(id), data, 0o600); err != nil {
			writeErr(w, http.StatusInternalServerError, "থাম্বনেইল সংরক্ষণ করা যায়নি")
			return
		}
		s.m.markThumb(path)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})

	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func serveThumbFile(w http.ResponseWriter, r *http.Request, tp string) {
	f, err := os.Open(tp)
	if err != nil {
		writeErr(w, http.StatusNotFound, "থাম্বনেইল পাওয়া যায়নি")
		return
	}
	defer func() { _ = f.Close() }()
	var head [512]byte
	n, _ := f.Read(head[:])
	ct := http.DetectContentType(head[:n])
	if n > 0 {
		_, _ = f.Seek(0, io.SeekStart)
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "private, max-age=604800, immutable")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	st, err := f.Stat()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "থাম্বনেইল পড়া যায়নি")
		return
	}
	http.ServeContent(w, r, "", st.ModTime(), f)
}

func dangerousInline(ext string) bool {
	switch ext {
	case "html", "htm", "xhtml", "svg", "xml", "mhtml", "mht", "js":
		return true
	}
	return false
}

func (s *Server) handleMedia(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	id := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/media/"), "/")
	path, rec, ok := s.m.findRecordByID(id)
	if !ok {
		writeErr(w, http.StatusNotFound, "ফাইল পাওয়া যায়নি")
		return
	}
	name := rec.Name
	if name == "" {
		name = filepath.Base(path)
	}
	ext := extOf(name)
	contentType := rec.MIME
	if contentType == "" {
		contentType = mimeForName(name)
	}
	download := r.URL.Query().Get("download") == "1" || r.URL.Query().Get("download") == "true"

	w.Header().Set("Content-Type", contentType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if dangerousInline(ext) {
		w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'")
	}
	if download {
		if cd := attachmentDisposition(name); cd != "" {
			w.Header().Set("Content-Disposition", cd)
		} else {
			w.Header().Set("Content-Disposition", "attachment")
		}
	} else {
		w.Header().Set("Content-Disposition", "inline")
	}

	src, err := s.m.ensureMediaCached(r.Context(), rec, path, id)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	servePathFile(w, r, src, name)
}

func attachmentDisposition(name string) string {
	// Simple RFC 5987 fallback that works in all browsers and WebViews.
	ascii := make([]byte, 0, len(name))
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c < 0x20 || c >= 0x7f || c == '"' || c == '\\' || c == ';' || c == '/' {
			c = '_'
		}
		ascii = append(ascii, c)
	}
	return fmt.Sprintf("attachment; filename=\"%s\"; filename*=UTF-8''%s", string(ascii), urlEscape(name))
}

func urlEscape(s string) string {
	const hexDigits = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
		} else {
			b.WriteByte('%')
			b.WriteByte(hexDigits[c>>4])
			b.WriteByte(hexDigits[c&15])
		}
	}
	return b.String()
}

func servePathFile(w http.ResponseWriter, r *http.Request, full, name string) {
	f, err := os.Open(full)
	if err != nil {
		writeErr(w, http.StatusNotFound, "ফাইলটি খোলা যায়নি")
		return
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil || st.IsDir() {
		writeErr(w, http.StatusNotFound, "ফাইলটি পাওয়া যায়নি")
		return
	}
	http.ServeContent(w, r, name, st.ModTime(), f)
}

func messagesOf(res tg.MessagesMessagesClass) []tg.MessageClass {
	switch v := res.(type) {
	case *tg.MessagesMessages:
		return v.Messages
	case *tg.MessagesMessagesSlice:
		return v.Messages
	case *tg.MessagesChannelMessages:
		return v.Messages
	}
	return nil
}

// downloadFromTelegram fetches a backed-up file from the Telegram vault and
// stores it at dst. Used when the local copy has been deleted.
func (m *Manager) downloadFromTelegram(parent context.Context, rec FileRecord, dst string) error {
	if rec.MsgID == 0 {
		return errors.New("এই ফাইলের Telegram মেসেজ আইডি নেই")
	}
	if !m.isAuthorized() {
		return errors.New("ফাইলটি এই ডিভাইসে নেই — Telegram থেকে আনতে আগে লগইন করুন")
	}
	ctx, client, cancel, err := m.apiContext(parent, 15*time.Minute)
	if err != nil {
		return err
	}
	defer cancel()
	api := client.API()

	m.mu.RLock()
	cfgChannel := m.cfg.VaultChannelID
	access := m.cfg.VaultAccessHash
	m.mu.RUnlock()

	var msgs []tg.MessageClass
	inputMsg := []tg.InputMessageClass{&tg.InputMessageID{ID: rec.MsgID}}
	if rec.ChatID != 0 {
		chID := rec.ChatID
		chAccess := access
		if chID != cfgChannel && cfgChannel != 0 {
			chID = cfgChannel
		}
		res, gerr := api.ChannelsGetMessages(ctx, &tg.ChannelsGetMessagesRequest{
			Channel: &tg.InputChannel{ChannelID: chID, AccessHash: chAccess},
			ID:      inputMsg,
		})
		if gerr != nil {
			return fmt.Errorf("Telegram থেকে ফাইলের তথ্য আনা যায়নি: %v", mapTGError(gerr))
		}
		msgs = messagesOf(res)
	} else {
		res, gerr := api.MessagesGetMessages(ctx, inputMsg)
		if gerr != nil {
			return fmt.Errorf("Telegram থেকে ফাইলের তথ্য আনা যায়নি: %v", mapTGError(gerr))
		}
		msgs = messagesOf(res)
	}

	var doc *tg.Document
	for _, mc := range msgs {
		msg, ok := mc.(*tg.Message)
		if !ok || msg == nil {
			continue
		}
		md, ok := msg.Media.(*tg.MessageMediaDocument)
		if !ok {
			continue
		}
		if d, ok := md.Document.(*tg.Document); ok && d != nil {
			doc = d
			break
		}
	}
	if doc == nil {
		return errors.New("Telegram-এ ফাইলটি খুঁজে পাওয়া যায়নি (মুছে ফেলা হতে পারে)")
	}

	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return fmt.Errorf("ক্যাশে ফোল্ডার তৈরি ব্যর্থ: %w", err)
	}
	tmp := dst + ".part"
	_ = os.Remove(tmp)
	loc := &tg.InputDocumentFileLocation{
		ID:            doc.ID,
		AccessHash:    doc.AccessHash,
		FileReference: doc.FileReference,
	}
	d := downloader.NewDownloader()
	if _, derr := d.Download(api, loc).ToPath(ctx, tmp); derr != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("Telegram থেকে ডাউনলোড ব্যর্থ: %v", mapTGError(derr))
	}
	if rerr := os.Rename(tmp, dst); rerr != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("ডাউনলোড করা ফাইল সংরক্ষণ ব্যর্থ: %w", rerr)
	}
	return nil
}
