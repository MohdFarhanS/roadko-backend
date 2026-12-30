package storage

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image/gif"
	"image/jpeg"
	"image/png"
	"net/http"

	"github.com/google/uuid"
	"golang.org/x/image/webp"

	"github.com/roadko/roadko-backend/internal/domain"
)

const (
	// MaxImageBytes enforces RoadKo's 5 MiB per-file upload limit.
	MaxImageBytes = domain.MaxAttachmentSizeBytes
	// MaxImageWidth caps decoded image width to prevent decompression bombs.
	MaxImageWidth = 8192
	// MaxImageHeight caps decoded image height to prevent decompression bombs.
	MaxImageHeight = 8192
	// MaxTotalPixels caps total pixels (width * height) per frame to 16.7 MP.
	MaxTotalPixels int64 = 4096 * 4096
	// MaxGIFFrames caps animated GIF frames to prevent memory amplification attacks.
	MaxGIFFrames = 200
)

var (
	ErrEmptyImage              = errors.New("image file is empty")
	ErrImageTooLarge           = errors.New("image exceeds maximum allowed size of 5 MB")
	ErrInvalidImageType        = errors.New("unsupported or invalid image format; allowed formats are JPEG, PNG, WebP, and GIF")
	ErrCorruptImage            = errors.New("image content is corrupted or cannot be decoded")
	ErrImageDimensionsExceeded = errors.New("image dimensions exceed maximum allowed limits")
)

// ValidatedImage contains sanitized image bytes verified from actual content magic bytes and full decoding.
type ValidatedImage struct {
	Data        []byte
	ContentType string
	Extension   string
	Width       int
	Height      int
}

// ValidateAndSanitizeImage inspects raw bytes (never trusting client Content-Type or filename),
// enforces the 5 MiB size limit, verifies magic bytes, enforces pixel-flood dimension bounds,
// decodes the full image, and re-encodes JPEG/PNG/GIF to strip metadata and trailing polyglot bytes.
func ValidateAndSanitizeImage(raw []byte) (ValidatedImage, error) {
	if len(raw) == 0 {
		return ValidatedImage{}, ErrEmptyImage
	}
	if len(raw) > MaxImageBytes {
		return ValidatedImage{}, ErrImageTooLarge
	}

	mimeType, ext, ok := detectAllowedImageType(raw)
	if !ok {
		return ValidatedImage{}, ErrInvalidImageType
	}

	switch mimeType {
	case "image/jpeg":
		return validateAndSanitizeJPEG(raw, mimeType, ext)
	case "image/png":
		return validateAndSanitizePNG(raw, mimeType, ext)
	case "image/gif":
		return validateAndSanitizeGIF(raw, mimeType, ext)
	case "image/webp":
		return validateWebP(raw, mimeType, ext)
	default:
		return ValidatedImage{}, ErrInvalidImageType
	}
}

// GenerateObjectKey creates a tenant-scoped, non-guessable UUID object key without reusing client filenames.
func GenerateObjectKey(workspaceID uuid.UUID, ext string) string {
	return fmt.Sprintf("workspaces/%s/%s.%s", workspaceID.String(), uuid.NewString(), ext)
}

func detectAllowedImageType(raw []byte) (mimeType, ext string, ok bool) {
	detected := http.DetectContentType(raw)

	switch {
	case len(raw) >= 3 && raw[0] == 0xFF && raw[1] == 0xD8 && raw[2] == 0xFF && detected == "image/jpeg":
		return "image/jpeg", "jpg", true
	case len(raw) >= 8 && bytes.Equal(raw[:8], []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A}) && detected == "image/png":
		return "image/png", "png", true
	case len(raw) >= 6 && (bytes.Equal(raw[:6], []byte("GIF87a")) || bytes.Equal(raw[:6], []byte("GIF89a"))) && detected == "image/gif":
		return "image/gif", "gif", true
	case len(raw) >= 12 && bytes.Equal(raw[:4], []byte("RIFF")) && bytes.Equal(raw[8:12], []byte("WEBP")) && detected == "image/webp":
		return "image/webp", "webp", true
	default:
		return "", "", false
	}
}

func checkDimensions(width, height int) error {
	if width <= 0 || height <= 0 {
		return ErrCorruptImage
	}
	if width > MaxImageWidth || height > MaxImageHeight {
		return ErrImageDimensionsExceeded
	}
	if int64(width)*int64(height) > MaxTotalPixels {
		return ErrImageDimensionsExceeded
	}
	return nil
}

func validateAndSanitizeJPEG(raw []byte, mimeType, ext string) (ValidatedImage, error) {
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return ValidatedImage{}, ErrCorruptImage
	}
	if err := checkDimensions(cfg.Width, cfg.Height); err != nil {
		return ValidatedImage{}, err
	}

	img, err := jpeg.Decode(bytes.NewReader(raw))
	if err != nil {
		return ValidatedImage{}, ErrCorruptImage
	}

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 88}); err != nil {
		return ValidatedImage{}, ErrCorruptImage
	}
	if buf.Len() > MaxImageBytes {
		buf.Reset()
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 75}); err != nil {
			return ValidatedImage{}, ErrCorruptImage
		}
		if buf.Len() > MaxImageBytes {
			return ValidatedImage{}, ErrImageTooLarge
		}
	}

	return ValidatedImage{
		Data:        buf.Bytes(),
		ContentType: mimeType,
		Extension:   ext,
		Width:       cfg.Width,
		Height:      cfg.Height,
	}, nil
}

func validateAndSanitizePNG(raw []byte, mimeType, ext string) (ValidatedImage, error) {
	cfg, err := png.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return ValidatedImage{}, ErrCorruptImage
	}
	if err := checkDimensions(cfg.Width, cfg.Height); err != nil {
		return ValidatedImage{}, err
	}

	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		return ValidatedImage{}, ErrCorruptImage
	}

	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestCompression}
	if err := enc.Encode(&buf, img); err != nil {
		return ValidatedImage{}, ErrCorruptImage
	}
	if buf.Len() > MaxImageBytes {
		return ValidatedImage{}, ErrImageTooLarge
	}

	return ValidatedImage{
		Data:        buf.Bytes(),
		ContentType: mimeType,
		Extension:   ext,
		Width:       cfg.Width,
		Height:      cfg.Height,
	}, nil
}

func validateAndSanitizeGIF(raw []byte, mimeType, ext string) (ValidatedImage, error) {
	cfg, err := gif.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return ValidatedImage{}, ErrCorruptImage
	}
	if err := checkDimensions(cfg.Width, cfg.Height); err != nil {
		return ValidatedImage{}, err
	}

	decoded, err := gif.DecodeAll(bytes.NewReader(raw))
	if err != nil || len(decoded.Image) == 0 {
		return ValidatedImage{}, ErrCorruptImage
	}
	if len(decoded.Image) > MaxGIFFrames {
		return ValidatedImage{}, ErrImageDimensionsExceeded
	}
	var totalPixels int64
	for _, frame := range decoded.Image {
		b := frame.Bounds()
		totalPixels += int64(b.Dx()) * int64(b.Dy())
		if totalPixels > MaxTotalPixels*4 {
			return ValidatedImage{}, ErrImageDimensionsExceeded
		}
	}

	var buf bytes.Buffer
	if err := gif.EncodeAll(&buf, decoded); err != nil {
		return ValidatedImage{}, ErrCorruptImage
	}
	if buf.Len() > MaxImageBytes {
		return ValidatedImage{}, ErrImageTooLarge
	}

	return ValidatedImage{
		Data:        buf.Bytes(),
		ContentType: mimeType,
		Extension:   ext,
		Width:       cfg.Width,
		Height:      cfg.Height,
	}, nil
}

func validateWebP(raw []byte, mimeType, ext string) (ValidatedImage, error) {
	if len(raw) < 16 {
		return ValidatedImage{}, ErrCorruptImage
	}

	// Enforce exact RIFF container length to reject trailing polyglot payloads.
	riffSize := int64(binary.LittleEndian.Uint32(raw[4:8]))
	expectedLen := riffSize + 8
	actualLen := int64(len(raw))
	if expectedLen != actualLen && expectedLen+1 != actualLen {
		return ValidatedImage{}, ErrCorruptImage
	}

	cfg, err := webp.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return ValidatedImage{}, ErrCorruptImage
	}
	if err := checkDimensions(cfg.Width, cfg.Height); err != nil {
		return ValidatedImage{}, err
	}

	if _, err := webp.Decode(bytes.NewReader(raw)); err != nil {
		return ValidatedImage{}, ErrCorruptImage
	}

	copied := make([]byte, len(raw))
	copy(copied, raw)
	return ValidatedImage{
		Data:        copied,
		ContentType: mimeType,
		Extension:   ext,
		Width:       cfg.Width,
		Height:      cfg.Height,
	}, nil
}
