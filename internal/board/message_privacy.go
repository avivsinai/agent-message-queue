package board

import (
	"path/filepath"
	"slices"
	"strings"
)

// publicRootRef hides an absolute machine-local queue root. An already opaque
// reference stays stable when a public entry is projected again.
func publicRootRef(root string) string {
	if root == "" || isOpaqueContainerID(root) || !filepath.IsAbs(root) {
		return root
	}
	return opaqueContainerRef("amq", root).ID
}

func publicMessageNamespace(namespace string) string {
	if namespace == "" || isOpaqueContainerID(namespace) {
		return namespace
	}
	if suffix, ok := strings.CutPrefix(namespace, "amq:"); ok && isOpaqueContainerID(suffix) {
		return namespace
	}
	if !filepath.IsAbs(namespace) {
		return namespace
	}
	return "amq:" + publicRootRef(namespace)
}

// publicMessageKey preserves the message ID while replacing its machine-local
// base namespace. Other ID schemes containing '#' are not interpreted as
// message keys. The raw key stays in the private snapshot for exact joins.
func publicMessageKey(key string) string {
	separator := strings.LastIndexByte(key, '#')
	if separator <= 0 || separator+1 >= len(key) {
		return key
	}
	root := key[:separator]
	if !filepath.IsAbs(root) && !isOpaqueContainerID(root) {
		return key
	}
	return publicRootRef(root) + key[separator:]
}

// PublicMessageKey returns the printable key for a stored message key.
func PublicMessageKey(key string) string { return publicMessageKey(key) }

// PublicProblems clones floor problems for a public rendering. Private checks
// retain exact request keys for incident identity and owner joins.
func PublicProblems(problems []Problem) []Problem {
	out := append([]Problem{}, problems...)
	for i := range out {
		out[i].Request = PublicMessageKey(out[i].Request)
		out[i].Account = publicAccountKey(out[i].Account)
		if out[i].unattributed && !strings.HasSuffix(out[i].Account, "#unattributed") {
			out[i].Account += "#unattributed"
		}
	}
	return out
}

// resolvePublicMessageKey accepts the legacy raw key and the public opaque
// key. An ambiguous opaque reference is refused instead of selecting a root.
func resolvePublicMessageKey(messages map[string]Message, key string) (string, bool) {
	if _, ok := messages[key]; ok {
		return key, true
	}
	match := ""
	for raw := range messages {
		if publicMessageKey(raw) != key {
			continue
		}
		if match != "" {
			return "", false
		}
		match = raw
	}
	return match, match != ""
}

// ResolvePublicMessageKey returns the exact private key for a raw or printed
// public key. Unknown and ambiguous references fail closed.
func (s Snapshot) ResolvePublicMessageKey(key string) (string, bool) {
	if _, ok := s.Messages[key]; ok {
		return key, true
	}
	if s.evidence != nil && s.evidence.publicKeys != nil {
		raw, ok := s.evidence.publicKeys[key]
		return raw, ok && raw != ""
	}
	return resolvePublicMessageKey(s.Messages, key)
}

// publicMessageKeyIndex is immutable within one evidence view. An empty value
// records an ambiguous public reference and keeps resolution fail-closed.
func publicMessageKeyIndex(messages map[string]Message) map[string]string {
	index := make(map[string]string, len(messages))
	for raw := range messages {
		public := publicMessageKey(raw)
		if _, exists := index[public]; exists {
			index[public] = ""
			continue
		}
		index[public] = raw
	}
	return index
}

// MessageForPublicKey returns private exact facts for server-side validation.
// Callers must use publicMessage before rendering the returned message.
func (s Snapshot) MessageForPublicKey(key string) (Message, bool) {
	raw, ok := s.ResolvePublicMessageKey(key)
	if !ok {
		return Message{}, false
	}
	message, ok := s.Messages[raw]
	return message, ok
}

// publicMessage hides queue locations in identity fields. Exact-thread CLI
// actions are built from private facts before this projection and route
// through the project session rather than a printed queue root.
func publicMessage(message Message) Message {
	message.Namespace = publicMessageNamespace(message.Namespace)
	message.Key = publicMessageKey(message.Key)
	message.Root = publicRootRef(message.Root)
	if message.Copies != nil {
		copies := slices.Clone(message.Copies)
		for i := range copies {
			copies[i].Root = publicRootRef(copies[i].Root)
		}
		message.Copies = copies
	}
	return message
}

func publicMessageRef(ref Ref) Ref {
	if ref.Kind == RefAMQMessage || ref.Kind == RefObligation {
		ref.ID = publicMessageKey(ref.ID)
	}
	return ref
}

func publicMessageItem(item Item) Item {
	item.Ref = publicMessageRef(item.Ref)
	if item.Thread != nil {
		thread := publicMessageRef(*item.Thread)
		item.Thread = &thread
	}
	relationsCopied := false
	for i := range item.Relations {
		ref := publicMessageRef(item.Relations[i].To)
		if ref == item.Relations[i].To {
			continue
		}
		if !relationsCopied {
			item.Relations = slices.Clone(item.Relations)
			relationsCopied = true
		}
		item.Relations[i].To = ref
	}
	return item
}

func publicMessageKeys(keys []string) []string {
	if keys == nil {
		return nil
	}
	out := make([]string, len(keys))
	for i, key := range keys {
		out[i] = publicMessageKey(key)
	}
	return out
}

func publicMessageAttachments(bindings []ModelAttachment) []ModelAttachment {
	if bindings == nil {
		return nil
	}
	out := slices.Clone(bindings)
	for i := range out {
		out[i].Unit.MessageKey = publicMessageKey(out[i].Unit.MessageKey)
	}
	return out
}

func publicMessageActions(actions []Action) []Action {
	if actions == nil {
		return nil
	}
	out := slices.Clone(actions)
	for i := range out {
		argv := out[i].Argv
		changed := false
		for j := 0; j+1 < len(argv); j++ {
			if argv[j] != "--message" {
				continue
			}
			if !changed {
				argv = slices.Clone(argv)
				changed = true
			}
			argv[j+1] = publicMessageKey(argv[j+1])
		}
		if changed {
			out[i].Argv = argv
			out[i].Command = Quote(argv)
		}
	}
	return out
}

func publicMessageCard(card *Card) {
	card.Items = slices.Clone(card.Items)
	for i := range card.Items {
		card.Items[i] = publicMessageItem(card.Items[i])
	}
	card.SourceFacts = slices.Clone(card.SourceFacts)
	for i := range card.SourceFacts {
		card.SourceFacts[i].Fact = publicMessageItem(card.SourceFacts[i].Fact)
	}
	card.Related = slices.Clone(card.Related)
	for i := range card.Related {
		card.Related[i].Ref = publicMessageRef(card.Related[i].Ref)
	}
	if card.Attachments != nil {
		card.Attachments = slices.Clone(card.Attachments)
		for i := range card.Attachments {
			card.Attachments[i].Message = publicMessage(card.Attachments[i].Message)
		}
	}
	card.ModelAttachments = publicMessageAttachments(card.ModelAttachments)
	card.Actions = publicMessageActions(card.Actions)
}

// entry.Facts must be a private copy; Catalogue obtains it from publicContainerFacts.
func publicMessageCatalogue(entry *TaskCatalogueEntry) {
	entry.Attachments = publicMessageKeys(entry.Attachments)
	entry.AdmissionAnchors = publicMessageKeys(entry.AdmissionAnchors)
	entry.ModelAttachments = publicMessageAttachments(entry.ModelAttachments)
	for i := range entry.Facts {
		entry.Facts[i].Fact = publicMessageItem(entry.Facts[i].Fact)
	}
}

func publicMessageRequest(request *Request) {
	request.Message = publicMessage(request.Message)
	if request.Settlement != nil {
		settlement := *request.Settlement
		settlement.Root = publicRootRef(settlement.Root)
		request.Settlement = &settlement
	}
	// Commands route through the project session, not a printed queue root.
	if request.ReplacedBy != nil {
		replaced := *request.ReplacedBy
		replaced.ID = publicMessageKey(replaced.ID)
		request.ReplacedBy = &replaced
	}
	request.Recipients = slices.Clone(request.Recipients)
	for i := range request.Recipients {
		request.Recipients[i].DirectReplies = publicMessageKeys(request.Recipients[i].DirectReplies)
	}
}

// publicMessageReferences runs after private message and task joins. Private
// snapshots and exact evidence keys are never rewritten.
func publicMessageReferences(model *Model) {
	model.Inbox.Items = slices.Clone(model.Inbox.Items)
	model.Inbox.Answered = slices.Clone(model.Inbox.Answered)
	model.Inbox.Decided = slices.Clone(model.Inbox.Decided)
	if model.Inbox.Older != nil {
		older := *model.Inbox.Older
		older.Owner = slices.Clone(older.Owner)
		model.Inbox.Older = &older
	}
	model.Decisions.Records = slices.Clone(model.Decisions.Records)
	model.Asks = slices.Clone(model.Asks)
	model.Orders = slices.Clone(model.Orders)
	model.Requests.Recent = slices.Clone(model.Requests.Recent)
	model.Requests.Older = slices.Clone(model.Requests.Older)
	model.Requests.Undated = slices.Clone(model.Requests.Undated)
	for i := range model.Columns {
		for j := range model.Columns[i].Cards {
			publicMessageCard(&model.Columns[i].Cards[j])
		}
	}
	rewrite := func(cards []Card) {
		for i := range cards {
			publicMessageCard(&cards[i])
		}
	}
	rewrite(model.Historical)
	rewrite(model.Forge)
	for i := range model.Inbox.Items {
		if model.Inbox.Items[i].messageKey == "" {
			model.Inbox.Items[i].messageKey = model.Inbox.Items[i].ID
		}
		model.Inbox.Items[i].ID = publicMessageKey(model.Inbox.Items[i].ID)
	}
	if model.Inbox.Older != nil {
		for i := range model.Inbox.Older.Owner {
			item := &model.Inbox.Older.Owner[i]
			if item.messageKey == "" {
				item.messageKey = item.ID
			}
			item.ID = publicMessageKey(item.ID)
		}
	}
	for i := range model.Inbox.Answered {
		model.Inbox.Answered[i].ID = publicMessageKey(model.Inbox.Answered[i].ID)
	}
	for i := range model.Inbox.Decided {
		if model.Inbox.Decided[i].messageKey == "" {
			model.Inbox.Decided[i].messageKey = model.Inbox.Decided[i].ID
		}
		model.Inbox.Decided[i].ID = publicMessageKey(model.Inbox.Decided[i].ID)
	}
	for i := range model.Decisions.Records {
		if model.Decisions.Records[i].messageKey == "" {
			model.Decisions.Records[i].messageKey = model.Decisions.Records[i].ID
		}
		model.Decisions.Records[i].ID = publicMessageKey(model.Decisions.Records[i].ID)
	}
	for i := range model.Asks {
		model.Asks[i].Key = publicMessageKey(model.Asks[i].Key)
	}
	for i := range model.Orders {
		model.Orders[i].Key = publicMessageKey(model.Orders[i].Key)
	}
	for _, requests := range [][]Request{model.Requests.Recent, model.Requests.Older, model.Requests.Undated} {
		for i := range requests {
			publicMessageRequest(&requests[i])
		}
	}
}
