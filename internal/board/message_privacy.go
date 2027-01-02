package board

import (
	"cmp"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/picture"
)

// publicRootRef hides an absolute machine-local queue root. An already opaque
// reference stays stable when a public entry is projected again.
func publicRootRef(root string, labelKey []byte) string {
	if root == "" || isOpaqueContainerID(root) || !filepath.IsAbs(root) {
		return root
	}
	return publicContainerRef(labelKey, "amq", root).ID
}

func publicMessageNamespace(namespace string, labelKey []byte) string {
	if namespace == "" || isOpaqueContainerID(namespace) {
		return namespace
	}
	if suffix, ok := strings.CutPrefix(namespace, "amq:"); ok && isOpaqueContainerID(suffix) {
		return namespace
	}
	if !filepath.IsAbs(namespace) {
		return namespace
	}
	return "amq:" + publicRootRef(namespace, labelKey)
}

// publicMessageKey preserves the message ID while replacing its machine-local
// base namespace. Other ID schemes containing '#' are not interpreted as
// message keys. The raw key stays in the private snapshot for exact joins.
func publicMessageKey(key string, labelKey []byte) string {
	separator := strings.LastIndexByte(key, '#')
	if separator <= 0 || separator+1 >= len(key) {
		return key
	}
	root := key[:separator]
	if !filepath.IsAbs(root) && !isOpaqueContainerID(root) {
		return key
	}
	return publicRootRef(root, labelKey) + key[separator:]
}

// PublicMessageKey returns the public form under this model's install key.
func (m Model) PublicMessageKey(key string) string {
	return publicMessageKey(key, m.labelKey)
}

// PublicProblems clones floor problems for a public rendering. Private checks
// retain exact request keys for incident identity and owner joins.
func PublicProblems(problems []Problem, m Model) []Problem {
	out := append([]Problem{}, problems...)
	for i := range out {
		out[i].Request = publicMessageKey(out[i].Request, m.labelKey)
		out[i].Account = publicAccountKey(m.labelKey, out[i].Account)
		if out[i].unattributed && !strings.HasSuffix(out[i].Account, "#unattributed") {
			out[i].Account += "#unattributed"
		}
	}
	return out
}

// resolvePublicMessageKey accepts the legacy raw key and the public opaque
// key. An ambiguous opaque reference is refused instead of selecting a root.
func opaquePublicMessageKey(key string) bool {
	separator := strings.LastIndexByte(key, '#')
	return separator > 0 && isOpaqueContainerID(key[:separator])
}

func legacyPublicMessageKey(key string) string {
	separator := strings.LastIndexByte(key, '#')
	if separator <= 0 || separator+1 >= len(key) {
		return key
	}
	root := key[:separator]
	if !filepath.IsAbs(root) && !isOpaqueContainerID(root) {
		return key
	}
	if isOpaqueContainerID(root) {
		return key
	}
	return opaqueContainerRef("amq", root).ID + key[separator:]
}

// PublicMessageKeyError distinguishes a retired unsalted input without
// resolving it to a private record or accepting it for an owner action.
func (s Snapshot) PublicMessageKeyError(key string) error {
	for raw := range s.Messages {
		if opaquePublicMessageKey(raw) {
			continue
		}
		legacy := legacyPublicMessageKey(raw)
		if legacy != raw && legacy == key {
			return fmt.Errorf("this ID is from an older board version; run amq-board --json to get the current one")
		}
	}
	return fmt.Errorf("message not found: %s", key)
}

func resolvePublicMessageKey(messages map[string]Message, key string, labelKey []byte) (string, bool) {
	if _, ok := messages[key]; ok && !opaquePublicMessageKey(key) {
		return key, true
	}
	match := ""
	for raw := range messages {
		if opaquePublicMessageKey(raw) || publicMessageKey(raw, labelKey) != key {
			continue
		}
		if match != "" {
			return "", false
		}
		match = raw
	}
	if match != "" {
		if _, ambiguous := messages[key]; ambiguous && opaquePublicMessageKey(key) {
			return "", false
		}
		return match, true
	}
	return "", false
}

// ResolvePublicMessageKey returns the exact private key for a raw or printed
// public key. Unknown and ambiguous references fail closed.
func (s Snapshot) ResolvePublicMessageKey(key string) (string, bool) {
	if _, ok := s.Messages[key]; ok && !opaquePublicMessageKey(key) {
		return key, true
	}
	if s.evidence != nil && s.evidence.publicKeys != nil {
		if raw, ok := s.evidence.publicKeys[key]; ok {
			return raw, raw != ""
		}
		return "", false
	}
	return resolvePublicMessageKey(s.Messages, key, s.labelKey)
}

// publicMessageKeyIndex is immutable within one evidence view. An empty value
// records an ambiguous public reference and keeps resolution fail-closed.
func publicMessageKeyIndex(messages map[string]Message, labelKey []byte) map[string]string {
	index := make(map[string]string, len(messages))
	for raw := range messages {
		if opaquePublicMessageKey(raw) {
			continue
		}
		public := publicMessageKey(raw, labelKey)
		if _, exists := index[public]; exists {
			index[public] = ""
			continue
		}
		index[public] = raw
	}
	for raw := range messages {
		if _, current := index[raw]; opaquePublicMessageKey(raw) && current {
			index[raw] = ""
		}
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
func publicMessage(message Message, labelKey []byte) Message {
	message.Body = picture.RedactBody(message.Body)
	message.Context = picture.PublicContext(message.Context)
	message.Derived = publicPictureDerived(message)
	message.Namespace = publicMessageNamespace(message.Namespace, labelKey)
	message.Key = publicMessageKey(message.Key, labelKey)
	message.Root = publicRootRef(message.Root, labelKey)
	if message.Copies != nil {
		copies := slices.Clone(message.Copies)
		for i := range copies {
			copies[i].Root = publicRootRef(copies[i].Root, labelKey)
		}
		message.Copies = copies
	}
	return message
}

func publicMessageRef(ref Ref, labelKey []byte) Ref {
	if ref.Kind == RefAMQMessage || ref.Kind == RefObligation {
		ref.ID = publicMessageKey(ref.ID, labelKey)
	}
	return ref
}

func publicMessageItem(item Item, labelKey []byte) Item {
	item.Ref = publicMessageRef(item.Ref, labelKey)
	if item.Thread != nil {
		thread := publicMessageRef(*item.Thread, labelKey)
		item.Thread = &thread
	}
	relationsCopied := false
	for i := range item.Relations {
		ref := publicMessageRef(item.Relations[i].To, labelKey)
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

func publicMessageKeys(keys []string, labelKey []byte) []string {
	if keys == nil {
		return nil
	}
	out := make([]string, len(keys))
	for i, key := range keys {
		out[i] = publicMessageKey(key, labelKey)
	}
	return out
}

func publicMessageAttachments(bindings []ModelAttachment, labelKey []byte) []ModelAttachment {
	if bindings == nil {
		return nil
	}
	out := slices.Clone(bindings)
	for i := range out {
		out[i].Unit.ID = publicEvidenceUnitID(labelKey, out[i].Unit.ID)
		out[i].Unit.MessageKey = publicMessageKey(out[i].Unit.MessageKey, labelKey)
	}
	return out
}

func publicMessageActions(actions []Action, labelKey []byte) []Action {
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
			argv[j+1] = publicMessageKey(argv[j+1], labelKey)
		}
		if changed {
			out[i].Argv = argv
			out[i].Command = Quote(argv)
		}
	}
	return out
}

func publicMessageCard(card *Card, labelKey []byte) {
	card.Items = slices.Clone(card.Items)
	for i := range card.Items {
		card.Items[i] = publicMessageItem(card.Items[i], labelKey)
	}
	card.SourceFacts = slices.Clone(card.SourceFacts)
	for i := range card.SourceFacts {
		card.SourceFacts[i].Fact = publicMessageItem(card.SourceFacts[i].Fact, labelKey)
	}
	card.Related = slices.Clone(card.Related)
	for i := range card.Related {
		card.Related[i].Ref = publicMessageRef(card.Related[i].Ref, labelKey)
	}
	if card.Attachments != nil {
		card.Attachments = slices.Clone(card.Attachments)
		for i := range card.Attachments {
			card.Attachments[i].Message = publicMessage(card.Attachments[i].Message, labelKey)
		}
	}
	card.ModelAttachments = publicMessageAttachments(card.ModelAttachments, labelKey)
	card.Actions = publicMessageActions(card.Actions, labelKey)
}

// entry.Facts must be a private copy; Catalogue obtains it from publicContainerFacts.
func publicMessageCatalogue(entry *TaskCatalogueEntry, labelKey []byte) {
	entry.Attachments = publicMessageKeys(entry.Attachments, labelKey)
	entry.AdmissionAnchors = publicMessageKeys(entry.AdmissionAnchors, labelKey)
	entry.ModelAttachments = publicMessageAttachments(entry.ModelAttachments, labelKey)
	for i := range entry.Facts {
		entry.Facts[i].Fact = publicMessageItem(entry.Facts[i].Fact, labelKey)
	}
}

func publicMessageRequest(request *Request, labelKey []byte) {
	request.Message = publicMessage(request.Message, labelKey)
	if request.Settlement != nil {
		settlement := *request.Settlement
		settlement.Root = publicRootRef(settlement.Root, labelKey)
		request.Settlement = &settlement
	}
	// Commands route through the project session, not a printed queue root.
	if request.ReplacedBy != nil {
		replaced := *request.ReplacedBy
		replaced.ID = publicMessageKey(replaced.ID, labelKey)
		request.ReplacedBy = &replaced
	}
	request.Recipients = slices.Clone(request.Recipients)
	for i := range request.Recipients {
		request.Recipients[i].DirectReplies = publicMessageKeys(request.Recipients[i].DirectReplies, labelKey)
	}
}

func publicOwnerQuestionText(model *Model, text string) string {
	text = picture.RedactBody(text)
	for _, root := range []string{model.Dir, model.BaseRoot} {
		if filepath.IsAbs(root) {
			label := projectLabel(model.Project, root)
			text = strings.ReplaceAll(text, root, label)
			// Owner item bodies arrive through teamMaskText, which can hide
			// a long folder name inside the root, so the masked root goes too.
			text = strings.ReplaceAll(text, teamMaskText(root), label)
		}
	}
	return text
}

// pageOwnerMessages gives the message cards the same folder labels as the
// item cards.
func pageOwnerMessages(model *Model, messages []OwnerMessage) []OwnerMessage {
	messages = slices.Clone(messages)
	for i := range messages {
		messages[i].Subject = publicOwnerQuestionText(model, messages[i].Subject)
		messages[i].Body = publicOwnerQuestionText(model, messages[i].Body)
	}
	return messages
}

// pageOwnerAnswered gives the Inbox page its own words for the threads of
// the answered rows, as pageOwnerItems does for the threads of the items.
func pageOwnerAnswered(model *Model, rows []AnsweredItem) []AnsweredItem {
	rows = slices.Clone(rows)
	for i := range rows {
		rows[i].body = publicOwnerQuestionText(model, rows[i].body)
		rows[i].answerNote = publicOwnerQuestionText(model, rows[i].answerNote)
		rows[i].thread = slices.Clone(rows[i].thread)
		for j := range rows[i].thread {
			rows[i].thread[j].Body = publicOwnerQuestionText(model, rows[i].thread[j].Body)
		}
	}
	return rows
}

// pageOwnerItems gives the Inbox page its own words for owner items: local
// project folders by their labels and senders without base-root words. The
// text and JSON faces keep the released text.
func pageOwnerItems(model *Model, items []OwnerItem) []OwnerItem {
	items = slices.Clone(items)
	for i := range items {
		item := &items[i]
		item.From = cmp.Or(item.pageFrom, item.From)
		item.Summary = publicOwnerQuestionText(model, item.Summary)
		item.Body = publicOwnerQuestionText(model, item.Body)
		item.Thread = slices.Clone(item.Thread)
		for j := range item.Thread {
			item.Thread[j].Body = publicOwnerQuestionText(model, item.Thread[j].Body)
		}
	}
	return items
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
			publicMessageCard(&model.Columns[i].Cards[j], model.labelKey)
		}
	}
	rewrite := func(cards []Card) {
		for i := range cards {
			publicMessageCard(&cards[i], model.labelKey)
		}
	}
	rewrite(model.Historical)
	rewrite(model.Forge)
	for i := range model.Inbox.Items {
		model.Inbox.Items[i].Summary = picture.RedactBody(model.Inbox.Items[i].Summary)
		if model.Inbox.Items[i].messageKey == "" {
			model.Inbox.Items[i].messageKey = model.Inbox.Items[i].ID
		}
		model.Inbox.Items[i].ID = publicMessageKey(model.Inbox.Items[i].ID, model.labelKey)
	}
	if model.Inbox.Older != nil {
		for i := range model.Inbox.Older.Owner {
			item := &model.Inbox.Older.Owner[i]
			if item.messageKey == "" {
				item.messageKey = item.ID
			}
			item.ID = publicMessageKey(item.ID, model.labelKey)
		}
	}
	for i := range model.Inbox.Answered {
		model.Inbox.Answered[i].Answer = picture.RedactBody(model.Inbox.Answered[i].Answer)
		model.Inbox.Answered[i].ID = publicMessageKey(model.Inbox.Answered[i].ID, model.labelKey)
	}
	for i := range model.Inbox.Decided {
		model.Inbox.Decided[i].Summary = picture.RedactBody(model.Inbox.Decided[i].Summary)
		model.Inbox.Decided[i].Replied = picture.RedactBody(model.Inbox.Decided[i].Replied)
		if model.Inbox.Decided[i].messageKey == "" {
			model.Inbox.Decided[i].messageKey = model.Inbox.Decided[i].ID
		}
		model.Inbox.Decided[i].ID = publicMessageKey(model.Inbox.Decided[i].ID, model.labelKey)
	}
	for i := range model.Decisions.Records {
		model.Decisions.Records[i].Text = picture.RedactBody(model.Decisions.Records[i].Text)
		model.Decisions.Records[i].Summary = picture.RedactBody(model.Decisions.Records[i].Summary)
		if model.Decisions.Records[i].messageKey == "" {
			model.Decisions.Records[i].messageKey = model.Decisions.Records[i].ID
		}
		model.Decisions.Records[i].ID = publicMessageKey(model.Decisions.Records[i].ID, model.labelKey)
	}
	for i := range model.Asks {
		model.Asks[i].Key = publicMessageKey(model.Asks[i].Key, model.labelKey)
	}
	for i := range model.Orders {
		model.Orders[i].Body = picture.RedactBody(model.Orders[i].Body)
		model.Orders[i].Key = publicMessageKey(model.Orders[i].Key, model.labelKey)
	}
	for _, requests := range [][]Request{model.Requests.Recent, model.Requests.Older, model.Requests.Undated} {
		for i := range requests {
			publicMessageRequest(&requests[i], model.labelKey)
		}
	}
}
