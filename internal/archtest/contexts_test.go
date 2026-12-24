package archtest

import (
	"slices"
	"strings"
	"testing"
)

const contextsDoc = "docs/adr-bounded-contexts.md"

// boundedContext places packages below the entry layer. Any package may import
// the published ones, within the layer rules. Only the same context and its
// own programs may import the private ones. Programs are entry-layer packages,
// and each of those is a program of at least one context.
type boundedContext struct {
	name      string
	programs  string
	published string
	private   string
}

// boundedContexts is the only list of packages by context. The meaning of each
// context is in docs/adr-bounded-contexts.md. A package is published only when
// another context needs it.
var boundedContexts = []boundedContext{
	{
		name:      "Messaging",
		programs:  `cmd/amq internal/cli`,
		published: layerMembers["bus"],
	},
	{
		name:      "Workspace",
		published: `internal/workspace`,
	},
	{
		name:     "Host services",
		programs: `internal/cli`,
		published: `
			internal/desktopnotice internal/loginservice internal/procgroup internal/selfupgrade
			internal/semver internal/update`,
	},
	{
		name:     "Seat launch",
		programs: `internal/cli`,
		published: `
			internal/harness internal/harnessidentity internal/hookfile internal/launch
			internal/sessionguard launchapi`,
		private: `
			internal/codexlaunch internal/launch/adoption internal/seatstatus internal/terminalrelay`,
	},
	{
		name:     "Wake and keepalive",
		programs: `internal/cli cmd/amq-keepalive`,
		published: `
			internal/dialogguard internal/keepalive/registry internal/notificationattempt
			internal/wakecmd internal/wakelock internal/writerlock`,
		private: `
			internal/keepalive/adapter internal/keepalive/amq internal/keepalive/app
			internal/keepalive/hookinstall internal/keepalive/launchd internal/keepalive/supervisor
			internal/wakemutation`,
	},
	{
		name:     "Remote control",
		programs: `cmd/amq-remote cmd/amq-owner-sign`,
		published: `
			internal/claudepeer internal/remote/binding internal/remote/buzzevent
			internal/remote/claude internal/remote/closedroot internal/remote/codex internal/remote/dialog
			internal/remote/mailboxsetup internal/remote/mailprompt internal/remote/manifest
			internal/remote/pi internal/remote/turn`,
		private: `
			internal/relay internal/relayurl internal/remote/activity internal/remote/amqio
			internal/remote/bodykey internal/remote/buzzdirect internal/remote/buzzio
			internal/remote/buzzop internal/remote/buzzwire internal/remote/core
			internal/remote/ipc internal/remote/jcs internal/remote/linkcontract
			internal/remote/linkio internal/remote/machineagent internal/remote/machinecred
			internal/remote/mailbox internal/remote/mirror internal/remote/outbox
			internal/remote/protocol internal/remote/registry internal/remote/requests
			internal/remote/sender internal/remote/sharestate`,
	},
	{
		name:      "Host bridge",
		programs:  `cmd/amq-bridge`,
		published: `internal/bridge internal/bridge/xferv3 internal/commanddial`,
		private:   `internal/bridge/xferv3/internal/canon`,
	},
	{
		name:      "Host move",
		programs:  `cmd/amq-zap`,
		published: `internal/zapfence internal/zapgate`,
		private: `
			internal/zapprocess internal/zapslot internal/zapstate internal/zaptx
			internal/zapwire internal/zapworktree`,
	},
	{
		name:     "Action policy",
		programs: `internal/cli`,
		published: `
			internal/actiongate internal/gate internal/gateconfig internal/gatefacts
			internal/gatelog internal/passkey internal/permlearn`,
	},
	{
		name:      "Owner instructions",
		programs:  `internal/cli`,
		published: `internal/displayid internal/instruction internal/ownerproof internal/picture`,
	},
	{
		name:      "Usage",
		programs:  `cmd/amq-board`,
		published: `usage usage/edge usage/taskcost`,
		private:   `internal/usagecache usage/collect`,
	},
	{
		name:     "Chat watch",
		programs: `cmd/amq-chatwatch`,
		private:  `internal/chatwatch`,
	},
	{
		name:      "ACP companion",
		programs:  `cmd/amq-acp`,
		published: `internal/acp/acpwire`,
		private:   `internal/acp internal/acp/host`,
	},
	{
		name:      "Board",
		programs:  `cmd/amq-board cmd/amq-board/internal/dirwatch`,
		published: `internal/boardcontract`,
		private:   `internal/board internal/board/source internal/board/usage`,
	},
	{
		name:      "Dispatch and team",
		programs:  `internal/cli`,
		published: `internal/dispatch internal/reviewaudit internal/team`,
	},
	{
		name:     "Swarm bridge",
		programs: `internal/cli`,
		private:  `internal/swarm`,
	},
}

type importEdge struct{ from, to string }

// contextExceptions are imports of a private package that exist today although
// the border is right. Each one names what would remove it.
var contextExceptions = map[importEdge]string{
	{"internal/launch", "internal/zaptx"}:                  "launch asks whether a transfer still owns the root; the pause gate should answer that",
	{"internal/zapprocess", "internal/remote/ipc"}:         "the writer check needs only the endpoint's socket path",
	{"internal/launch/adoption", "internal/remote/mirror"}: "adoption needs only the fold that finds the last finished turn of a transcript",
	{"cmd/amq-remote", "internal/keepalive/supervisor"}:    "up reuses only the restart backoff, which is not a keepalive concept",
}

// TestContextsImportOnlyPublishedPackages keeps each package below the entry
// layer in one bounded context, each program in at least one, and each
// context's private packages behind its border. The layer tests check the
// direction of the same imports.
func TestContextsImportOnlyPublishedPackages(t *testing.T) {
	graph := loadImportGraph(t)
	placed := map[string]bool{}
	for _, layer := range []string{"bus", "runtime", "workspace", "factory"} {
		for _, pkg := range strings.Fields(layerMembers[layer]) {
			placed[pkg] = true
		}
	}

	entry := strings.Fields(layerMembers["entry"])
	contextOf := map[string]*boundedContext{}
	private := map[string]bool{}
	program := map[string]bool{}
	for i := range boundedContexts {
		c := &boundedContexts[i]
		for _, pkg := range strings.Fields(c.published + " " + c.private) {
			if previous := contextOf[pkg]; previous != nil {
				t.Errorf("%s is listed twice, in %q and %q; a package belongs to one context (%s)", pkg, previous.name, c.name, contextsDoc)
			}
			if !placed[pkg] {
				t.Errorf("context %q lists %s, which is in no layer below the entry layer", c.name, pkg)
			}
			contextOf[pkg] = c
		}
		for _, pkg := range strings.Fields(c.private) {
			private[pkg] = true
		}
		for _, pkg := range strings.Fields(c.programs) {
			if !slices.Contains(entry, pkg) {
				t.Errorf("context %q lists %s as a program, but it is not in the entry layer: list it as a published or private package of its context (%s)", c.name, pkg, contextsDoc)
			}
			program[pkg] = true
		}
	}

	used := map[importEdge]bool{}
	for _, path := range graph.packages() {
		from := strings.TrimPrefix(path, module+"/")
		if placed[from] && contextOf[from] == nil {
			t.Errorf("%s has no context: add it to one in boundedContexts, private unless another context needs it (%s)", from, contextsDoc)
		}
		if (slices.Contains(entry, from) || strings.HasPrefix(from, "cmd/")) && !program[from] {
			t.Errorf("%s is a program of no context: add it to the programs of its context in boundedContexts, and a new companion also to the context map (%s)", from, contextsDoc)
		}
		if slices.Contains(strings.Fields(layerMembers["support"]), from) {
			continue
		}
		imports := slices.Clone(graph.deps[path])
		slices.Sort(imports)
		for _, dep := range slices.Compact(imports) {
			to := strings.TrimPrefix(dep, module+"/")
			owner := contextOf[to]
			if !private[to] || contextOf[from] == owner || slices.Contains(strings.Fields(owner.programs), from) {
				continue
			}
			edge := importEdge{from, to}
			if contextExceptions[edge] != "" {
				used[edge] = true
				continue
			}
			t.Errorf("%s (%s) imports %s, a private package of context %q: use a package that %q publishes (%s) or its command; the rules are in %s",
				from, contextLabel(from, contextOf[from]), to, owner.name, owner.name, publishedLabel(owner), contextsDoc)
		}
	}
	for edge := range contextExceptions {
		if !used[edge] {
			t.Errorf("the exception %s -> %s is not needed any more: remove it from contextExceptions", edge.from, edge.to)
		}
	}
}

// contextLabel names the context of a package, or the contexts that an entry
// package is a program of.
func contextLabel(pkg string, context *boundedContext) string {
	if context != nil {
		return `context "` + context.name + `"`
	}
	var names []string
	for _, c := range boundedContexts {
		if slices.Contains(strings.Fields(c.programs), pkg) {
			names = append(names, c.name)
		}
	}
	if len(names) == 0 {
		return "a program of no context"
	}
	return "program of " + strings.Join(names, ", ")
}

func publishedLabel(c *boundedContext) string {
	if published := strings.Fields(c.published); len(published) > 0 {
		return strings.Join(published, ", ")
	}
	return "none today"
}
