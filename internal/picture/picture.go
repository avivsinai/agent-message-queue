// Package picture validates, stores, and authorizes image-bearing messages.
package picture

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

const (
	MaxFileBytes      = 4 << 20
	MaxMessageBytes   = 24 << 20
	MaxCount          = 6
	MaxPixels         = 40_000_000
	MaxDecodedBytes   = 32 << 20
	MaxPhoneBodyBytes = 3500
	ContextKey        = "pictures"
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

	name    string
	staging string
	mailbox string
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

func makeRefs(messageID string, pictures []Picture) ([]Ref, error) {
	if err := fsq.ValidateMessageFilename(messageID + ".md"); err != nil {
		return nil, refuse("store_identity", len(pictures))
	}
	refs := make([]Ref, 0, len(pictures))
	for i, picture := range pictures {
		ext := extensionForMIME(picture.MIME)
		if ext == "" || len(picture.Bytes) == 0 || len(picture.SHA256) != 64 {
			return nil, refuse("store_input", len(pictures))
		}
		name := fmt.Sprintf("%s_%d_%s.%s", messageID, i, picture.SHA256, ext)
		refs = append(refs, Ref{
			Ref: path.Join("agents", thread.HumanHandle, "remote-files", name), SHA256: picture.SHA256,
			MIME: picture.MIME, Width: picture.Width, Height: picture.Height, name: name, staging: ".incoming-" + name, mailbox: thread.HumanHandle,
		})
	}
	return refs, nil
}

// Store stages validated pictures below the owner's remote-files directory.
// Publish moves them to their referenced names after inbox commit. Released
// cleanup ignores staging and cannot remove published files through the
// sender's mailbox. On failure Store removes only files created by this call.
func Store(root *fsq.DeliveryRoot, sender, messageID string, pictures []Picture) ([]Ref, error) {
	if len(pictures) == 0 {
		return nil, nil
	}
	if err := fsq.ValidateHandle(sender); err != nil {
		return nil, refuse("store_identity", len(pictures))
	}
	refs, err := makeRefs(messageID, pictures)
	if err != nil {
		return nil, err
	}
	dir := filepath.Join("agents", thread.HumanHandle, "remote-files")
	written := make([]Ref, 0, len(refs))
	rollback := func(primary error) error {
		if err := removeRefs(root, written); err != nil {
			return refuse("rollback", len(written))
		}
		return primary
	}
	for i, ref := range refs {
		if _, err := root.WriteFileExclusive(dir, ref.staging, pictures[i].Bytes, 0o600); err != nil {
			var committed *fsq.CommittedDurabilityError
			if errors.As(err, &committed) {
				written = append(written, ref)
			}
			return nil, rollback(refuse("store_write", len(pictures)))
		}
		written = append(written, ref)
	}
	if err := root.SyncDirChain(dir); err != nil {
		return nil, rollback(refuse("store_sync", len(pictures)))
	}
	return refs, nil
}

// Publish moves staged pictures into their referenced names after inbox
// commit. Released history cleanup ignores the dot-prefixed staging names.
func Publish(root *fsq.DeliveryRoot, refs []Ref) error {
	for _, ref := range refs {
		finalPath, stagingPath, ok := refPaths(ref)
		if !ok {
			return refuse("publish", len(refs))
		}
		if err := root.RenameNoReplace(stagingPath, finalPath); err != nil {
			return refuse("publish", len(refs))
		}
	}
	if err := root.SyncDirChain(filepath.Join("agents", thread.HumanHandle, "remote-files")); err != nil {
		return refuse("publish", len(refs))
	}
	return nil
}

// ValidatePhoneBody enforces the released phone reader's body limit before
// Store creates a queue file. The body includes every generated picture line.
func ValidatePhoneBody(messageID, subject string, context map[string]any, body string, pictures []Picture) error {
	refs, err := makeRefs(messageID, pictures)
	if err != nil {
		return err
	}
	size := releasedPhoneTextBytes(subject, context, AppendBody(body, refs))
	if size > MaxPhoneBodyBytes {
		return refuse("phone_text", size)
	}
	return nil
}

// releasedPhoneTextBytes bounds the unredacted question text built by the
// released phone mirror. With a decision, the whole text must fit or that
// reader drops the answer buttons.
// SHORTCUT: the 480-byte label reserve can refuse about 450 bytes more than
// main needs with a short label. Use exact sizing when the label is known at
// send time.
func releasedPhoneTextBytes(subject string, context map[string]any, body string) int {
	body = strings.TrimSpace(body)
	decision, ok, err := format.ParseDecision(context)
	if err != nil || !ok {
		return len(body)
	}
	// A 120-code-point label can use four bytes per code point. "decided:"
	// is longer than "asks:". The two pairs of newlines surround the body.
	size := 4*120 + len(" decided:") + 2 + len(body) + 2 + len("Options:\n")
	if subject != "" {
		size += 1 + len(subject)
	}
	for i, option := range decision.Options {
		size += len(fmt.Sprintf("%d. %s", i+1, option.Label))
		if option.Summary != "" {
			size += 2 + len(option.Summary)
		}
		size++
	}
	if decision.Recommended != "" {
		size += len("Recommended: \n") + len(decision.Recommended)
	}
	if decision.Why != "" {
		size += len("Why: \n") + len(decision.Why)
	}
	// Sixty-four bytes bound either deadline form and its newline.
	return size + 64 + len("Reply in this thread with a number or option label.")
}

// AppendBody appends generated picture references to a message body.
func AppendBody(body string, refs []Ref) string {
	if body != "" {
		if !strings.HasSuffix(body, "\n") {
			body += "\n"
		}
		body += "\n"
	}
	return body + BodyLines(refs)
}

// Rollback removes only files created by Store for this send.
func Rollback(root *fsq.DeliveryRoot, refs []Ref) error {
	return removeRefs(root, refs)
}

func refPaths(ref Ref) (finalPath, stagingPath string, ok bool) {
	finalPath = path.Join("agents", ref.mailbox, "remote-files", ref.name)
	stagingPath = path.Join("agents", ref.mailbox, "remote-files", ref.staging)
	ok = ref.name != "" && ref.staging == ".incoming-"+ref.name && ref.mailbox == thread.HumanHandle && ref.Ref == finalPath
	return finalPath, stagingPath, ok
}

func removeRefs(root *fsq.DeliveryRoot, refs []Ref) error {
	failed := 0
	for _, ref := range refs {
		finalPath, stagingPath, ok := refPaths(ref)
		if !ok {
			failed++
			continue
		}
		for _, name := range []string{stagingPath, finalPath} {
			if err := root.Remove(filepath.FromSlash(name)); err != nil && !errors.Is(err, os.ErrNotExist) {
				failed++
			}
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
