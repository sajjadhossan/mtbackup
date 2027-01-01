package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	// DefaultAPIID / DefaultAPIHash are the widely used public Telegram Desktop
	// API credentials so that users can log in with just a phone number + code.
	// Users can override them in Settings with their own credentials from
	// https://my.telegram.org if they prefer.
	DefaultAPIID   = 2040
	DefaultAPIHash = "b18441a1ff607e10a989891a5462e627"

	DefaultVaultTitle      = "MTBackup Vault"
	DefaultIntervalMinutes = 15
	DefaultMaxFileMB       = 1900

	VaultModeChannel = "channel"
	VaultModeSaved   = "saved"
)

// Config is the persistent engine configuration (config.json).
type Config struct {
	DeviceName      string   `json:"device_name"`
	APIID           int      `json:"api_id"`
	APIHash         string   `json:"api_hash"`
	Folders         []string `json:"folders"`
	Exclude         []string `json:"exclude,omitempty"`
	IntervalMinutes int      `json:"interval_minutes"`
	AutoBackup      bool     `json:"auto_backup"`
	IncludeHidden   bool     `json:"include_hidden"`
	WifiOnly        bool     `json:"wifi_only"`
	MaxFileMB       int      `json:"max_file_mb"`
	VaultMode       string   `json:"vault_mode"`
	VaultTitle      string   `json:"vault_title"`
	VaultChannelID  int64    `json:"vault_channel_id,omitempty"`
	VaultAccessHash int64    `json:"vault_access_hash,omitempty"`
	UseSaved        bool     `json:"use_saved,omitempty"`
	Manifest        bool     `json:"manifest"`
	Phone           string   `json:"phone,omitempty"`
	BackupPaused    bool     `json:"backup_paused,omitempty"`
}

func defaultExclude() []string {
	return []string{
		"Android/data",
		"Android/obb",
		".thumbnails",
		".trashed",
		"LOST.DIR",
		"$RECYCLE.BIN",
		"System Volume Information",
		".cache",
		".tmp",
	}
}

func dirExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// androidDefaultFolders prefers common user folders so that each folder is
// backed up under its own name inside the device profile
// (MTBackup/<Profile>/Download/..., MTBackup/<Profile>/DCIM/...).
// If none of them exist yet, the whole shared storage is used.
func androidDefaultFolders() []string {
	return androidFoldersUnder("/storage/emulated/0")
}

// androidFoldersUnder returns the existing common user folders below root.
// If none of them exist yet the whole root is returned so backup still works.
func androidFoldersUnder(root string) []string {
	candidates := []string{"Download", "DCIM", "Pictures", "Documents", "Movies", "Music", "WhatsApp/Media"}
	var out []string
	for _, rel := range candidates {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if dirExists(p) {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		out = []string{root}
	}
	return out
}

func desktopDefaultFolders() []string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return nil
	}
	candidates := []string{"Desktop", "Documents", "Downloads", "Pictures", "Videos", "Music"}
	var out []string
	for _, name := range candidates {
		p := filepath.Join(home, name)
		if dirExists(p) {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		out = []string{home}
	}
	return out
}

// defaultConfig builds the default configuration for a platform.
func defaultConfig(android bool, deviceName string) *Config {
	cfg := &Config{
		DeviceName:      deviceName,
		APIID:           DefaultAPIID,
		APIHash:         DefaultAPIHash,
		Exclude:         defaultExclude(),
		IntervalMinutes: DefaultIntervalMinutes,
		AutoBackup:      true,
		IncludeHidden:   false,
		WifiOnly:        false,
		MaxFileMB:       DefaultMaxFileMB,
		VaultMode:       VaultModeChannel,
		VaultTitle:      DefaultVaultTitle,
		Manifest:        true,
	}
	if android {
		cfg.Folders = androidDefaultFolders()
	} else {
		cfg.Folders = desktopDefaultFolders()
	}
	return cfg
}

func (c *Config) normalize() {
	c.DeviceName = cleanDeviceName(c.DeviceName)
	if c.DeviceName == "" {
		c.DeviceName = "Device"
	}
	if c.APIID <= 0 {
		c.APIID = DefaultAPIID
	}
	if strings.TrimSpace(c.APIHash) == "" {
		c.APIHash = DefaultAPIHash
	}
	if c.Exclude == nil {
		c.Exclude = defaultExclude()
	}
	if c.IntervalMinutes <= 0 {
		c.IntervalMinutes = DefaultIntervalMinutes
	}
	if c.IntervalMinutes > 1440 {
		c.IntervalMinutes = 1440
	}
	if c.MaxFileMB <= 0 {
		c.MaxFileMB = DefaultMaxFileMB
	}
	if c.MaxFileMB > 4000 {
		c.MaxFileMB = 4000
	}
	if c.VaultMode != VaultModeSaved {
		c.VaultMode = VaultModeChannel
	}
	if strings.TrimSpace(c.VaultTitle) == "" {
		c.VaultTitle = DefaultVaultTitle
	}
}

// cleanDeviceName trims a profile name, removes characters that would break
// the vault caption path (slashes / newlines) and caps its length in runes.
func cleanDeviceName(raw string) string {
	raw = strings.TrimSpace(raw)
	var b strings.Builder
	for _, r := range raw {
		switch r {
		case '/', '\\', '\n', '\r', '\t', '📁', '📦', '•':
			b.WriteByte('-')
		default:
			if r < 0x20 {
				continue
			}
			b.WriteRune(r)
		}
	}
	name := strings.TrimSpace(b.String())
	if runes := []rune(name); len(runes) > 40 {
		name = strings.TrimSpace(string(runes[:40]))
	}
	return name
}

func configPath(dataDir string) string { return filepath.Join(dataDir, "config.json") }

// loadConfig loads config.json (creating defaults when missing).
func loadConfig(dataDir string, android bool, deviceName string) (*Config, error) {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, fmt.Errorf("create data dir: %w", err)
	}
	p := configPath(dataDir)
	raw, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		cfg := defaultConfig(android, deviceName)
		cfg.normalize()
		if err := saveConfig(dataDir, cfg); err != nil {
			return nil, err
		}
		return cfg, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}
	cfg := defaultConfig(android, deviceName)
	if err := json.Unmarshal(raw, cfg); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}
	if cfg.Folders == nil {
		if android {
			cfg.Folders = androidDefaultFolders()
		} else {
			cfg.Folders = desktopDefaultFolders()
		}
	}
	if strings.TrimSpace(cfg.DeviceName) == "" {
		cfg.DeviceName = deviceName
	}
	// Upgrade the old v1.1.x Android default (a single storage-root folder) to
	// per-folder backup so files land directly in Download/, DCIM/, etc. under
	// this phone's profile. Only done when several standard folders exist.
	if android && len(cfg.Folders) == 1 {
		clean := filepath.Clean(strings.TrimSpace(cfg.Folders[0]))
		if clean == "/storage/emulated/0" || clean == "/sdcard" {
			if defs := androidDefaultFolders(); len(defs) > 1 {
				cfg.Folders = defs
			}
		}
	}
	cfg.normalize()
	return cfg, nil
}

// saveConfig writes config.json atomically.
func saveConfig(dataDir string, cfg *Config) error {
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return atomicWrite(configPath(dataDir), data, 0o600)
}

// atomicWrite writes data to a temp file and renames it over path.
func atomicWrite(path string, data []byte, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

// normalizePhone cleans a phone number typed by the user and validates it.
// Bengali digits are converted to ASCII, spaces/dashes/parentheses removed.
func normalizePhone(raw string) (string, error) {
	repl := strings.NewReplacer(
		" ", "", "-", "", "(", "", ")", "", "\t", "", "\u00a0", "", "।", "", ".", "",
	)
	var b strings.Builder
	for _, r := range raw {
		if r >= '০' && r <= '৯' {
			b.WriteByte(byte('0' + (r - '০')))
			continue
		}
		b.WriteRune(r)
	}
	s := repl.Replace(b.String())
	if strings.HasPrefix(s, "00") {
		s = "+" + s[2:]
	}
	if !strings.HasPrefix(s, "+") && len(s) > 0 {
		allDigits := true
		for _, r := range s {
			if r < '0' || r > '9' {
				allDigits = false
				break
			}
		}
		if allDigits {
			s = "+" + s
		}
	}
	if len(s) < 8 || len(s) > 17 || s[0] != '+' {
		return "", errors.New("ফোন নাম্বার সঠিক নয়। দেশের কোডসহ দিন, যেমন +8801712345678")
	}
	for i, r := range s[1:] {
		if r < '0' || r > '9' || (i == 0 && r == '0') {
			return "", errors.New("ফোন নাম্বার সঠিক নয়। দেশের কোডসহ দিন, যেমন +8801712345678")
		}
	}
	return s, nil
}

func maskPhone(phone string) string {
	if len(phone) <= 6 {
		return phone
	}
	return phone[:4] + strings.Repeat("•", len(phone)-6) + phone[len(phone)-2:]
}

// formatBytes returns a human readable size string.
func formatBytes(n int64) string {
	if n < 0 {
		n = 0
	}
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit && exp < 4; v /= unit {
		div *= unit
		exp++
	}
	units := []string{"KB", "MB", "GB", "TB", "PB"}
	return fmt.Sprintf("%.1f %s", float64(n)/float64(div), units[exp])
}
