package main

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
)

// version is injected at build time:
//
//	go build -ldflags "-X main.version=v1.0.0"
var version = "dev"

type readyLine struct {
	URL     string `json:"url"`
	Token   string `json:"token"`
	Version string `json:"version"`
}

func defaultDataDir(android bool) string {
	if android {
		return "/data/local/tmp/mtbackup"
	}
	dir, err := os.UserConfigDir()
	if err != nil || dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".mtbackup")
	}
	return filepath.Join(dir, "MTBackup")
}

func defaultDeviceName() string {
	host, err := os.Hostname()
	if err != nil || strings.TrimSpace(host) == "" {
		return "Device"
	}
	host = strings.TrimSpace(host)
	if strings.EqualFold(host, "localhost") {
		return "Device"
	}
	return host
}

func randomToken() string {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("tok%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

// configureNetworking embeds a CA bundle (Android has no system CA files in the
// Go expected paths) and optionally overrides DNS servers for Android.
func configureNetworking(dnsFlag string) {
	tr, ok := http.DefaultTransport.(*http.Transport)
	if ok {
		cloned := tr.Clone()
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if caBundle != "" {
			pool.AppendCertsFromPEM([]byte(caBundle))
		}
		cloned.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
		http.DefaultTransport = cloned
	}
	servers := splitServers(dnsFlag)
	if len(servers) > 0 {
		net.DefaultResolver = &net.Resolver{
			PreferGo: true,
			Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
				d := net.Dialer{Timeout: 5 * time.Second}
				var lastErr error
				for _, srv := range servers {
					addr := srv
					if !strings.Contains(addr, ":") {
						addr += ":53"
					}
					conn, err := d.DialContext(ctx, "udp", addr)
					if err == nil {
						return conn, nil
					}
					lastErr = err
				}
				if lastErr == nil {
					lastErr = errors.New("no dns servers")
				}
				return nil, lastErr
			},
		}
	}
}

func splitServers(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

// openBrowser opens url in the default browser (desktop only).
func openBrowser(url string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	case "darwin":
		cmd = exec.Command("open", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	if err := cmd.Start(); err != nil {
		log.Printf("[mtbackup] browser open failed: %v", err)
	}
}

func main() {
	showVersion := flag.Bool("version", false, "print version and exit")
	dataDirFlag := flag.String("data-dir", "", "directory for config, state and session")
	addrFlag := flag.String("addr", "127.0.0.1:8787", "listen address; use 127.0.0.1:0 for a free port")
	tokenFlag := flag.String("token", "", "API token (auto generated when empty and --android is set)")
	androidFlag := flag.Bool("android", false, "Android mode (no browser, Android defaults)")
	noOpenFlag := flag.Bool("no-open", false, "do not open the browser automatically")
	dnsFlag := flag.String("dns", "", "comma separated DNS servers (e.g. 1.1.1.1,8.8.8.8)")
	deviceNameFlag := flag.String("device-name", "", "device display name used in backup captions")
	flag.Parse()

	if *showVersion {
		fmt.Println(version)
		return
	}

	android := *androidFlag || runtime.GOOS == "android"
	dataDir := strings.TrimSpace(*dataDirFlag)
	if dataDir == "" {
		dataDir = defaultDataDir(android)
	}
	if abs, err := filepath.Abs(dataDir); err == nil {
		dataDir = abs
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		log.Fatalf("[mtbackup] cannot create data dir %s: %v", dataDir, err)
	}
	if err := os.Chdir(dataDir); err != nil {
		log.Printf("[mtbackup] chdir warning: %v", err)
	}

	token := strings.TrimSpace(*tokenFlag)
	if token == "" && android {
		token = randomToken()
	}
	deviceName := strings.TrimSpace(*deviceNameFlag)
	if deviceName == "" {
		deviceName = defaultDeviceName()
	}

	configureNetworking(*dnsFlag)

	m, err := newManager(version, dataDir, android, token, deviceName)
	if err != nil {
		log.Fatalf("[mtbackup] init failed: %v", err)
	}
	m.logf("MTBackup %s শুরু হয়েছে (ডেটা: %s)", version, dataDir)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	ln, err := net.Listen("tcp", *addrFlag)
	if err != nil {
		log.Fatalf("[mtbackup] listen %s: %v", *addrFlag, err)
	}
	listenAddr := ln.Addr().String()
	if tcp, ok := ln.Addr().(*net.TCPAddr); ok {
		listenAddr = fmt.Sprintf("127.0.0.1:%d", tcp.Port)
	}
	baseURL := "http://" + listenAddr
	if token != "" {
		baseURL += "/?token=" + token
	}

	srv := &http.Server{
		Handler:           newServer(m, token),
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		if err := m.Run(ctx); err != nil && ctx.Err() == nil {
			log.Printf("[mtbackup] engine stopped: %v", err)
		}
	}()

	ready := readyLine{URL: "http://" + listenAddr, Token: token, Version: version}
	line, _ := json.Marshal(ready)
	fmt.Printf("MTBACKUP_READY %s\n", line)

	if !android && !*noOpenFlag {
		go func() {
			time.Sleep(350 * time.Millisecond)
			openBrowser(baseURL)
		}()
	}

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()

	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("[mtbackup] server error: %v", err)
	}
}
