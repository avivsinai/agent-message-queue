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
		if scope.session == "" && scope.root == canonical.root {
			scope.session = canonical.session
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

func (event modelEvent) hasRetainedScope(retained map[modelTaskKey]bool) bool {
	if retained[event.taskKey()] {
		return true
	}
	for key := range retained {
		if key.task != event.task && (event.fixOf == "" || key.task != event.fixOf) {
			continue
		}
		// A fix review belongs to its own task, but the original delivery's
		// scope is what keeps its late evidence in the cohort.
		key.task = event.task
		if event.hasTaskScope(key) {
			return true
		}
	}
	return false
}

func (event modelEvent) hasTaskScope(key modelTaskKey) bool {
	if event.namespace != key.namespace || event.task != key.task {
		return false
	}
	scopes := event.scopes
	if len(scopes) == 0 {
		scopes = []modelEventScope{{root: event.root}}
	}
	for _, scope := range scopes {
		if scope.root != key.root {
			continue
		}
		if scope.session != "" && key.session != "" && scope.session != key.session {
			continue
		}
		return true
	}
	return false
}
