package main

import (
	"bufio"
	"bytes"
	"crypto/sha1"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"image"
	"image/jpeg"
	"io"
	"mime"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "image/gif"
	_ "image/png"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/tiff"
	_ "golang.org/x/image/webp"
)

// Gallery file kinds.
const (
	KindImage = "image"
	KindVideo = "video"
	KindAudio = "audio"
	KindDoc   = "doc"
)

const thumbMaxSide = 360

var extKindMap = map[string]string{
	// images
	"jpg": KindImage, "jpeg": KindImage, "png": KindImage, "gif": KindImage,
	"webp": KindImage, "bmp": KindImage, "tif": KindImage, "tiff": KindImage,
	"heic": KindImage, "heif": KindImage, "avif": KindImage, "svg": KindImage,
	// videos
	"mp4": KindVideo, "m4v": KindVideo, "mkv": KindVideo, "webm": KindVideo,
	"mov": KindVideo, "avi": KindVideo, "3gp": KindVideo, "flv": KindVideo,
	"wmv": KindVideo, "ts": KindVideo, "mpg": KindVideo, "mpeg": KindVideo,
	"m2ts": KindVideo, "mts": KindVideo, "ogv": KindVideo, "rmvb": KindVideo,
	// audio
	"mp3": KindAudio, "m4a": KindAudio, "m4b": KindAudio, "aac": KindAudio,
	"wav": KindAudio, "flac": KindAudio, "ogg": KindAudio, "oga": KindAudio,
	"opus": KindAudio, "wma": KindAudio, "amr": KindAudio, "mid": KindAudio,
	"midi": KindAudio, "aiff": KindAudio, "aif": KindAudio, "mka": KindAudio,
}

// extMimeMap covers common types whose system mime database may be missing on
// Android (Go has only a tiny built-in table).
var extMimeMap = map[string]string{
	"jpg": "image/jpeg", "jpeg": "image/jpeg", "png": "image/png", "gif": "image/gif",
	"webp": "image/webp", "bmp": "image/bmp", "tif": "image/tiff", "tiff": "image/tiff",
	"heic": "image/heic", "heif": "image/heif", "avif": "image/avif", "svg": "image/svg+xml",
	"mp4": "video/mp4", "m4v": "video/mp4", "mkv": "video/x-matroska", "webm": "video/webm",
	"mov": "video/quicktime", "avi": "video/x-msvideo", "3gp": "video/3gpp", "flv": "video/x-flv",
	"wmv": "video/x-ms-wmv", "ts": "video/mp2t", "mpg": "video/mpeg", "mpeg": "video/mpeg",
	"m2ts": "video/mp2t", "mts": "video/mp2t", "ogv": "video/ogg",
	"mp3": "audio/mpeg", "m4a": "audio/mp4", "m4b": "audio/mp4", "aac": "audio/aac",
	"wav": "audio/wav", "flac": "audio/flac", "ogg": "audio/ogg", "oga": "audio/ogg",
	"opus": "audio/ogg", "wma": "audio/x-ms-wma", "amr": "audio/amr", "mid": "audio/midi",
	"midi": "audio/midi", "aiff": "audio/aiff", "aif": "audio/aiff", "mka": "audio/x-matroska",
	"pdf": "application/pdf",
	"doc": "application/msword",
	"docx": "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	"xls":  "application/vnd.ms-excel",
	"xlsx": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
	"ppt":  "application/vnd.ms-powerpoint",
	"pptx": "application/vnd.openxmlformats-officedocument.presentationml.presentation",
	"odt":  "application/vnd.oasis.opendocument.text",
	"ods":  "application/vnd.oasis.opendocument.spreadsheet",
	"odp":  "application/vnd.oasis.opendocument.presentation",
	"txt":  "text/plain; charset=utf-8", "md": "text/markdown; charset=utf-8",
	"csv": "text/csv; charset=utf-8", "json": "application/json", "xml": "application/xml",
	"html": "text/html; charset=utf-8", "htm": "text/html; charset=utf-8",
	"css": "text/css; charset=utf-8", "js": "text/javascript; charset=utf-8",
	"rtf": "application/rtf", "epub": "application/epub+zip",
	"zip": "application/zip", "rar": "application/vnd.rar", "7z": "application/x-7z-compressed",
	"tar": "application/x-tar", "gz": "application/gzip",
	"apk": "application/vnd.android.package-archive",
	"exe": "application/vnd.microsoft.portable-executable",
}

func extOf(name string) string {
	return strings.ToLower(strings.TrimPrefix(filepath.Ext(name), "."))
}

// classifyKind maps a file name to one of the gallery kinds.
func classifyKind(name string) string {
	if k, ok := extKindMap[extOf(name)]; ok {
		return k
	}
	return KindDoc
}

// mimeForName returns a content type for a file name.
func mimeForName(name string) string {
	ext := extOf(name)
	if m, ok := extMimeMap[ext]; ok {
		return m
	}
	if t := mime.TypeByExtension("." + ext); t != "" {
		return t
	}
	return "application/octet-stream"
}

// recordID is the stable short identifier used in gallery/thumb/media URLs.
func recordID(path string) string {
	sum := sha1.Sum([]byte(path))
	return hex.EncodeToString(sum[:])[:20]
}

func (m *Manager) thumbPath(id string) string {
	return filepath.Join(m.dataDir, "thumbs", id+".jpg")
}

func (m *Manager) mediaCachePath(id, ext string) string {
	ext = strings.ToLower(strings.TrimPrefix(ext, "."))
	var b strings.Builder
	for _, r := range ext {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	e := b.String()
	if len(e) > 10 {
		e = e[:10]
	}
	name := id
	if e != "" {
		name += "." + e
	}
	return filepath.Join(m.dataDir, "cache", "media", name)
}

// makeImageThumb decodes src, downscales it to at most thumbMaxSide pixels and
// writes a JPEG thumbnail to dst. It returns the original image dimensions.
func makeImageThumb(src, dst string) (int, int, error) {
	f, err := os.Open(src)
	if err != nil {
		return 0, 0, err
	}
	defer func() { _ = f.Close() }()

	cfg, _, err := image.DecodeConfig(f)
	if err != nil {
		return 0, 0, err
	}
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return 0, 0, errors.New("invalid image dimensions")
	}
	// Do not blow up memory on giant images (e.g. 100MP scans).
	if int64(cfg.Width)*int64(cfg.Height) > 90_000_000 {
		return cfg.Width, cfg.Height, errors.New("image too large for thumbnail")
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return cfg.Width, cfg.Height, err
	}
	img, _, err := image.Decode(f)
	if err != nil {
		return cfg.Width, cfg.Height, err
	}
	b := img.Bounds()
	sw, sh := b.Dx(), b.Dy()
	if sw <= 0 || sh <= 0 {
		return cfg.Width, cfg.Height, errors.New("empty image")
	}
	dw, dh := sw, sh
	if sw >= sh && sw > thumbMaxSide {
		dw = thumbMaxSide
		dh = sh * thumbMaxSide / sw
	} else if sh > sw && sh > thumbMaxSide {
		dh = thumbMaxSide
		dw = sw * thumbMaxSide / sh
	}
	if dw < 1 {
		dw = 1
	}
	if dh < 1 {
		dh = 1
	}
	out := image.NewRGBA(image.Rect(0, 0, dw, dh))
	// White background so transparent PNGs/WebPs do not turn black in JPEG.
	for i := 0; i < len(out.Pix); i += 4 {
		out.Pix[i], out.Pix[i+1], out.Pix[i+2], out.Pix[i+3] = 255, 255, 255, 255
	}
	draw.CatmullRom.Scale(out, out.Bounds(), img, b, draw.Over, nil)

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, out, &jpeg.Options{Quality: 78}); err != nil {
		return sw, sh, err
	}
	if err := atomicWrite(dst, buf.Bytes(), 0o600); err != nil {
		return sw, sh, err
	}
	return sw, sh, nil
}

// ensureImageThumb generates the cached thumbnail for an image path when it is
// missing. It is safe to call concurrently.
func (m *Manager) ensureImageThumb(path string) (int, int, error) {
	dst := m.thumbPath(recordID(path))
	if fileExists(dst) {
		return 0, 0, nil
	}
	return makeImageThumb(path, dst)
}

// takenAtFor returns the best "photo taken" timestamp: EXIF DateTimeOriginal
// when present in a JPEG, otherwise the file modification time.
func takenAtFor(path string, mtime int64) int64 {
	if ts := exifTakenAt(path); ts > 0 {
		return ts
	}
	return mtime
}

// exifTakenAt extracts DateTimeOriginal / DateTimeDigitized from a JPEG file.
// Returns 0 when the file has no usable EXIF date.
func exifTakenAt(path string) int64 {
	f, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer func() { _ = f.Close() }()
	br := bufio.NewReader(f)
	var soi [2]byte
	if _, err := io.ReadFull(br, soi[:]); err != nil || soi[0] != 0xFF || soi[1] != 0xD8 {
		return 0
	}
	for i := 0; i < 48; i++ {
		var hdr [2]byte
		if _, err := io.ReadFull(br, hdr[:]); err != nil {
			return 0
		}
		// Skip fill bytes.
		for hdr[0] == 0xFF && hdr[1] == 0xFF {
			if _, err := io.ReadFull(br, hdr[1:]); err != nil {
				return 0
			}
		}
		if hdr[0] != 0xFF {
			return 0
		}
		marker := hdr[1]
		if marker == 0xDA || marker == 0xD9 {
			return 0
		}
		if marker == 0x01 || (marker >= 0xD0 && marker <= 0xD7) {
			continue
		}
		var lb [2]byte
		if _, err := io.ReadFull(br, lb[:]); err != nil {
			return 0
		}
		segLen := int(binary.BigEndian.Uint16(lb[:]))
		if segLen < 2 {
			return 0
		}
		body := segLen - 2
		if marker == 0xE1 && body > 6 && body <= 128*1024 {
			data := make([]byte, body)
			if _, err := io.ReadFull(br, data); err != nil {
				return 0
			}
			if string(data[:6]) == "Exif\x00\x00" {
				if ts := parseExifTIFF(data[6:]); ts > 0 {
					return ts
				}
			}
			continue
		}
		if _, err := io.CopyN(io.Discard, br, int64(body)); err != nil {
			return 0
		}
	}
	return 0
}

// parseExifTIFF parses the TIFF block of an EXIF APP1 segment and returns the
// capture time as unix seconds (local time), or 0.
func parseExifTIFF(t []byte) int64 {
	if len(t) < 8 {
		return 0
	}
	var bo binary.ByteOrder
	switch string(t[:2]) {
	case "II":
		bo = binary.LittleEndian
	case "MM":
		bo = binary.BigEndian
	default:
		return 0
	}
	if bo.Uint16(t[2:4]) != 42 {
		return 0
	}
	ifd0 := int(bo.Uint32(t[4:8]))
	exifPtr := 0

	readDate := func(entryOff int) string {
		// entry: tag(2) type(2) count(4) value/offset(4)
		cnt := int(bo.Uint32(t[entryOff+4 : entryOff+8]))
		off := int(bo.Uint32(t[entryOff+8 : entryOff+12]))
		if cnt <= 0 || cnt > 32 || off < 0 || off+cnt > len(t) {
			return ""
		}
		s := strings.TrimRight(string(t[off:off+cnt]), "\x00 ")
		return strings.TrimSpace(s)
	}

	scan := func(off int, want map[uint16]bool) map[uint16]string {
		res := map[uint16]string{}
		if off <= 0 || off+2 > len(t) {
			return res
		}
		n := int(bo.Uint16(t[off : off+2]))
		if n > 512 {
			n = 512
		}
		for i := 0; i < n; i++ {
			e := off + 2 + i*12
			if e+12 > len(t) {
				break
			}
			tag := bo.Uint16(t[e : e+2])
			if tag == 0x8769 {
				exifPtr = int(bo.Uint32(t[e+8 : e+12]))
				continue
			}
			if want[tag] {
				if s := readDate(e); s != "" {
					res[tag] = s
				}
			}
		}
		return res
	}

	best := ""
	if exifPtr <= 0 {
		// IFD0 scan discovers the ExifIFD pointer; dates there are preferred.
		_ = scan(ifd0, map[uint16]bool{})
	}
	if exifPtr > 0 {
		ev := scan(exifPtr, map[uint16]bool{0x9003: true, 0x9004: true})
		if s := ev[0x9003]; s != "" {
			best = s
		} else if s := ev[0x9004]; s != "" {
			best = s
		}
	}
	if best == "" {
		iv := scan(ifd0, map[uint16]bool{0x0132: true})
		best = iv[0x0132]
	}
	if best == "" {
		return 0
	}
	tm, err := time.ParseInLocation("2006:01:02 15:04:05", best, time.Local)
	if err != nil {
		return 0
	}
	// Reject obviously bogus dates.
	if tm.Year() < 1990 || tm.After(time.Now().Add(48*time.Hour)) {
		return 0
	}
	return tm.Unix()
}
