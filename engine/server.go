package main

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"time"
)

// Server exposes the local HTTP API and the embedded web UI.
type Server struct {
	m     *Manager
	token string
}

func newServer(m *Manager, token string) http.Handler {
	s := &Server{m: m, token: token}
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleIndex)
	mux.HandleFunc("/api/health", s.handleHealth)
	mux.HandleFunc("/api/status", s.requireToken(s.handleStatus))
	mux.HandleFunc("/api/auth/start", s.requireToken(s.handleAuthStart))
	mux.HandleFunc("/api/auth/code", s.requireToken(s.handleAuthCode))
	mux.HandleFunc("/api/auth/password", s.requireToken(s.handleAuthPassword))
	mux.HandleFunc("/api/auth/resend", s.requireToken(s.handleAuthResend))
	mux.HandleFunc("/api/auth/logout", s.requireToken(s.handleLogout))
	mux.HandleFunc("/api/folders", s.requireToken(s.handleFolders))
	mux.HandleFunc("/api/fs", s.requireToken(s.handleFS))
	mux.HandleFunc("/api/fs/folder-options", s.requireToken(s.handleFSFolderOptions))
	mux.HandleFunc("/api/fs/thumb", s.requireToken(s.handleFSThumb))
	mux.HandleFunc("/api/fs/media", s.requireToken(s.handleFSMedia))
	mux.HandleFunc("/api/settings", s.requireToken(s.handleSettings))
	mux.HandleFunc("/api/backup/now", s.requireToken(s.handleBackupNow))
	mux.HandleFunc("/api/backup/pause", s.requireToken(s.handleBackupPause))
	mux.HandleFunc("/api/backup/start", s.requireToken(s.handleBackupStart))
	mux.HandleFunc("/api/netstate", s.requireToken(s.handleNetState))
	mux.HandleFunc("/api/logs", s.requireToken(s.handleLogs))
	mux.HandleFunc("/api/gallery", s.requireToken(s.handleGallery))
	mux.HandleFunc("/api/gallery/sync", s.requireToken(s.handleGallerySync))
	mux.HandleFunc("/api/thumb/", s.requireToken(s.handleThumb))
	mux.HandleFunc("/api/media/", s.requireToken(s.handleMedia))
	return mux
}

func (s *Server) requireToken(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.token != "" {
			tok := r.Header.Get("X-Token")
			if tok == "" {
				tok = r.URL.Query().Get("token")
			}
			if subtle.ConstantTimeCompare([]byte(tok), []byte(s.token)) != 1 {
				writeErr(w, http.StatusUnauthorized, "unauthorized")
				return
			}
		}
		next(w, r)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"ok": false, "error": msg})
}

func readJSON(r *http.Request, v any) error {
	if r.Body == nil {
		return errors.New("খালি অনুরোধ")
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return err
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return errors.New("খালি অনুরোধ")
	}
	if err := json.Unmarshal(body, v); err != nil {
		return errors.New("invalid JSON")
	}
	return nil
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" && r.URL.Path != "/index.html" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	page := strings.ReplaceAll(indexHTML, "{{VERSION}}", s.m.version)
	_, _ = io.WriteString(w, page)
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "app": "mtbackup", "version": s.m.version})
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	writeJSON(w, http.StatusOK, s.m.Status())
}

func (s *Server) handleAuthStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		Phone string `json:"phone"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	res, err := s.m.AuthStart(r.Context(), req.Phone)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleAuthResend(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	res, err := s.m.AuthResend(r.Context())
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleAuthCode(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		Code string `json:"code"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	res, err := s.m.AuthSubmitCode(r.Context(), req.Code)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleAuthPassword(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		Password string `json:"password"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	res, err := s.m.AuthSubmitPassword(r.Context(), req.Password)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if err := s.m.Logout(r.Context()); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func cleanFolders(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, raw := range in {
		f := strings.TrimSpace(raw)
		if f == "" {
			continue
		}
		f = filepath.Clean(f)
		if f == "." {
			continue
		}
		key := f
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, f)
		if len(out) >= 60 {
			break
		}
	}
	return out
}

func (s *Server) handleFolders(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		Folders []string `json:"folders"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	folders := cleanFolders(req.Folders)
	s.m.mu.Lock()
	s.m.cfg.Folders = folders
	// An explicit folder list re-enables any folder that was previously
	// skipped from the file manager's ⋮ menu (unless a skipped ancestor still
	// covers it).
	if len(folders) > 0 && len(s.m.cfg.SkipFolders) > 0 {
		var skip []string
		for _, raw := range s.m.cfg.SkipFolders {
			sk := filepath.Clean(raw)
			covered := false
			for _, f := range folders {
				if pathWithin(sk, f) {
					covered = true
					break
				}
			}
			if !covered {
				skip = append(skip, sk)
			}
		}
		s.m.cfg.SkipFolders = cleanFolders(skip)
	}
	auto := s.m.cfg.AutoBackup && !s.m.cfg.BackupPaused
	if !auto {
		s.m.nextScanAt = time.Time{}
	} else {
		s.m.nextScanAt = time.Now()
	}
	s.m.mu.Unlock()
	s.m.persistConfig()
	s.m.fsInvalidate()
	s.m.logf("📁 ফোল্ডার তালিকা আপডেট হয়েছে (%d টি)", len(folders))
	// Auto-backup is opt-in: editing folders never uploads anything unless the
	// user has switched automatic backup on (manual “এখনই ব্যাকআপ” still works).
	if auto && s.m.isAuthorized() && !s.m.isPaused() {
		s.m.triggerScan()
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": s.m.Status()})
}

type settingsReq struct {
	IntervalMinutes *int    `json:"interval_minutes"`
	AutoBackup      *bool   `json:"auto_backup"`
	IncludeHidden   *bool   `json:"include_hidden"`
	WifiOnly        *bool   `json:"wifi_only"`
	MaxFileMB       *int    `json:"max_file_mb"`
	VaultMode       *string `json:"vault_mode"`
	Manifest        *bool   `json:"manifest"`
	DeviceName      *string `json:"device_name"`
	APIID           *int    `json:"api_id"`
	APIHash         *string `json:"api_hash"`
	VaultTitle      *string `json:"vault_title"`
}

func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req settingsReq
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	s.m.mu.Lock()
	old := *s.m.cfg.clone()
	next := s.m.cfg.clone()

	if req.IntervalMinutes != nil {
		v := *req.IntervalMinutes
		if v < 1 || v > 1440 {
			s.m.mu.Unlock()
			writeErr(w, http.StatusBadRequest, "ব্যাকআপ ইন্টারভাল ১ থেকে ১৪৪০ মিনিটের মধ্যে হতে হবে")
			return
		}
		next.IntervalMinutes = v
	}
	if req.MaxFileMB != nil {
		v := *req.MaxFileMB
		if v < 1 || v > 4000 {
			s.m.mu.Unlock()
			writeErr(w, http.StatusBadRequest, "সর্বোচ্চ ফাইল সাইজ ১ থেকে ৪০০০ MB-এর মধ্যে হতে হবে")
			return
		}
		next.MaxFileMB = v
	}
	if req.AutoBackup != nil {
		next.AutoBackup = *req.AutoBackup
		next.AutoBackupChosen = true
	}
	if req.IncludeHidden != nil {
		next.IncludeHidden = *req.IncludeHidden
	}
	if req.WifiOnly != nil {
		next.WifiOnly = *req.WifiOnly
	}
	if req.Manifest != nil {
		next.Manifest = *req.Manifest
	}
	if req.DeviceName != nil {
		name := cleanDeviceName(*req.DeviceName)
		if name == "" {
			s.m.mu.Unlock()
			writeErr(w, http.StatusBadRequest, "ডিভাইসের নাম খালি রাখা যাবে না")
			return
		}
		next.DeviceName = name
	}
	if req.VaultTitle != nil {
		title := strings.TrimSpace(*req.VaultTitle)
		if title == "" {
			s.m.mu.Unlock()
			writeErr(w, http.StatusBadRequest, "ভল্টের নাম খালি রাখা যাবে না")
			return
		}
		next.VaultTitle = title
	}
	credsChanged := false
	if req.APIID != nil {
		if *req.APIID < 1 {
			s.m.mu.Unlock()
			writeErr(w, http.StatusBadRequest, "API ID সঠিক নয়")
			return
		}
		if next.APIID != *req.APIID {
			credsChanged = true
		}
		next.APIID = *req.APIID
	}
	if req.APIHash != nil {
		hash := strings.TrimSpace(*req.APIHash)
		if hash != "" {
			if len(hash) < 8 {
				s.m.mu.Unlock()
				writeErr(w, http.StatusBadRequest, "API Hash সঠিক নয়")
				return
			}
			if next.APIHash != hash {
				credsChanged = true
			}
			next.APIHash = hash
		}
	}
	vaultModeChanged := false
	if req.VaultMode != nil {
		mode := strings.TrimSpace(*req.VaultMode)
		if mode != VaultModeChannel && mode != VaultModeSaved {
			s.m.mu.Unlock()
			writeErr(w, http.StatusBadRequest, "ভল্ট মোড সঠিক নয়")
			return
		}
		if next.VaultMode != mode {
			vaultModeChanged = true
		}
		next.VaultMode = mode
		if mode == VaultModeSaved {
			next.UseSaved = true
		} else {
			next.UseSaved = false
		}
	}
	next.normalize()
	s.m.cfg = next
	autoOn := !old.AutoBackup && next.AutoBackup
	intervalChanged := old.IntervalMinutes != next.IntervalMinutes
	vaultDestChanged := vaultModeChanged || (old.VaultTitle != next.VaultTitle && next.VaultMode == VaultModeChannel && next.VaultChannelID == 0)
	if vaultDestChanged {
		s.m.lastVaultAttempt = time.Time{}
		// Vault destination changed: drop the old vault index so the gallery
		// is re-synced from the newly selected destination.
		for k, rec := range s.m.st.Files {
			if rec != nil && rec.Remote {
				delete(s.m.st.Files, k)
			}
		}
		s.m.st.VaultKey = ""
		s.m.st.VaultTopID = 0
		s.m.st.VaultSyncedAt = time.Time{}
	}
	// Renaming the device profile moves this device's local records to the new
	// profile so the gallery device filter stays consistent.
	stateChanged := false
	if old.DeviceName != next.DeviceName {
		for _, rec := range s.m.st.Files {
			if rec != nil && !rec.Remote {
				rec.Device = next.DeviceName
				stateChanged = true
			}
		}
	}
	if next.BackupPaused {
		s.m.nextScanAt = time.Time{}
	} else if next.AutoBackup && (autoOn || intervalChanged) {
		if intervalChanged {
			s.m.nextScanAt = time.Now().Add(time.Duration(next.IntervalMinutes) * time.Minute)
		} else {
			s.m.nextScanAt = time.Now()
		}
	}
	if !next.AutoBackup {
		s.m.nextScanAt = time.Time{}
	}
	s.m.mu.Unlock()

	s.m.persistConfig()
	if stateChanged {
		s.m.persistState()
	}
	s.m.fsInvalidate()
	s.m.notifySettingsChanged()
	// Only an explicit auto-backup opt-in (or changes while auto-backup is on)
	// may start an upload; with auto-backup off nothing runs until the user
	// presses “এখনই ব্যাকআপ” or enables automatic backup.
	if s.m.isAuthorized() && !next.BackupPaused && next.AutoBackup && (autoOn || vaultDestChanged || intervalChanged) {
		s.m.triggerScan()
	}

	msg := "সেটিংস সংরক্ষিত হয়েছে"
	if credsChanged {
		msg += " • নতুন API ID/Hash পরবর্তী লগইনে কার্যকর হবে"
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": msg, "status": s.m.Status()})
}

func (s *Server) handleBackupNow(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !s.m.isAuthorized() {
		writeErr(w, http.StatusBadRequest, "আগে Telegram-এ লগইন করুন")
		return
	}
	if s.m.isPaused() {
		if err := s.m.StartBackup(); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": "ব্যাকআপ চালু হয়ে শুরু হচ্ছে…", "status": s.m.Status()})
		return
	}
	s.m.mu.Lock()
	s.m.lastError = ""
	s.m.mu.Unlock()
	s.m.triggerScan()
	s.m.logf("▶️ ব্যবহারকারী ম্যানুয়াল ব্যাকআপ চালু করেছেন")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": "ব্যাকআপ শুরু হচ্ছে…"})
}

func (s *Server) handleBackupPause(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if err := s.m.PauseBackup(); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": "ব্যাকআপ থামানো হয়েছে", "status": s.m.Status()})
}

func (s *Server) handleBackupStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if err := s.m.StartBackup(); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": "ব্যাকআপ চালু হয়েছে", "status": s.m.Status()})
}

func (s *Server) handleGallerySync(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !s.m.isAuthorized() {
		writeErr(w, http.StatusBadRequest, "আগে Telegram-এ লগইন করুন")
		return
	}
	if err := s.m.SyncVault(r.Context()); err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": "Telegram ভল্ট থেকে সর্বশেষ তালিকা আনা হয়েছে", "status": s.m.Status()})
}

func (s *Server) handleNetState(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		Wifi bool `json:"wifi"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	s.m.mu.Lock()
	s.m.wifi = req.Wifi
	s.m.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "logs": s.m.logs.Lines()})
}
