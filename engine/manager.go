package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gotd/td/session"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
)

var errRestart = errors.New("engine restart requested")

// UserInfo is the JSON friendly view of the logged in Telegram user.
type UserInfo struct {
	ID        int64  `json:"id"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name,omitempty"`
	Username  string `json:"username,omitempty"`
	Phone     string `json:"phone,omitempty"`
}

func (u *UserInfo) displayName() string {
	if u == nil {
		return ""
	}
	name := strings.TrimSpace(u.FirstName + " " + u.LastName)
	if name == "" && u.Username != "" {
		name = "@" + u.Username
	}
	if name == "" {
		name = "Telegram User"
	}
	return name
}

func userInfoFromTG(u *tg.User) *UserInfo {
	if u == nil {
		return nil
	}
	return &UserInfo{
		ID:        u.ID,
		FirstName: u.FirstName,
		LastName:  u.LastName,
		Username:  u.Username,
		Phone:     u.Phone,
	}
}

// Status is the snapshot served to the web UI and Android app.
type Status struct {
	OK                 bool       `json:"ok"`
	Version            string     `json:"version"`
	Android            bool       `json:"android"`
	Phase              string     `json:"phase"`
	Authorized         bool       `json:"authorized"`
	User               *UserInfo  `json:"user,omitempty"`
	NeedPassword       bool       `json:"need_password"`
	AuthStep           string     `json:"auth_step,omitempty"`
	Phone              string     `json:"phone,omitempty"`
	CodeHint           string     `json:"code_hint,omitempty"`
	VaultMode          string     `json:"vault_mode"`
	VaultTitle         string     `json:"vault_title"`
	VaultLink          string     `json:"vault_link,omitempty"`
	VaultNote          string     `json:"vault_note,omitempty"`
	DeviceName         string     `json:"device_name"`
	Folders            []string   `json:"folders"`
	IntervalMinutes    int        `json:"interval_minutes"`
	AutoBackup         bool       `json:"auto_backup"`
	AutoBackupChosen   bool       `json:"auto_backup_chosen"`
	IncludeHidden      bool       `json:"include_hidden"`
	WifiOnly           bool       `json:"wifi_only"`
	MaxFileMB          int        `json:"max_file_mb"`
	Manifest           bool       `json:"manifest"`
	APIID              int        `json:"api_id"`
	APIHashSet         bool       `json:"api_hash_set"`
	BackedUpFiles      int        `json:"backed_up_files"`
	BackedUpBytes      int64      `json:"backed_up_bytes"`
	PendingFiles       int        `json:"pending_files"`
	PendingBytes       int64      `json:"pending_bytes"`
	CycleUploaded      int        `json:"cycle_uploaded"`
	CycleUploadedBytes int64      `json:"cycle_uploaded_bytes"`
	CycleFailed        int        `json:"cycle_failed"`
	CurrentFile        string     `json:"current_file,omitempty"`
	CurrentUploaded    int64      `json:"current_uploaded"`
	CurrentTotal       int64      `json:"current_total"`
	LastScan           *time.Time `json:"last_scan,omitempty"`
	LastBackup         *time.Time `json:"last_backup,omitempty"`
	NextScan           *time.Time `json:"next_scan,omitempty"`
	BackupPaused       bool               `json:"backup_paused"`
	FolderStats        map[string]FolderStat `json:"folder_stats,omitempty"`
	VaultSyncedAt      *time.Time         `json:"vault_synced_at,omitempty"`
	LastError          string     `json:"last_error,omitempty"`
	Logs               []string   `json:"logs"`
	StartedAt          time.Time  `json:"started_at"`
	Wifi               bool       `json:"wifi"`
}

// FolderStat is the backed up file count and size for one configured folder.
type FolderStat struct {
	Count int   `json:"count"`
	Bytes int64 `json:"bytes"`
}

// Manager owns configuration, Telegram client and the automatic backup engine.
type Manager struct {
	version   string
	dataDir   string
	android   bool
	token     string
	startedAt time.Time
	logs      *LogBuf

	mu     sync.RWMutex
	cfg    *Config
	st     *State
	client *telegram.Client
	runCtx context.Context
	readyCh chan struct{}
	restartCh chan struct{}
	backupCtx context.Context
	cycleCancel context.CancelFunc

	authorized    bool
	user          *UserInfo
	phoneCodeHash string
	authPhone     string
	authStep      string
	codeHint      string
	needPassword  bool
	lastError     string

	phase              string
	currentFile        string
	currentUploaded    int64
	currentTotal       int64
	pendingFiles       int
	pendingBytes       int64
	cycleUploaded      int
	cycleUploadedBytes int64
	cycleFailed        int
	nextScanAt         time.Time
	wifi               bool
	vaultNote          string

	backupStarted    bool
	lastVaultAttempt time.Time

	// Gallery helpers: short-lived cache of local file existence checks and
	// throttling for state persistence after thumbnail generation.
	statMu           sync.Mutex
	statCache        map[string]localCheck
	lastThumbPersist time.Time
	enrichOnce       sync.Once
	bgWG             sync.WaitGroup
	mediaLocks       sync.Map
	syncMu           sync.Mutex
	lastSyncErrLog   time.Time

	scanTriggerCh chan struct{}
	scanResetCh   chan struct{}

	// File manager helpers (fs.go): cached directory counts and an optional
	// storage root override used by tests.
	fsRoot    string
	fsCacheMu sync.Mutex
	fsCache   map[string]fsCacheEntry
}

func newManager(version, dataDir string, android bool, token, deviceName string) (*Manager, error) {
	cfg, err := loadConfig(dataDir, android, deviceName)
	if err != nil {
		return nil, err
	}
	st, err := loadState(dataDir)
	if err != nil {
		return nil, err
	}
	m := &Manager{
		version:       version,
		dataDir:       dataDir,
		android:       android,
		token:         token,
		startedAt:     time.Now(),
		logs:          newLogBuf(logCapacity),
		cfg:           cfg,
		st:            st,
		phase:         "connecting",
		wifi:          true,
		scanTriggerCh: make(chan struct{}, 1),
		scanResetCh:   make(chan struct{}, 1),
	}
	return m, nil
}

func (m *Manager) logf(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	m.logs.Add("%s", msg)
	log.Printf("[mtbackup] %s", msg)
}

// persistConfig saves the current config without holding the lock during I/O.
func (m *Manager) persistConfig() {
	m.mu.RLock()
	cp := m.cfg.clone()
	m.mu.RUnlock()
	if err := saveConfig(m.dataDir, cp); err != nil {
		m.logf("⚠️ config সংরক্ষণ ব্যর্থ: %v", err)
	}
}

// persistState saves the current state JSON snapshot.
func (m *Manager) persistState() {
	m.mu.RLock()
	data, err := json.MarshalIndent(m.st, "", "  ")
	m.mu.RUnlock()
	if err != nil {
		m.logf("⚠️ state encode ব্যর্থ: %v", err)
		return
	}
	if err := atomicWrite(statePath(m.dataDir), data, 0o600); err != nil {
		m.logf("⚠️ state সংরক্ষণ ব্যর্থ: %v", err)
	}
}

func (m *Manager) sessionPath() string { return filepath.Join(m.dataDir, "session.dat") }

// Run keeps the MTProto connection alive, reconnecting automatically.
func (m *Manager) Run(ctx context.Context) error {
	first := true
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		ready := make(chan struct{})
		restart := make(chan struct{})
		runCtx, cancelRun := context.WithCancel(ctx)

		m.mu.RLock()
		apiID, apiHash := m.cfg.APIID, m.cfg.APIHash
		m.mu.RUnlock()

		client := telegram.NewClient(apiID, apiHash, telegram.Options{
			SessionStorage: &session.FileStorage{Path: m.sessionPath()},
			Device:         telegram.DeviceTDesktopWindows(),
			Resolver:       telegram.TDesktopResolver(),
			NoUpdates:      true,
		})

		m.mu.Lock()
		m.client = client
		m.runCtx = runCtx
		m.readyCh = ready
		m.restartCh = restart
		m.backupStarted = false
		m.phase = "connecting"
		m.mu.Unlock()

		err := client.Run(runCtx, func(cctx context.Context) error {
			close(ready)
			m.mu.Lock()
			m.runCtx = cctx
			m.mu.Unlock()
			if first {
				m.logf("MTProto সংযোগ স্থাপিত (Telegram DC)")
				first = false
			}
			go m.detectAuth(cctx, client)
			select {
			case <-cctx.Done():
				return cctx.Err()
			case <-restart:
				return errRestart
			}
		})
		cancelRun()

		m.mu.Lock()
		m.authorized = false
		m.user = nil
		m.backupStarted = false
		m.client = nil
		m.runCtx = nil
		m.readyCh = nil
		m.restartCh = nil
		m.phase = "connecting"
		m.currentFile = ""
		m.currentUploaded = 0
		m.currentTotal = 0
		m.mu.Unlock()

		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, errRestart) {
			m.logf("ক্লায়েন্ট রিস্টার্ট হচ্ছে…")
			continue
		}
		m.logf("সংযোগ বিচ্ছিন্ন হয়েছে (%v) — ৩ সেকেন্ড পর পুনরায় চেষ্টা", err)
		select {
		case <-time.After(3 * time.Second):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// apiContext waits for the client connection and returns a timeout context.
func (m *Manager) apiContext(parent context.Context, timeout time.Duration) (context.Context, *telegram.Client, context.CancelFunc, error) {
	if parent == nil {
		parent = context.Background()
	}
	m.mu.RLock()
	ready := m.readyCh
	m.mu.RUnlock()
	if ready == nil {
		return nil, nil, nil, errors.New("ইঞ্জিন এখনো প্রস্তুত নয় — একটু পরে আবার চেষ্টা করুন")
	}
	wait := 20 * time.Second
	wctx, wcancel := context.WithTimeout(parent, wait)
	defer wcancel()
	select {
	case <-ready:
	case <-wctx.Done():
		return nil, nil, nil, errors.New("Telegram-এর সাথে সংযোগ হচ্ছে… একটু পরে আবার চেষ্টা করুন")
	}
	m.mu.RLock()
	client := m.client
	runCtx := m.runCtx
	m.mu.RUnlock()
	if client == nil || runCtx == nil {
		return nil, nil, nil, errors.New("সংযোগ বিচ্ছিন্ন — আবার চেষ্টা করুন")
	}
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	ctx, cancel := context.WithTimeout(runCtx, timeout)
	go func() {
		select {
		case <-parent.Done():
			cancel()
		case <-ctx.Done():
		}
	}()
	return ctx, client, cancel, nil
}

// detectAuth checks an existing session on connect and keeps retrying until
// the session is authorized or the connection is torn down.
func (m *Manager) detectAuth(ctx context.Context, client *telegram.Client) {
	for {
		if ctx.Err() != nil {
			return
		}
		m.mu.RLock()
		already := m.authorized
		m.mu.RUnlock()
		if already {
			return
		}
		sctx, cancel := context.WithTimeout(ctx, 25*time.Second)
		st, err := client.Auth().Status(sctx)
		cancel()
		if ctx.Err() != nil {
			return
		}
		if err == nil && st.Authorized && st.User != nil {
			m.onAuthorized(ctx, client, st.User)
			return
		}
		m.mu.Lock()
		if !m.authorized {
			if m.authStep == "" {
				m.phase = "unauthorized"
			}
		}
		m.mu.Unlock()
		if err != nil {
			log.Printf("[mtbackup] auth status check failed: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(6 * time.Second):
		}
	}
}

// onAuthorized runs the post-login setup exactly once per login session.
func (m *Manager) onAuthorized(ctx context.Context, client *telegram.Client, u *tg.User) {
	m.mu.Lock()
	if m.authorized {
		m.mu.Unlock()
		return
	}
	m.authorized = true
	m.user = userInfoFromTG(u)
	m.authStep = ""
	m.codeHint = ""
	m.needPassword = false
	m.lastError = ""
	m.vaultNote = ""
	m.phase = "authorized"
	m.lastVaultAttempt = time.Time{}
	if m.authPhone != "" {
		m.cfg.Phone = m.authPhone
	}
	loopCtx := m.runCtx
	disp := m.user.displayName()
	m.mu.Unlock()
	if loopCtx == nil {
		loopCtx = ctx
	}

	m.persistConfig()
	m.logf("✅ লগইন সফল: %s", disp)

	vctx, vcancel := context.WithTimeout(ctx, 45*time.Second)
	err := m.ensureVault(vctx, client)
	vcancel()
	if err != nil {
		m.logf("⚠️ ভল্ট চ্যানেল তৈরি করা যায়নি: %v — Saved Messages ব্যবহার করা হবে", err)
	}
	m.persistConfig()
	m.mu.RLock()
	vaultTitle := m.cfg.VaultTitle
	useSaved := m.cfg.VaultMode == VaultModeSaved || m.cfg.UseSaved || m.cfg.VaultChannelID == 0
	m.mu.RUnlock()
	if useSaved {
		m.logf("ভল্ট: Saved Messages (আমার সেভড মেসেজ)")
	} else {
		m.logf("ভল্ট প্রস্তুত: %s", vaultTitle)
	}
	m.mu.Lock()
	paused := m.cfg.BackupPaused
	auto := m.cfg.AutoBackup
	if paused && m.authorized {
		m.phase = "paused"
	} else if m.authorized && !auto {
		m.phase = "idle"
	}
	deviceLabel := m.cfg.DeviceName
	m.mu.Unlock()
	if paused {
		m.logf("⏸️ ব্যাকআপ থেমে আছে — চালু করতে ‘ব্যাকআপ শুরু করুন’ চাপুন")
	} else if auto {
		m.logf("স্বয়ংক্রিয় ব্যাকআপ চালু আছে (প্রোফাইল: %s)", deviceLabel)
	} else {
		m.logf("ℹ️ স্বয়ংক্রিয় ব্যাকআপ বন্ধ আছে — সেটিংস থেকে চালু করুন বা ‘এখনই ব্যাকআপ’ চাপুন (প্রোফাইল: %s)", deviceLabel)
	}
	m.startVaultSyncLoop(loopCtx, client)
	m.startBackupLoop(loopCtx, client, auto && !paused)
}

// requestRestart asks the Run loop to recreate the Telegram client.
func (m *Manager) requestRestart() {
	m.mu.Lock()
	ch := m.restartCh
	m.client = nil
	m.readyCh = nil
	m.runCtx = nil
	m.mu.Unlock()
	if ch != nil {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// triggerScan requests an immediate backup scan.
func (m *Manager) triggerScan() {
	select {
	case m.scanTriggerCh <- struct{}{}:
	default:
	}
}

// notifySettingsChanged wakes the backup loop so it re-reads interval settings.
func (m *Manager) notifySettingsChanged() {
	select {
	case m.scanResetCh <- struct{}{}:
	default:
	}
}

func (m *Manager) isAuthorized() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.authorized
}

// PauseBackup stops any running scan/upload and keeps the scheduler idle until
// StartBackup is called. The paused state is persisted in config.json.
func (m *Manager) PauseBackup() error {
	if !m.isAuthorized() {
		return errors.New("আগে Telegram-এ লগইন করুন")
	}
	m.mu.Lock()
	m.cfg.BackupPaused = true
	m.nextScanAt = time.Time{}
	cancel := m.cycleCancel
	m.phase = "paused"
	m.mu.Unlock()
	m.persistConfig()
	if cancel != nil {
		cancel()
	}
	m.logf("⏸️ ব্যাকআপ থামানো হয়েছে — ‘ব্যাকআপ শুরু করুন’ চাপলে আবার চলবে")
	m.notifySettingsChanged()
	return nil
}

// StartBackup clears the paused flag and triggers an immediate backup cycle.
func (m *Manager) StartBackup() error {
	if !m.isAuthorized() {
		return errors.New("আগে Telegram-এ লগইন করুন")
	}
	m.mu.Lock()
	wasPaused := m.cfg.BackupPaused
	m.cfg.BackupPaused = false
	m.lastError = ""
	if m.phase == "paused" {
		m.phase = "authorized"
	}
	m.mu.Unlock()
	if wasPaused {
		m.persistConfig()
		m.logf("▶️ ব্যাকআপ চালু হয়েছে")
	}
	m.triggerScan()
	return nil
}

func (m *Manager) vaultInfoLocked() (title, link string) {
	if m.cfg.VaultMode == VaultModeSaved || m.cfg.UseSaved || m.cfg.VaultChannelID == 0 {
		if m.cfg.VaultMode == VaultModeSaved || m.cfg.UseSaved {
			return "Saved Messages (আমার সেভড মেসেজ)", ""
		}
		return m.cfg.VaultTitle + " (তৈরি হচ্ছে…)", ""
	}
	msgID := m.st.ManifestMsgID
	if msgID <= 0 {
		msgID = 1
	}
	return m.cfg.VaultTitle, fmt.Sprintf("https://t.me/c/%d/%d", m.cfg.VaultChannelID, msgID)
}

// Status builds the status snapshot for the UI.
func (m *Manager) Status() *Status {
	m.mu.RLock()
	s := &Status{
		OK:                 true,
		Version:            m.version,
		Android:            m.android,
		Phase:              m.phase,
		Authorized:         m.authorized,
		NeedPassword:       m.needPassword,
		AuthStep:           m.authStep,
		Phone:              m.authPhone,
		CodeHint:           m.codeHint,
		VaultMode:          m.cfg.VaultMode,
		DeviceName:         m.cfg.DeviceName,
		Folders:            append([]string(nil), m.cfg.Folders...),
		IntervalMinutes:    m.cfg.IntervalMinutes,
		AutoBackup:         m.cfg.AutoBackup,
		AutoBackupChosen:   m.cfg.AutoBackupChosen,
		IncludeHidden:      m.cfg.IncludeHidden,
		WifiOnly:           m.cfg.WifiOnly,
		MaxFileMB:          m.cfg.MaxFileMB,
		Manifest:           m.cfg.Manifest,
		APIID:              m.cfg.APIID,
		APIHashSet:         m.cfg.APIHash != "",
		PendingFiles:       m.pendingFiles,
		PendingBytes:       m.pendingBytes,
		CycleUploaded:      m.cycleUploaded,
		CycleUploadedBytes: m.cycleUploadedBytes,
		CycleFailed:        m.cycleFailed,
		CurrentFile:        m.currentFile,
		CurrentUploaded:    m.currentUploaded,
		CurrentTotal:       m.currentTotal,
		LastError:          m.lastError,
		StartedAt:          m.startedAt,
		Wifi:               m.wifi,
		VaultNote:          m.vaultNote,
		BackupPaused:       m.cfg.BackupPaused,
	}
	if m.user != nil {
		cp := *m.user
		s.User = &cp
	}
	s.VaultTitle, s.VaultLink = m.vaultInfoLocked()
	s.BackedUpFiles, s.BackedUpBytes = m.st.backupStats()
	if fs := m.folderStatsLocked(); len(fs) > 0 {
		s.FolderStats = fs
	}
	if !m.st.VaultSyncedAt.IsZero() {
		t := m.st.VaultSyncedAt
		s.VaultSyncedAt = &t
	}
	if !m.st.LastScan.IsZero() {
		t := m.st.LastScan
		s.LastScan = &t
	}
	if !m.st.LastBackup.IsZero() {
		t := m.st.LastBackup
		s.LastBackup = &t
	}
	if !m.nextScanAt.IsZero() {
		t := m.nextScanAt
		s.NextScan = &t
	}
	m.mu.RUnlock()
	s.Logs = m.logs.Lines()
	return s
}

// folderStatsLocked computes per-folder backup counts; caller holds m.mu.
func (m *Manager) folderStatsLocked() map[string]FolderStat {
	out := make(map[string]FolderStat, len(m.cfg.Folders))
	for _, f := range m.cfg.Folders {
		clean := filepath.Clean(strings.TrimSpace(f))
		if clean == "" || clean == "." {
			continue
		}
		prefix := clean + string(filepath.Separator)
		var fs FolderStat
		for path, rec := range m.st.Files {
			if rec == nil || rec.Remote {
				continue
			}
			if path == clean || strings.HasPrefix(path, prefix) {
				fs.Count++
				fs.Bytes += rec.Size
			}
		}
		out[f] = fs
	}
	return out
}
