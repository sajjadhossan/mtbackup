package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNormalizePhone(t *testing.T) {
	good := map[string]string{
		"+8801712345678":             "+8801712345678",
		"  +880 1712-345678 ":        "+8801712345678",
		"008801712345678":            "+8801712345678",
		"8801712345678":              "+8801712345678",
		"+৮৮০১৭১২৩৪৫৬৭৮":              "+8801712345678",
		"+৮৮০ ১৭১২৩৪৫৬৭৮":            "+8801712345678",
	}
	for in, want := range good {
		got, err := normalizePhone(in)
		if err != nil {
			t.Errorf("normalizePhone(%q) unexpected error: %v", in, err)
			continue
		}
		if got != want {
			t.Errorf("normalizePhone(%q) = %q, want %q", in, got, want)
		}
	}
	bad := []string{"", "12345", "abc", "+0123456789", "০১৭১২৩৪৫৬৭৮", "+8801712345678901234", "+8801712abc678"}
	for _, in := range bad {
		if _, err := normalizePhone(in); err == nil {
			t.Errorf("normalizePhone(%q) expected error", in)
		}
	}
}

func TestSanitizeCode(t *testing.T) {
	if got := sanitizeCode("১২৩ ৪৫৬"); got != "123456" {
		t.Errorf("sanitizeCode = %q", got)
	}
	if got := sanitizeCode("12-34-56"); got != "123456" {
		t.Errorf("sanitizeCode = %q", got)
	}
}

func TestDefaultConfigAndNormalize(t *testing.T) {
	cfg := defaultConfig(true, "Phone")
	cfg.normalize()
	if cfg.APIID != DefaultAPIID || cfg.APIHash != DefaultAPIHash {
		t.Errorf("unexpected API credentials: %d %q", cfg.APIID, cfg.APIHash)
	}
	if len(cfg.Folders) != 1 || cfg.Folders[0] != "/storage/emulated/0" {
		t.Errorf("unexpected Android folders: %v", cfg.Folders)
	}
	if cfg.VaultMode != VaultModeChannel || cfg.VaultTitle != DefaultVaultTitle {
		t.Errorf("unexpected vault defaults: %q %q", cfg.VaultMode, cfg.VaultTitle)
	}
	if cfg.IntervalMinutes != DefaultIntervalMinutes || cfg.MaxFileMB != DefaultMaxFileMB {
		t.Errorf("unexpected limits: %d %d", cfg.IntervalMinutes, cfg.MaxFileMB)
	}

	cfg.IntervalMinutes = -5
	cfg.MaxFileMB = 99999
	cfg.VaultMode = "bogus"
	cfg.normalize()
	if cfg.IntervalMinutes != DefaultIntervalMinutes {
		t.Errorf("interval not normalized: %d", cfg.IntervalMinutes)
	}
	if cfg.MaxFileMB != 4000 {
		t.Errorf("max file MB not clamped: %d", cfg.MaxFileMB)
	}
	if cfg.VaultMode != VaultModeChannel {
		t.Errorf("vault mode not normalized: %q", cfg.VaultMode)
	}
}

func TestLoadSaveConfig(t *testing.T) {
	dir := t.TempDir()
	cfg, err := loadConfig(dir, true, "TestPhone")
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	cfg.DeviceName = "My Phone"
	cfg.Folders = []string{"/storage/emulated/0/DCIM", "/storage/emulated/0/Documents"}
	cfg.IntervalMinutes = 30
	cfg.WifiOnly = true
	if err := saveConfig(dir, cfg); err != nil {
		t.Fatalf("saveConfig: %v", err)
	}
	again, err := loadConfig(dir, true, "Other")
	if err != nil {
		t.Fatalf("loadConfig again: %v", err)
	}
	if again.DeviceName != "My Phone" || again.IntervalMinutes != 30 || !again.WifiOnly {
		t.Errorf("config not persisted: %+v", again)
	}
	if len(again.Folders) != 2 || again.Folders[0] != "/storage/emulated/0/DCIM" {
		t.Errorf("folders not persisted: %v", again.Folders)
	}
}

func TestFormatBytes(t *testing.T) {
	cases := map[int64]string{
		0:          "0 B",
		512:        "512 B",
		1024:       "1.0 KB",
		1536:       "1.5 KB",
		1048576:    "1.0 MB",
		2147483648: "2.0 GB",
	}
	for in, want := range cases {
		if got := formatBytes(in); got != want {
			t.Errorf("formatBytes(%d) = %q, want %q", in, got, want)
		}
	}
}

func TestMaskPhone(t *testing.T) {
	want := "+880" + "••••••••" + "78"
	if got := maskPhone("+8801712345678"); got != want {
		t.Errorf("maskPhone = %q, want %q", got, want)
	}
	if got := maskPhone("123"); got != "123" {
		t.Errorf("maskPhone short = %q", got)
	}
}

func TestLoadStateCorrupt(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := loadState(dir)
	if err != nil {
		t.Fatalf("loadState: %v", err)
	}
	if len(st.Files) != 0 {
		t.Errorf("expected empty state, got %d files", len(st.Files))
	}
	if _, err := os.Stat(filepath.Join(dir, "state.json.corrupt")); err != nil {
		t.Errorf("corrupt state backup missing: %v", err)
	}
}
