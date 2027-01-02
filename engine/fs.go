package main

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// errFSPathOutside is returned when a file manager request tries to leave the
// shared storage root (path traversal or a symlink pointing outside).
var errFSPathOutside = errors.New("ফোল্ডারটি অনুমোদিত স্টোরেজের বাইরে")

// fsRec is a compact snapshot of a backed up local file record.
type fsRec struct {
	size       int64
	mtime      int64
	msgID      int
	thumb      bool
	kind       string
	mime       string
	uploadedAt time.Time
}

// fsDirStat holds recursive counters for one directory.
type fsDirStat struct {
	TotalFiles  int   `json:"total_files"`
	TotalBytes  int64 `json:"total_bytes"`
	BackedFiles int   `json:"backed_files"`
	BackedBytes int64 `json:"backed_bytes"`
	Subfolders  int   `json:"subfolders"`
}

func (s fsDirStat) percent() int {
	if s.TotalFiles <= 0 {
		return 0
	}
	p := s.BackedFiles * 100 / s.TotalFiles
	if p > 100 {
		p = 100
	}
	if p < 0 {
		p = 0
	}
	return p
}

type fsCacheEntry struct {
	stat fsDirStat
	at   time.Time
}

// fsFolderEntry is one folder tile in the file manager.
type fsFolderEntry struct {
	Name          string `json:"name"`
	Path          string `json:"path"`
	Rel           string `json:"rel"`
	TotalFiles    int    `json:"total_files"`
	TotalBytes    int64  `json:"total_bytes"`
	BackedFiles   int    `json:"backed_files"`
	BackedBytes   int64  `json:"backed_bytes"`
	Percent       int    `json:"percent"`
	BackupEnabled bool   `json:"backup_enabled"`
	DeleteAfter   bool   `json:"delete_after"`
	Subfolders    int    `json:"subfolders"`
}

// fsFileEntry is one file entry in the file manager.
type fsFileEntry struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Path       string     `json:"path"`
	Rel        string     `json:"rel"`
	Ext        string     `json:"ext"`
	Kind       string     `json:"kind"`
	MIME       string     `json:"mime"`
	Size       int64      `json:"size"`
	MTime      int64      `json:"mtime"`
	BackedUp   bool       `json:"backed_up"`
	MsgID      int        `json:"msg_id,omitempty"`
	TooLarge   bool       `json:"too_large,omitempty"`
	HasThumb   bool       `json:"has_thumb"`
	ThumbURL   string     `json:"thumb_url"`
	MediaURL   string     `json:"media_url"`
	UploadedAt *time.Time `json:"uploaded_at,omitempty"`
}

// fsListing is the /api/fs response.
type fsListing struct {
	OK            bool            `json:"ok"`
	Root          string          `json:"root"`
	Path          string          `json:"path"`
	Rel           string          `json:"rel"`
	Name          string          `json:"name"`
	Parent        string          `json:"parent"`
	IsRoot        bool            `json:"is_root"`
	BackupEnabled bool            `json:"backup_enabled"`
	DeleteAfter   bool            `json:"delete_after"`
	TotalFiles    int             `json:"total_files"`
	TotalBytes    int64           `json:"total_bytes"`
	BackedFiles   int             `json:"backed_files"`
	BackedBytes   int64           `json:"backed_bytes"`
	Percent       int             `json:"percent"`
	Folders       []fsFolderEntry `json:"folders"`
	Files         []fsFileEntry   `json:"files"`
	Truncated     bool            `json:"truncated"`
	Android       bool            `json:"android"`
}

const (
	fsStatCacheTTL   = 30 * time.Second
	fsMaxListFolders = 400
	fsMaxListFiles   = 1000
)

// storageRoot returns the directory the built-in file manager browses.
func (m *Manager) storageRoot() string {
	if m.fsRoot != "" {
		return filepath.Clean(m.fsRoot)
	}
	if m.android {
		for _, p := range []string{"/storage/emulated/0", "/sdcard"} {
			if dirExists(p) {
				return p
			}
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Clean(home)
	}
	return string(filepath.Separator)
}

// fsInvalidate clears cached directory counters; called after scans, uploads
// and settings changes.
func (m *Manager) fsInvalidate() {
	m.fsCacheMu.Lock()
	m.fsCache = nil
	m.fsCacheMu.Unlock()
}

// fsResolve maps a user supplied path (absolute or relative to the storage
// root) to a clean absolute path inside the storage root.
func (m *Manager) fsResolve(raw string) (string, error) {
	root := m.storageRoot()
	raw = strings.TrimSpace(raw)
	var p string
	switch {
	case raw == "":
		p = root
	case filepath.IsAbs(raw):
		p = filepath.Clean(raw)
	default:
		p = filepath.Clean(filepath.Join(root, filepath.FromSlash(raw)))
	}
	if !pathWithin(root, p) {
		return "", errFSPathOutside
	}
	realRoot := root
	if rr, err := filepath.EvalSymlinks(root); err == nil {
		realRoot = filepath.Clean(rr)
	}
	if real, err := filepath.EvalSymlinks(p); err == nil {
		if !pathWithin(realRoot, filepath.Clean(real)) {
			return "", errFSPathOutside
		}
		return p, nil
	}
	// Path does not exist (or a component is unavailable): verify the nearest
	// existing parent so symlinked directories cannot escape the root.
	parent := filepath.Dir(p)
	for i := 0; i < 64; i++ {
		if real, err := filepath.EvalSymlinks(parent); err == nil {
			if !pathWithin(realRoot, filepath.Clean(real)) {
				return "", errFSPathOutside
			}
			break
		}
		next := filepath.Dir(parent)
		if next == parent {
			break
		}
		parent = next
	}
	return p, nil
}

func (m *Manager) fsRel(p string) string {
	rel, err := filepath.Rel(m.storageRoot(), p)
	if err != nil || rel == "." {
		return ""
	}
	return filepath.ToSlash(rel)
}

// fsRecordsSnapshot copies the local backed up records so file manager counters
// can be computed without holding the manager lock during disk I/O.
func (m *Manager) fsRecordsSnapshot() map[string]fsRec {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make(map[string]fsRec, len(m.st.Files))
	for p, rec := range m.st.Files {
		if rec == nil || rec.Remote || rec.MsgID == 0 {
			continue
		}
		out[p] = fsRec{
			size:       rec.Size,
			mtime:      rec.MTime,
			msgID:      rec.MsgID,
			thumb:      rec.Thumb,
			kind:       rec.Kind,
			mime:       rec.MIME,
			uploadedAt: rec.UploadedAt,
		}
	}
	return out
}

// countCfg returns a config used for directory counting/listing. SkipFolders
// (folders the user disabled for backup) must still be visible and counted, so
// they are left out; hidden and excluded system folders stay skipped.
func countCfg(cfg *Config) *Config {
	return &Config{IncludeHidden: cfg.IncludeHidden, Exclude: cfg.Exclude}
}

func (m *Manager) walkDirStat(cfg *Config, records map[string]fsRec, root, dir string, out map[string]fsDirStat, depth int) fsDirStat {
	var st fsDirStat
	if depth > 64 {
		return st
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return st
	}
	cc := countCfg(cfg)
	for _, d := range entries {
		name := d.Name()
		child := filepath.Join(dir, name)
		if d.IsDir() {
			if shouldSkipDir(cc, root, child) {
				continue
			}
			st.Subfolders++
			sub := m.walkDirStat(cfg, records, root, child, out, depth+1)
			st.TotalFiles += sub.TotalFiles
			st.TotalBytes += sub.TotalBytes
			st.BackedFiles += sub.BackedFiles
			st.BackedBytes += sub.BackedBytes
			continue
		}
		if shouldSkipFile(cc, d) {
			continue
		}
		fi, err := d.Info()
		if err != nil || !fi.Mode().IsRegular() {
			continue
		}
		size := fi.Size()
		st.TotalFiles++
		st.TotalBytes += size
		if r, ok := records[child]; ok && r.size == size && r.mtime == fi.ModTime().Unix() {
			st.BackedFiles++
			st.BackedBytes += size
		}
	}
	out[dir] = st
	return st
}

// fsDirStatFor returns recursive counters for dir, using a short lived cache so
// browsing folders on Android's FUSE storage stays fast.
func (m *Manager) fsDirStatFor(cfg *Config, records map[string]fsRec, root, dir string) fsDirStat {
	now := time.Now()
	m.fsCacheMu.Lock()
	if c, ok := m.fsCache[dir]; ok && now.Sub(c.at) < fsStatCacheTTL {
		stat := c.stat
		m.fsCacheMu.Unlock()
		return stat
	}
	m.fsCacheMu.Unlock()

	fresh := map[string]fsDirStat{}
	stat := m.walkDirStat(cfg, records, root, dir, fresh, 0)

	m.fsCacheMu.Lock()
	if m.fsCache == nil {
		m.fsCache = map[string]fsCacheEntry{}
	}
	for p, s := range fresh {
		m.fsCache[p] = fsCacheEntry{stat: s, at: now}
	}
	m.fsCacheMu.Unlock()
	return stat
}

// buildFSListing builds the file manager listing for one directory.
func (m *Manager) buildFSListing(cfg *Config, dir, query, sortBy, order string) *fsListing {
	root := m.storageRoot()
	records := m.fsRecordsSnapshot()
	cc := countCfg(cfg)
	stat := m.fsDirStatFor(cfg, records, root, dir)

	res := &fsListing{
		OK:            true,
		Root:          root,
		Path:          dir,
		Rel:           m.fsRel(dir),
		Name:          filepath.Base(dir),
		IsRoot:        filepath.Clean(dir) == filepath.Clean(root),
		BackupEnabled: cfg.folderBackupEnabled(dir),
		DeleteAfter:   cfg.folderDeleteAfter(dir),
		TotalFiles:    stat.TotalFiles,
		TotalBytes:    stat.TotalBytes,
		BackedFiles:   stat.BackedFiles,
		BackedBytes:   stat.BackedBytes,
		Percent:       stat.percent(),
		Folders:       []fsFolderEntry{},
		Files:         []fsFileEntry{},
		Android:       m.android,
	}
	if res.Rel == "" {
		res.Name = filepath.Base(root)
	} else {
		parent := filepath.Dir(dir)
		if pathWithin(root, parent) {
			res.Parent = parent
		} else {
			res.Parent = root
		}
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		return res
	}
	q := strings.ToLower(strings.TrimSpace(query))
	desc := strings.EqualFold(order, "desc")
	maxMB := cfg.MaxFileMB

	var folders []fsFolderEntry
	var files []fsFileEntry
	for _, d := range entries {
		name := d.Name()
		child := filepath.Join(dir, name)
		if d.IsDir() {
			if shouldSkipDir(cc, root, child) {
				continue
			}
			if q != "" && !strings.Contains(strings.ToLower(name), q) {
				continue
			}
			fst := m.fsDirStatFor(cfg, records, root, child)
			folders = append(folders, fsFolderEntry{
				Name:          name,
				Path:          child,
				Rel:           m.fsRel(child),
				TotalFiles:    fst.TotalFiles,
				TotalBytes:    fst.TotalBytes,
				BackedFiles:   fst.BackedFiles,
				BackedBytes:   fst.BackedBytes,
				Percent:       fst.percent(),
				BackupEnabled: cfg.folderBackupEnabled(child),
				DeleteAfter:   cfg.folderDeleteAfter(child),
				Subfolders:    fst.Subfolders,
			})
			continue
		}
		if shouldSkipFile(cc, d) {
			continue
		}
		fi, err := d.Info()
		if err != nil || !fi.Mode().IsRegular() {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(name), q) {
			continue
		}
		size := fi.Size()
		mtime := fi.ModTime().Unix()
		kind := classifyKind(name)
		id := recordID(child)
		entry := fsFileEntry{
			ID:       id,
			Name:     name,
			Path:     child,
			Rel:      m.fsRel(child),
			Ext:      extOf(name),
			Kind:     kind,
			MIME:     mimeForName(name),
			Size:     size,
			MTime:    mtime,
			HasThumb: fileExists(m.thumbPath(id)),
			ThumbURL: "/api/fs/thumb?path=" + url.QueryEscape(child),
			MediaURL: "/api/fs/media?path=" + url.QueryEscape(child),
		}
		if maxMB > 0 && size > int64(maxMB)*1024*1024 {
			entry.TooLarge = true
		}
		if r, ok := records[child]; ok {
			if r.size == size && r.mtime == mtime {
				entry.BackedUp = true
				entry.MsgID = r.msgID
				if !r.uploadedAt.IsZero() {
					t := r.uploadedAt
					entry.UploadedAt = &t
				}
			} else {
				// Keep the old message id around so the UI can show that an
				// older version exists, while BackedUp stays false.
				entry.MsgID = 0
			}
		}
		files = append(files, entry)
	}

	lessStr := func(a, b string) bool {
		if desc {
			return strings.ToLower(a) > strings.ToLower(b)
		}
		return strings.ToLower(a) < strings.ToLower(b)
	}
	sort.SliceStable(folders, func(i, j int) bool { return lessStr(folders[i].Name, folders[j].Name) })
	switch strings.ToLower(strings.TrimSpace(sortBy)) {
	case "size":
		sort.SliceStable(files, func(i, j int) bool {
			if files[i].Size == files[j].Size {
				return lessStr(files[i].Name, files[j].Name)
			}
			if desc {
				return files[i].Size > files[j].Size
			}
			return files[i].Size < files[j].Size
		})
	case "date":
		sort.SliceStable(files, func(i, j int) bool {
			if files[i].MTime == files[j].MTime {
				return lessStr(files[i].Name, files[j].Name)
			}
			if desc {
				return files[i].MTime > files[j].MTime
			}
			return files[i].MTime < files[j].MTime
		})
	case "kind":
		sort.SliceStable(files, func(i, j int) bool {
			if files[i].Kind == files[j].Kind {
				return lessStr(files[i].Name, files[j].Name)
			}
			if desc {
				return files[i].Kind > files[j].Kind
			}
			return files[i].Kind < files[j].Kind
		})
	default:
		sort.SliceStable(files, func(i, j int) bool { return lessStr(files[i].Name, files[j].Name) })
	}
	if len(folders) > fsMaxListFolders {
		folders = folders[:fsMaxListFolders]
		res.Truncated = true
	}
	if len(files) > fsMaxListFiles {
		files = files[:fsMaxListFiles]
		res.Truncated = true
	}
	res.Folders = append(res.Folders, folders...)
	res.Files = append(res.Files, files...)
	return res
}

// handleFS serves GET /api/fs?path=...&q=...&sort=...&order=...
func (s *Server) handleFS(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	q := r.URL.Query()
	p, err := s.m.fsResolve(q.Get("path"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	info, err := os.Stat(p)
	if err != nil || !info.IsDir() {
		writeErr(w, http.StatusNotFound, "ফোল্ডারটি পাওয়া যায়নি")
		return
	}
	cfg := s.m.cfgSnapshot()
	listing := s.m.buildFSListing(cfg, p, q.Get("q"), q.Get("sort"), q.Get("order"))
	writeJSON(w, http.StatusOK, listing)
}

// handleFSFolderOptions toggles the per-folder backup and delete-after-backup
// options from the file manager's ⋮ menu.
func (s *Server) handleFSFolderOptions(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		Path          string `json:"path"`
		BackupEnabled *bool  `json:"backup_enabled"`
		DeleteAfter   *bool  `json:"delete_after"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if strings.TrimSpace(req.Path) == "" || (req.BackupEnabled == nil && req.DeleteAfter == nil) {
		writeErr(w, http.StatusBadRequest, "ফোল্ডার ও কোনো পরিবর্তন নির্বাচন করুন")
		return
	}
	p, err := s.m.fsResolve(req.Path)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	info, err := os.Stat(p)
	if err != nil || !info.IsDir() {
		writeErr(w, http.StatusNotFound, "ফোল্ডারটি পাওয়া যায়নি")
		return
	}

	var msgs []string
	s.m.mu.Lock()
	if req.BackupEnabled != nil {
		s.m.cfg.setFolderBackup(p, *req.BackupEnabled)
		if *req.BackupEnabled {
			msgs = append(msgs, "✅ এই ফোল্ডার ব্যাকআপে চালু হয়েছে")
		} else {
			msgs = append(msgs, "⏸ এই ফোল্ডার ব্যাকআপ থেকে বন্ধ করা হয়েছে")
		}
	}
	if req.DeleteAfter != nil {
		s.m.cfg.setFolderDeleteAfter(p, *req.DeleteAfter)
		if *req.DeleteAfter {
			msgs = append(msgs, "🗑️ ব্যাকআপের পর ফাইল মুছে ফেলা চালু হয়েছে")
		} else {
			msgs = append(msgs, "📌 ব্যাকআপের পর ফাইল রাখা হবে")
		}
	}
	changedBackup := req.BackupEnabled != nil && *req.BackupEnabled
	if s.m.cfg.BackupPaused || !s.m.cfg.AutoBackup {
		s.m.nextScanAt = time.Time{}
	} else if changedBackup {
		s.m.nextScanAt = time.Now()
	}
	enabledNow := s.m.cfg.folderBackupEnabled(p)
	deleteNow := s.m.cfg.folderDeleteAfter(p)
	s.m.mu.Unlock()

	s.m.persistConfig()
	s.m.fsInvalidate()
	s.m.notifySettingsChanged()
	rel := s.m.fsRel(p)
	s.m.logf("📁 ফোল্ডার অপশন আপডেট (%s): %s", rel, strings.Join(msgs, " • "))
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"message":        strings.Join(msgs, " • "),
		"backup_enabled": enabledNow,
		"delete_after":   deleteNow,
		"status":         s.m.Status(),
	})
}

// handleFSThumb serves cached thumbnails for arbitrary files inside the
// storage root (even before they have been backed up), and accepts browser
// rendered thumbnails (video frame / PDF page) via POST.
func (s *Server) handleFSThumb(w http.ResponseWriter, r *http.Request) {
	rawPath := r.URL.Query().Get("path")
	if strings.TrimSpace(rawPath) == "" {
		writeErr(w, http.StatusBadRequest, "ফাইলের পথ দিন")
		return
	}
	p, err := s.m.fsResolve(rawPath)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	info, err := os.Lstat(p)
	if err != nil || !info.Mode().IsRegular() {
		writeErr(w, http.StatusNotFound, "ফাইল পাওয়া যায়নি")
		return
	}
	id := recordID(p)
	tp := s.m.thumbPath(id)

	switch r.Method {
	case http.MethodGet:
		if fileExists(tp) {
			serveThumbFile(w, r, tp)
			return
		}
		if classifyKind(p) != KindImage {
			writeErr(w, http.StatusNotFound, "থাম্বনেইল নেই")
			return
		}
		v, _ := s.m.mediaLocks.LoadOrStore("thumb:"+id, &sync.Mutex{})
		mu := v.(*sync.Mutex)
		mu.Lock()
		defer mu.Unlock()
		if !fileExists(tp) {
			if _, _, err := makeImageThumb(p, tp); err != nil {
				writeErr(w, http.StatusInternalServerError, "থাম্বনেইল তৈরি করা যায়নি")
				return
			}
			s.m.markThumb(p)
		}
		serveThumbFile(w, r, tp)

	case http.MethodPost:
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
		if err := atomicWrite(tp, data, 0o600); err != nil {
			writeErr(w, http.StatusInternalServerError, "থাম্বনেইল সংরক্ষণ করা যায়নি")
			return
		}
		s.m.markThumb(p)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})

	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// handleFSMedia streams a local file inside the storage root to the UI
// (viewer preview, download and video thumbnail extraction).
func (s *Server) handleFSMedia(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	rawPath := r.URL.Query().Get("path")
	if strings.TrimSpace(rawPath) == "" {
		writeErr(w, http.StatusBadRequest, "ফাইলের পথ দিন")
		return
	}
	p, err := s.m.fsResolve(rawPath)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	info, err := os.Lstat(p)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		writeErr(w, http.StatusNotFound, "ফাইলটি পাওয়া যায়নি")
		return
	}
	name := filepath.Base(p)
	ext := extOf(name)
	download := r.URL.Query().Get("download") == "1" || r.URL.Query().Get("download") == "true"
	w.Header().Set("Content-Type", mimeForName(name))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if dangerousInline(ext) {
		w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'")
	}
	if download {
		w.Header().Set("Content-Disposition", attachmentDisposition(name))
	} else {
		w.Header().Set("Content-Disposition", "inline")
	}
	servePathFile(w, r, p, name)
}
