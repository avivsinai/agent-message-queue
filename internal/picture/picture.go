// Package picture validates, stores, and authorizes image-bearing messages.
package picture

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"path"
	"path/filepath"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

const (
	MaxFileBytes    = 4 << 20
	MaxMessageBytes = 24 << 20
	MaxCount        = 6
	MaxPixels       = 40_000_000
	MaxDecodedBytes = 32 << 20
	ContextKey      = "pictures"
)

// Refusal contains only a fixed reason code and a count. Source paths, file
// names, digests, and image bytes never enter an error message.
type Refusal struct {
	Code  string
	Count int
}

func (r *Refusal) Error() string {
	return fmt.Sprintf("pictures: code=%s count=%d", r.Code, r.Count)
}

func refuse(code string, count int) error {
	if count < 1 {
		count = 1
	}
	return &Refusal{Code: code, Count: count}
}

// Picture is one fully validated source image. Validate retains its bytes so
// Store never reopens the source path.
type Picture struct {
	Bytes  []byte
	SHA256 string
	MIME   string
	Width  int
	Height int
}

// Ref is the message metadata for one stored picture. Ref is always relative
// to the canonical queue root and uses slash separators on every platform.
type Ref struct {
	Ref    string `json:"ref"`
	SHA256 string `json:"sha256"`
	MIME   string `json:"mime"`
	Width  int    `json:"width"`
	Height int    `json:"height"`

	name   string
	sender string
}

// Validate reads each source exactly once and validates the whole batch
// before Store creates any queue file. PNG/JPEG decode fully after the pixel
// cap. WebP refuses until a full decoder is available.
func Validate(sourceRoot string, paths []string) ([]Picture, error) {
	if len(paths) > MaxCount {
		return nil, refuse("count", len(paths))
	}
	pictures := make([]Picture, 0, len(paths))
	for _, source := range paths {
		data, err := readSource(sourceRoot, source)
		if err != nil {
			return nil, err
		}
		mime := http.DetectContentType(data)
		ext := ""
		switch mime {
		case "image/png":
			ext = "png"
		case "image/jpeg":
			ext = "jpg"
		default:
			return nil, refuse("type", len(paths))
		}
		if !matchingExtension(source, ext) {
			return nil, refuse("extension", len(paths))
		}
		width, height, decodedBytes, err := dimensions(mime, data)
		if err != nil {
			return nil, err
		}
		if width <= 0 || height <= 0 {
			return nil, refuse("dimensions", len(paths))
		}
		if int64(width)*int64(height) > MaxPixels {
			return nil, refuse("pixels", len(paths))
		}
		if decodedBytes > MaxDecodedBytes {
			return nil, refuse("decoded_size", len(paths))
		}
		if err := validateFullImage(mime, data, decodedBytes); err != nil {
			return nil, err
		}
		sum := sha256.Sum256(data)
		pictures = append(pictures, Picture{
			Bytes: data, SHA256: hex.EncodeToString(sum[:]), MIME: mime,
			Width: width, Height: height,
		})
	}
	return pictures, nil
}

func matchingExtension(source, storedExt string) bool {
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(source)), ".")
	if storedExt == "jpg" {
		return ext == "jpg" || ext == "jpeg"
	}
	return ext == storedExt
}

// Store writes validated pictures below the sender's remote-files directory.
// On failure it removes only files created by this call.
func Store(root *fsq.DeliveryRoot, sender, messageID string, pictures []Picture) ([]Ref, error) {
	if len(pictures) == 0 {
		return nil, nil
	}
	if err := fsq.ValidateHandle(sender); err != nil || fsq.ValidateMessageFilename(messageID+".md") != nil {
		return nil, refuse("store_identity", len(pictures))
	}
	dir := filepath.Join("agents", sender, "remote-files")
	refs := make([]Ref, 0, len(pictures))
	rollback := func(primary error) error {
		if err := removeRefs(root, refs); err != nil {
			return refuse("rollback", len(refs))
		}
		return primary
	}
	for i, picture := range pictures {
		ext := extensionForMIME(picture.MIME)
		if ext == "" || len(picture.Bytes) == 0 || len(picture.SHA256) != 64 {
			return nil, rollback(refuse("store_input", len(pictures)))
		}
		name := fmt.Sprintf("%s_%d_%s.%s", messageID, i, picture.SHA256, ext)
		ref := Ref{
			Ref: path.Join("agents", sender, "remote-files", name), SHA256: picture.SHA256,
			MIME: picture.MIME, Width: picture.Width, Height: picture.Height, name: name, sender: sender,
		}
		if _, err := root.WriteFileExclusive(dir, name, picture.Bytes, 0o600); err != nil {
			var committed *fsq.CommittedDurabilityError
			if errors.As(err, &committed) {
				refs = append(refs, ref)
			}
			return nil, rollback(refuse("store_write", len(pictures)))
		}
		refs = append(refs, ref)
	}
	if err := root.SyncDirChain(dir); err != nil {
		return nil, rollback(refuse("store_sync", len(pictures)))
	}
	return refs, nil
}

// Rollback removes only files created by Store for this send.
func Rollback(root *fsq.DeliveryRoot, refs []Ref) error {
	return removeRefs(root, refs)
}

func removeRefs(root *fsq.DeliveryRoot, refs []Ref) error {
	failed := 0
	for _, ref := range refs {
		expected := path.Join("agents", ref.sender, "remote-files", ref.name)
		if ref.name == "" || ref.sender == "" || ref.Ref != expected {
			failed++
			continue
		}
		if err := root.Remove(filepath.FromSlash(expected)); err != nil {
			failed++
		}
	}
	if failed > 0 {
		return refuse("rollback", failed)
	}
	return nil
}

func extensionForMIME(mime string) string {
	switch mime {
	case "image/png":
		return "png"
	case "image/jpeg":
		return "jpg"
	default:
		return ""
	}
}

// BodyLines returns the agent-facing references for admitted pictures.
func BodyLines(refs []Ref) string {
	var body strings.Builder
	for _, ref := range refs {
		body.WriteString("[image: ")
		body.WriteString(ref.Ref)
		body.WriteString("]\n")
	}
	return body.String()
}
