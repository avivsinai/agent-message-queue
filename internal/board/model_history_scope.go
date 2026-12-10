package board

// modelEventScope identifies one physical session copy of a message. Root is
// the session root. Session also disambiguates copied records that share a
// root; real source copies carry both fields.
type modelEventScope struct {
	root    string
	session string
}

// modelTaskKey keeps equal task IDs in different native sessions separate.
// Namespace remains part of the key because base roots are independent even
// when malformed evidence reuses a physical root value.
type modelTaskKey struct {
	namespace string
	root      string
	session   string
	task      string
}

func modelMessageRoot(message Message) string {
	if message.Root != "" {
		return message.Root
	}
	if message.Session != "" {
		return message.Session
	}
	return message.Namespace
}

func modelMessageSession(message Message) string {
	if message.Session != "" {
		return message.Session
	}
	if message.Root != "" && message.Root != message.Namespace {
		return message.Root
	}
	return ""
}

func modelMessageScopes(message Message) []modelEventScope {
	canonical := modelEventScope{root: modelMessageRoot(message), session: modelMessageSession(message)}
	scopes := []modelEventScope{canonical}
	seen := map[modelEventScope]bool{canonical: true}
	for _, copy := range message.Copies {
		scope := modelEventScope{root: copy.Root, session: copy.Session}
		if scope.root == "" {
			scope.root = scope.session
		}
		if scope.root == "" {
			scope.root = canonical.root
		}
		if seen[scope] {
			continue
		}
		seen[scope] = true
		scopes = append(scopes, scope)
	}
	return scopes
}

func (event modelEvent) taskKey() modelTaskKey {
	return event.keyForTask(event.task)
}

func (event modelEvent) keyForTask(task string) modelTaskKey {
	scope := modelEventScope{root: event.root}
	if len(event.scopes) > 0 {
		scope = event.scopes[0]
	}
	if scope.root == "" {
		scope.root = event.namespace
	}
	return modelTaskKey{namespace: event.namespace, root: scope.root, session: scope.session, task: task}
}
