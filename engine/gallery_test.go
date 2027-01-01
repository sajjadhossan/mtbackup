package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestClassifyKindAndMime(t *testing.T) {
	cases := map[string]string{
		"photo.JPG":   KindImage,
		"pic.webp":    KindImage,
		"clip.mp4":    KindVideo,
		"movie.mkv":   KindVideo,
		"song.mp3":    KindAudio,
		"voice.m4a":   KindAudio,
		"doc.pdf":     KindDoc,
		"sheet.xlsx":  KindDoc,
		"archive.zip": KindDoc,
		"noext":       KindDoc,
	}
	for name, want := range cases {
		if got := classifyKind(name); got != want {
			t.Errorf("classifyKind(%q) = %q, want %q", name, got, want)
		}
	}
	if got := mimeForName("a.mp4"); got != "video/mp4" {
		t.Errorf("mimeForName(a.mp4) = %q", got)
	}
	if got := mimeForName("a.PDF"); got != "application/pdf" {
		t.Errorf("mimeForName(a.PDF) = %q", got)
	}
	if got := mimeForName("a.unknown-ext"); got == "" {
		t.Errorf("mimeForName returned empty")
	}
}

func TestRecordIDStable(t *testing.T) {
	a := recordID("/storage/emulated/0/DCIM/a.jpg")
	b := recordID("/storage/emulated/0/DCIM/a.jpg")
	c := recordID("/storage/emulated/0/DCIM/b.jpg")
	if len(a) != 20 || a != b || a == c {
		t.Fatalf("recordID unstable: %q %q %q", a, b, c)
	}
}

func writeTestPNG(t *testing.T, path string, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: 120, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatalf("write png: %v", err)
	}
	return buf.Bytes()
}

func TestMakeImageThumb(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "big.png")
	dst := filepath.Join(dir, "thumbs", "big.jpg")
	writeTestPNG(t, src, 800, 500)

	w, h, err := makeImageThumb(src, dst)
	if err != nil {
		t.Fatalf("makeImageThumb: %v", err)
	}
	if w != 800 || h != 500 {
		t.Errorf("original dims = %dx%d, want 800x500", w, h)
	}
	f, err := os.Open(dst)
	if err != nil {
		t.Fatalf("open thumb: %v", err)
	}
	defer func() { _ = f.Close() }()
	cfg, _, err := image.DecodeConfig(f)
	if err != nil {
		t.Fatalf("decode thumb: %v", err)
	}
	if cfg.Width != 360 || cfg.Height != 225 {
		t.Errorf("thumb dims = %dx%d, want 360x225", cfg.Width, cfg.Height)
	}
}

func TestParseExifTIFF(t *testing.T) {
	// Minimal little-endian TIFF with IFD0 -> ExifIFD pointer -> DateTimeOriginal.
	buf := &bytes.Buffer{}
	le := binary.LittleEndian
	_ = binary.Write(buf, le, []byte("II"))
	_ = binary.Write(buf, le, uint16(42))
	_ = binary.Write(buf, le, uint32(8)) // IFD0 offset

	// IFD0 at 8: one entry (ExifIFD pointer) + next IFD offset.
	_ = binary.Write(buf, le, uint16(1))
	_ = binary.Write(buf, le, uint16(0x8769))
	_ = binary.Write(buf, le, uint16(4))
	_ = binary.Write(buf, le, uint32(1))
	_ = binary.Write(buf, le, uint32(26))
	_ = binary.Write(buf, le, uint32(0))

	// ExifIFD at 26: one entry (DateTimeOriginal) + next IFD offset.
	_ = binary.Write(buf, le, uint16(1))
	_ = binary.Write(buf, le, uint16(0x9003))
	_ = binary.Write(buf, le, uint16(2))
	_ = binary.Write(buf, le, uint32(20))
	_ = binary.Write(buf, le, uint32(44))
	_ = binary.Write(buf, le, uint32(0))
	// String data at 44.
	buf.WriteString("2020:05:17 10:20:30")
	buf.WriteByte(0)

	got := parseExifTIFF(buf.Bytes())
	want := time.Date(2020, 5, 17, 10, 20, 30, 0, time.Local).Unix()
	if got != want {
		t.Errorf("parseExifTIFF = %d, want %d", got, want)
	}
	if ts := parseExifTIFF([]byte("garbage")); ts != 0 {
		t.Errorf("parseExifTIFF(garbage) = %d, want 0", ts)
	}
}

func TestGalleryThumbAndMediaAPI(t *testing.T) {
	dir := t.TempDir()
	photoDir := filepath.Join(dir, "files")
	if err := os.MkdirAll(photoDir, 0o700); err != nil {
		t.Fatal(err)
	}
	photo := filepath.Join(photoDir, "holiday.png")
	original := writeTestPNG(t, photo, 640, 480)

	m, err := newManager("test-1.0", dir, false, "", "TestDevice")
	if err != nil {
		t.Fatalf("newManager: %v", err)
	}
	t.Cleanup(m.WaitBackground)
	m.mu.Lock()
	m.st.Files[photo] = &FileRecord{
		Size:       int64(len(original)),
		MTime:      time.Date(2023, 1, 2, 3, 4, 5, 0, time.Local).Unix(),
		MsgID:      77,
		UploadedAt: time.Now(),
		RemotePath: "files/holiday.png",
	}
	m.mu.Unlock()

	h := newServer(m, "secret")
	id := recordID(photo)

	// Without a token the gallery API must reject the request.
	if rec := doReq(h, http.MethodGet, "/api/gallery", "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no-token gallery status = %d, want 401", rec.Code)
	}

	rec := doReq(h, http.MethodGet, "/api/gallery?token=secret&sort=taken", "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("gallery status = %d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !containsAll(body, `"total":1`, `"kind":"image"`, id, `"has_thumb":false`, `"has_local":true`) {
		t.Fatalf("unexpected gallery body: %s", body)
	}
	var parsed struct {
		Items []galleryItem `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &parsed); err != nil || len(parsed.Items) != 1 {
		t.Fatalf("gallery json: %v items=%d", err, len(parsed.Items))
	}
	if parsed.Items[0].Name != "holiday.png" || parsed.Items[0].TakenAt != m.st.Files[photo].MTime {
		t.Errorf("unexpected item: %+v", parsed.Items[0])
	}

	// Kind filter that matches nothing.
	rec = doReq(h, http.MethodGet, "/api/gallery?kind=video", "", "secret")
	if !containsAll(rec.Body.String(), `"total":0`) {
		t.Errorf("video filter should be empty: %s", rec.Body.String())
	}

	// Thumbnail is generated on demand from the local image.
	rec = doReq(h, http.MethodGet, "/api/thumb/"+id, "", "secret")
	if rec.Code != http.StatusOK {
		t.Fatalf("thumb status = %d body=%s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "image/jpeg" {
		t.Errorf("thumb content-type = %q", ct)
	}
	if _, err := jpeg.Decode(bytes.NewReader(rec.Body.Bytes())); err != nil {
		t.Errorf("thumb is not valid jpeg: %v", err)
	}
	if !fileExists(m.thumbPath(id)) {
		t.Errorf("thumb file was not cached")
	}

	// Media serves the original bytes with range support.
	rec = doReq(h, http.MethodGet, "/api/media/"+id, "", "secret")
	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), original) {
		t.Fatalf("media status=%d len=%d want=%d", rec.Code, rec.Body.Len(), len(original))
	}
	if ct := rec.Header().Get("Content-Type"); ct != "image/png" {
		t.Errorf("media content-type = %q", ct)
	}

	// A user/browser-generated thumbnail can be uploaded for non-image files.
	rec = doReq(h, http.MethodPost, "/api/thumb/"+id, "", "secret")
	if rec.Code != http.StatusBadRequest {
		t.Errorf("empty thumb upload status = %d, want 400", rec.Code)
	}
}

func TestGallerySortByUploaded(t *testing.T) {
	dir := t.TempDir()
	m, err := newManager("test", dir, false, "", "Dev")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.WaitBackground)
	now := time.Now()
	m.mu.Lock()
	m.st.Files["/x/old.jpg"] = &FileRecord{Size: 10, MTime: now.Add(-72 * time.Hour).Unix(), MsgID: 1, UploadedAt: now, TakenAt: now.Add(-72 * time.Hour).Unix()}
	m.st.Files["/x/new.mp3"] = &FileRecord{Size: 20, MTime: now.Add(-1 * time.Hour).Unix(), MsgID: 2, UploadedAt: now.Add(-48 * time.Hour), TakenAt: now.Add(-1 * time.Hour).Unix()}
	m.mu.Unlock()
	h := newServer(m, "")

	check := func(path string, wantFirst string) {
		t.Helper()
		rec := doReq(h, http.MethodGet, path, "", "")
		var parsed struct {
			Items []galleryItem `json:"items"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &parsed); err != nil || len(parsed.Items) != 2 {
			t.Fatalf("%s: %v items=%d body=%s", path, err, len(parsed.Items), rec.Body.String())
		}
		if parsed.Items[0].Name != wantFirst {
			t.Errorf("%s: first = %q, want %q", path, parsed.Items[0].Name, wantFirst)
		}
	}
	check("/api/gallery?sort=taken", "new.mp3")
	check("/api/gallery?sort=uploaded", "old.jpg")
	check("/api/gallery?sort=taken&order=asc", "old.jpg")
}
