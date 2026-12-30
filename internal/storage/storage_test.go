package storage_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/roadko/roadko-backend/internal/storage"
)

// Minimal valid 1x1 lossless WebP (VP8L) image.
const validWebPBase64 = "UklGRh4AAABXRUJQVlA4TBEAAAAvAAAAAAfQ//73v/+BiOh/AAA="

func makeSamplePNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 194, G: 65, B: 12, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func makeSampleJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 20, G: 19, B: 18, A: 255})
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	return buf.Bytes()
}

func makeSampleGIF(t *testing.T, w, h int) []byte {
	t.Helper()
	pal := color.Palette{color.RGBA{R: 247, G: 246, B: 242, A: 255}, color.RGBA{R: 194, G: 65, B: 12, A: 255}}
	img := image.NewPaletted(image.Rect(0, 0, w, h), pal)
	img.SetColorIndex(0, 0, 1)
	var buf bytes.Buffer
	if err := gif.Encode(&buf, img, nil); err != nil {
		t.Fatalf("encode gif: %v", err)
	}
	return buf.Bytes()
}

func makeSampleWebP(t *testing.T) []byte {
	t.Helper()
	data, err := base64.StdEncoding.DecodeString(validWebPBase64)
	if err != nil {
		t.Fatalf("decode sample webp: %v", err)
	}
	return data
}

func TestValidateAndSanitizeImage_AllowedFormats(t *testing.T) {
	cases := []struct {
		name        string
		data        []byte
		wantMIME    string
		wantExt     string
		wantW       int
		wantH       int
	}{
		{name: "PNG", data: makeSamplePNG(t, 4, 3), wantMIME: "image/png", wantExt: "png", wantW: 4, wantH: 3},
		{name: "JPEG", data: makeSampleJPEG(t, 5, 4), wantMIME: "image/jpeg", wantExt: "jpg", wantW: 5, wantH: 4},
		{name: "GIF", data: makeSampleGIF(t, 3, 2), wantMIME: "image/gif", wantExt: "gif", wantW: 3, wantH: 2},
		{name: "WebP", data: makeSampleWebP(t), wantMIME: "image/webp", wantExt: "webp", wantW: 1, wantH: 1},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := storage.ValidateAndSanitizeImage(tc.data)
			if err != nil {
				t.Fatalf("ValidateAndSanitizeImage(%s): %v", tc.name, err)
			}
			if got.ContentType != tc.wantMIME || got.Extension != tc.wantExt {
				t.Fatalf("unexpected mime/ext: got %s/%s want %s/%s", got.ContentType, got.Extension, tc.wantMIME, tc.wantExt)
			}
			if got.Width != tc.wantW || got.Height != tc.wantH {
				t.Fatalf("unexpected dimensions: got %dx%d want %dx%d", got.Width, got.Height, tc.wantW, tc.wantH)
			}
			if len(got.Data) == 0 {
				t.Fatal("expected non-empty sanitized bytes")
			}
		})
	}
}

func TestValidateAndSanitizeImage_StripsTrailingPolyglotAndRejectsSpoofedFiles(t *testing.T) {
	// 1. HTML/SVG/JS masquerading as .png
	spoofed := []byte("<html><script>alert('xss')</script></html>")
	if _, err := storage.ValidateAndSanitizeImage(spoofed); !errors.Is(err, storage.ErrInvalidImageType) {
		t.Fatalf("expected ErrInvalidImageType for HTML payload, got %v", err)
	}

	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"></svg>`)
	if _, err := storage.ValidateAndSanitizeImage(svg); !errors.Is(err, storage.ErrInvalidImageType) {
		t.Fatalf("expected ErrInvalidImageType for SVG payload, got %v", err)
	}

	// 2. Spoofed PNG magic bytes followed by garbage
	fakePNG := append([]byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A}, []byte("not-a-real-png-chunk")...)
	if _, err := storage.ValidateAndSanitizeImage(fakePNG); !errors.Is(err, storage.ErrCorruptImage) {
		t.Fatalf("expected ErrCorruptImage for fake PNG header, got %v", err)
	}

	// 3. Valid PNG with trailing script bytes appended -> re-encoding must strip the trailing payload!
	polyglotPNG := append(makeSamplePNG(t, 4, 4), []byte("<script>pwn()</script>")...)
	clean, err := storage.ValidateAndSanitizeImage(polyglotPNG)
	if err != nil {
		t.Fatalf("expected re-encoded PNG to succeed, got %v", err)
	}
	if bytes.Contains(clean.Data, []byte("<script>")) {
		t.Fatal("re-encoded PNG still contained trailing script bytes")
	}

	// 4. WebP with trailing polyglot bytes must be rejected by RIFF length check.
	polyglotWebP := append(makeSampleWebP(t), []byte("<script>pwn()</script>")...)
	if _, err := storage.ValidateAndSanitizeImage(polyglotWebP); !errors.Is(err, storage.ErrCorruptImage) {
		t.Fatalf("expected ErrCorruptImage for WebP with trailing payload, got %v", err)
	}

	// 5. Empty and > 5 MiB rejections
	if _, err := storage.ValidateAndSanitizeImage(nil); !errors.Is(err, storage.ErrEmptyImage) {
		t.Fatalf("expected ErrEmptyImage, got %v", err)
	}
	oversized := make([]byte, storage.MaxImageBytes+1)
	if _, err := storage.ValidateAndSanitizeImage(oversized); !errors.Is(err, storage.ErrImageTooLarge) {
		t.Fatalf("expected ErrImageTooLarge, got %v", err)
	}
}

func TestGenerateObjectKey_UsesUUIDWithoutClientFilename(t *testing.T) {
	wsID := uuid.New()
	k1 := storage.GenerateObjectKey(wsID, "png")
	k2 := storage.GenerateObjectKey(wsID, "png")
	if k1 == k2 {
		t.Fatalf("expected unique random keys, got %q", k1)
	}
	if !strings.HasPrefix(k1, "workspaces/"+wsID.String()+"/") || !strings.HasSuffix(k1, ".png") {
		t.Fatalf("unexpected key shape: %q", k1)
	}
}

func TestLocalStore_PutDeleteAndTraversalGuard(t *testing.T) {
	dir := t.TempDir()
	store, err := storage.NewLocalStore(dir, "http://localhost:8080/uploads")
	if err != nil {
		t.Fatalf("NewLocalStore: %v", err)
	}

	pngBytes := makeSamplePNG(t, 2, 2)
	key := storage.GenerateObjectKey(uuid.New(), "png")
	pubURL, err := store.PutObject(context.Background(), key, pngBytes, "image/png")
	if err != nil {
		t.Fatalf("PutObject: %v", err)
	}
	if pubURL != "http://localhost:8080/uploads/"+key {
		t.Fatalf("unexpected public URL: %q", pubURL)
	}

	diskPath := filepath.Join(dir, filepath.FromSlash(key))
	gotBytes, err := os.ReadFile(diskPath)
	if err != nil {
		t.Fatalf("read written file: %v", err)
	}
	if !bytes.Equal(gotBytes, pngBytes) {
		t.Fatal("written file content mismatch")
	}

	if err := store.DeleteObject(context.Background(), key); err != nil {
		t.Fatalf("DeleteObject: %v", err)
	}
	if _, err := os.Stat(diskPath); !os.IsNotExist(err) {
		t.Fatalf("expected file removed, stat err=%v", err)
	}

	// Path traversal attempt must be rejected.
	if _, err := store.PutObject(context.Background(), "../escape.png", pngBytes, "image/png"); err == nil {
		t.Fatal("expected path traversal key to be rejected")
	}
}

func TestR2Store_PutAndDeleteObjectAgainstMockS3Endpoint(t *testing.T) {
	var putPath, putContentType, putCacheControl, putAuth string
	var putBody []byte
	var deletedPath string

	mockR2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPut:
			putPath = r.URL.Path
			putContentType = r.Header.Get("Content-Type")
			putCacheControl = r.Header.Get("Cache-Control")
			putAuth = r.Header.Get("Authorization")
			putBody, _ = io.ReadAll(r.Body)
			w.Header().Set("ETag", `"abc123"`)
			w.WriteHeader(http.StatusOK)
		case http.MethodDelete:
			deletedPath = r.URL.Path
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer mockR2.Close()

	store, err := storage.NewR2Store(context.Background(), storage.R2Config{
		AccountID:       "acct_test",
		AccessKeyID:     "r2_test_key",
		SecretAccessKey: "r2_test_secret",
		BucketName:      "roadko-media",
		PublicBaseURL:   "https://cdn.roadko.com",
		Endpoint:        mockR2.URL,
		HTTPClient:      mockR2.Client(),
	})
	if err != nil {
		t.Fatalf("NewR2Store: %v", err)
	}

	pngBytes := makeSamplePNG(t, 2, 2)
	key := storage.GenerateObjectKey(uuid.New(), "png")
	pubURL, err := store.PutObject(context.Background(), key, pngBytes, "image/png")
	if err != nil {
		t.Fatalf("R2 PutObject: %v", err)
	}
	if pubURL != "https://cdn.roadko.com/"+key {
		t.Fatalf("unexpected R2 public URL: %q", pubURL)
	}
	if putPath != "/roadko-media/"+key {
		t.Fatalf("unexpected S3 path: %q", putPath)
	}
	if putContentType != "image/png" {
		t.Fatalf("unexpected Content-Type: %q", putContentType)
	}
	if !strings.Contains(putCacheControl, "immutable") {
		t.Fatalf("expected immutable Cache-Control, got %q", putCacheControl)
	}
	if !strings.HasPrefix(putAuth, "AWS4-HMAC-SHA256") || !strings.Contains(putAuth, "/auto/s3/aws4_request") {
		t.Fatalf("expected AWS SigV4 auth header with auto region, got %q", putAuth)
	}
	if !bytes.Equal(putBody, pngBytes) {
		t.Fatal("uploaded R2 body mismatch")
	}

	if err := store.DeleteObject(context.Background(), key); err != nil {
		t.Fatalf("R2 DeleteObject: %v", err)
	}
	if deletedPath != "/roadko-media/"+key {
		t.Fatalf("unexpected DELETE path: %q", deletedPath)
	}
}
