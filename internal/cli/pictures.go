package cli

import (
	"os"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/picture"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// authorizeOutgoingBody checks every canonical destination before any
// message-domain write. Embedded sends repeat this check after their body is
// assembled; send and reply call it before zap admission as well.
func authorizeOutgoingBody(m outgoingMessage, body string) error {
	for _, recipient := range m.recipients {
		root := m.deliveryFS
		if m.targetHost != "" {
			root = nil
		}
		attachments := len(m.pictures) + picture.ContextCount(m.context)
		if err := picture.Authorize(root, recipient, body, attachments); err != nil {
			return UsageError("%v", err)
		}
	}
	return nil
}

func preparePictures(m outgoingMessage, originalKind, body string, paths []string) ([]picture.Picture, error) {
	m.pictures = make([]picture.Picture, len(paths))
	if err := authorizeOutgoingBody(m, body); err != nil {
		return nil, err
	}
	if len(paths) == 0 {
		return nil, nil
	}
	allowed := len(m.recipients) == 1 && m.recipients[0] == thread.HumanHandle &&
		(m.kind == format.KindQuestion || originalKind == format.KindQuestion) &&
		m.targetHost == "" && m.targetProject == "" && m.targetSession == "" &&
		os.SameFile(m.sourceFS.FileInfo(), m.deliveryFS.FileInfo())
	if !allowed {
		return nil, UsageError("pictures: code=owner_question count=%d", len(paths))
	}
	workingDirectory, err := os.Getwd()
	if err != nil {
		return nil, UsageError("pictures: code=source_root count=%d", len(paths))
	}
	pictures, err := picture.Validate(workingDirectory, paths)
	if err != nil {
		return nil, UsageError("%v", err)
	}
	return pictures, nil
}
