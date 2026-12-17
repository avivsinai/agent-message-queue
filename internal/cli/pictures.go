package cli

import (
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/picture"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// authorizeOutgoingBody checks every canonical destination before any
// message-domain write. Embedded sends repeat this check after their body is
// assembled; send and reply call it before zap admission as well.
func authorizeOutgoingBody(m outgoingMessage, body string) error {
	if err := picture.ValidateContext(m.context); err != nil {
		return UsageError("%v", err)
	}
	attachments := len(m.pictures) + picture.ContextCount(m.context)
	count := attachments + len(picture.References(body))
	if count == 0 {
		return nil
	}
	for _, recipient := range m.recipients {
		if err := picture.Authorize(recipient, body, attachments); err != nil {
			return UsageError("%v", err)
		}
	}
	sameRoot := m.targetHost == "" && m.targetProject == "" && m.targetSession == "" &&
		m.sourceFS != nil && m.deliveryFS != nil && os.SameFile(m.sourceFS.FileInfo(), m.deliveryFS.FileInfo())
	if !sameRoot || !legacyReferencesOnRoot(m.sourceFS.Base(), body) {
		return UsageError("pictures: code=recipient_root count=%d", count)
	}
	return nil
}

func legacyReferencesOnRoot(root, body string) bool {
	for _, ref := range picture.References(body) {
		if !ref.Absolute {
			continue
		}
		resolvedRoot, rootErr := filepath.EvalSymlinks(root)
		resolvedPath, pathErr := filepath.EvalSymlinks(ref.Path)
		rel, relErr := filepath.Rel(resolvedRoot, resolvedPath)
		if rootErr != nil || pathErr != nil || relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return false
		}
	}
	return true
}

func preparePictures(m outgoingMessage, originalKind, body string, paths []string) ([]picture.Picture, error) {
	m.pictures = make([]picture.Picture, len(paths))
	if len(paths) == 0 {
		return nil, authorizeOutgoingBody(m, body)
	}
	allowed := len(m.recipients) == 1 && m.recipients[0] == thread.HumanHandle &&
		(m.kind == format.KindQuestion || (m.kind == format.KindAnswer && originalKind == format.KindQuestion)) &&
		m.targetHost == "" && m.targetProject == "" && m.targetSession == "" &&
		os.SameFile(m.sourceFS.FileInfo(), m.deliveryFS.FileInfo())
	if !allowed {
		return nil, UsageError("pictures: code=owner_question count=%d", len(paths))
	}
	if err := authorizeOutgoingBody(m, body); err != nil {
		return nil, err
	}
	workingDirectory, err := os.Getwd()
	if err != nil {
		return nil, UsageError("pictures: code=source_root count=%d", len(paths))
	}
	pictures, err := picture.Validate(workingDirectory, paths)
	if err != nil {
		return nil, UsageError("%v", err)
	}
	phoneID, err := format.NewMessageID(time.Now())
	if err != nil {
		return nil, err
	}
	if err := picture.ValidatePhoneBody(phoneID, m.subject, m.context, body, pictures); err != nil {
		return nil, UsageError("%v; released phone readers limit question text to 3500 bytes", err)
	}
	return pictures, nil
}
