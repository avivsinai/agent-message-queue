package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
)

// Defaults for the live wake settings. A key absent from both settings files
// (the agent .wake.settings and the machine ~/.amq/wake.settings) has its
// default; the amq wake flags use the same values.
const (
	defaultWakeDebounce          = 250 * time.Millisecond
	defaultWakeReRingAfter       = 3 * time.Minute
	defaultWakePreviewLen        = 48
	defaultWakeDeferWhileInput   = true
	defaultWakeInputGuard        = false
	defaultWakeInputStaleFor     = 30 * time.Second
	defaultWakeInputQuietFor     = 1200 * time.Millisecond
	defaultWakeInputPollInterval = 200 * time.Millisecond
	defaultWakeInputMaxHold      = 15 * time.Second
	defaultWakeInterrupt         = true
	defaultWakeInterruptLabel    = "interrupt"
	defaultWakeInterruptPriority = format.PriorityUrgent
	defaultWakeInterruptCooldown = 7 * time.Second
	defaultWakeSelfUpgrade       = true
	defaultWakeHeldNotice        = true
	defaultWakeAttended          = false
)

const (
	wakeSettingsFileName        = ".wake.settings"
	wakeSettingsAppliedFileName = ".wake.settings.applied"
	wakeSettingsSchemaV1        = 1
	wakeSettingsDigestAbsent    = "absent"
	// wakeMachineSettingsDisplayPath names the machine file in messages
	// when its resolved path is not known.
	wakeMachineSettingsDisplayPath = "~/.amq/wake.settings"
)

// The layer a key's effective value comes from: the built-in default, the
// machine file, or the agent file ("file" keeps its meaning from before the
// machine layer).
const (
	wakeSettingsSourceDefault = "default"
	wakeSettingsSourceMachine = "machine"
	wakeSettingsSourceFile    = "file"
)

// wakeSettings is the policy a running wake reads per use. It is a plain
// comparable value, read and replaced only on the wake loop goroutine.
// Identity and transport inputs (handle, root, injector, retry policy) are
// not settings: they are bound into the lock and fixed for the process life.
type wakeSettings struct {
	debounce          time.Duration
	reRingAfter       time.Duration
	holdNormal        time.Duration
	holdLow           time.Duration
	previewLen        int
	bell              bool
	deferWhileInput   bool
	hookDoorbell      bool
	inputGuard        bool
	inputStaleFor     time.Duration
	inputQuietFor     time.Duration
	inputPollInterval time.Duration
	inputMaxHold      time.Duration
	interrupt         bool
	interruptLabel    string
	interruptPriority string
	interruptNotice   string
	interruptCooldown time.Duration
	injectTimeout     time.Duration
	selfUpgrade       bool
	heldNotice        bool
	attended          bool
}

func defaultWakeSettings() wakeSettings {
	return wakeSettings{
		debounce:          defaultWakeDebounce,
		reRingAfter:       defaultWakeReRingAfter,
		previewLen:        defaultWakePreviewLen,
		deferWhileInput:   defaultWakeDeferWhileInput,
		inputGuard:        defaultWakeInputGuard,
		inputStaleFor:     defaultWakeInputStaleFor,
		inputQuietFor:     defaultWakeInputQuietFor,
		inputPollInterval: defaultWakeInputPollInterval,
		inputMaxHold:      defaultWakeInputMaxHold,
		interrupt:         defaultWakeInterrupt,
		interruptLabel:    defaultWakeInterruptLabel,
		interruptPriority: defaultWakeInterruptPriority,
		interruptCooldown: defaultWakeInterruptCooldown,
		injectTimeout:     defaultInjectTimeout,
		selfUpgrade:       defaultWakeSelfUpgrade,
		heldNotice:        defaultWakeHeldNotice,
		attended:          defaultWakeAttended,
	}
}

func (s wakeSettings) holdPolicy() wakeHoldPolicy {
	return wakeHoldPolicy{normal: s.holdNormal, low: s.holdLow}
}

// validate checks the whole value and returns it normalized (priority
// lowercased; label and notice trimmed). The interrupt label and priority
// must be valid only while interrupt is on, so enabling interrupt
// re-validates them in the same step. Errors name the amq wake flag.
func (s wakeSettings) validate() (wakeSettings, error) {
	s.interruptLabel = strings.TrimSpace(s.interruptLabel)
	s.interruptPriority = strings.ToLower(strings.TrimSpace(s.interruptPriority))
	s.interruptNotice = strings.TrimSpace(s.interruptNotice)
	switch {
	case s.previewLen < 0:
		return s, errors.New("--preview-len must be >= 0")
	case s.debounce < 0:
		return s, errors.New("--debounce must be >= 0")
	case s.reRingAfter < 0:
		return s, errors.New("--re-ring-after must be >= 0")
	case s.holdNormal < 0:
		return s, errors.New("--hold-normal must be >= 0")
	case s.holdLow < 0:
		return s, errors.New("--hold-low must be >= 0")
	case s.interruptCooldown < 0:
		return s, errors.New("--interrupt-cooldown must be >= 0")
	case s.inputStaleFor < 0:
		return s, errors.New("--input-stale-for must be >= 0")
	case s.inputQuietFor < 0:
		return s, errors.New("--input-quiet-for must be >= 0")
	case s.inputPollInterval <= 0:
		return s, errors.New("--input-poll-interval must be > 0")
	case s.inputMaxHold < 0:
		return s, errors.New("--input-max-hold must be >= 0")
	case s.injectTimeout <= 0:
		return s, errors.New("--inject-timeout must be > 0")
	case s.interrupt && s.interruptLabel == "":
		return s, errors.New("interrupt-label is required when interrupt is enabled")
	case s.interrupt && s.interruptPriority == "":
		return s, errors.New("interrupt-priority is required when interrupt is enabled")
	case s.interrupt && !format.IsValidPriority(s.interruptPriority):
		return s, errors.New("--interrupt-priority must be one of: urgent, normal, low")
	}
	return s, nil
}

// wakeSettingDef is one row of the settings table. The table is the single
// definition of every live key: its JSON key in .wake.settings, its flag on
// amq wake and amq wake config, and its help text.
type wakeSettingDef struct {
	key   string
	flag  string
	usage string
	field func(*wakeSettings) any
}

var wakeSettingDefs = []wakeSettingDef{
	{"debounce", "debounce", "Debounce window for batching messages",
		func(s *wakeSettings) any { return &s.debounce }},
	{"re_ring_after", "re-ring-after", "Re-ring an undrained bridgeless Pi terminal doorbell once after this delay (0 = never)",
		func(s *wakeSettings) any { return &s.reRingAfter }},
	{"hold_normal", "hold-normal", "Hold the first doorbell for normal-priority mail up to this long (0 = no priority hold)",
		func(s *wakeSettings) any { return &s.holdNormal }},
	{"hold_low", "hold-low", "Hold the first doorbell for low-priority mail up to this long (0 = no priority hold)",
		func(s *wakeSettings) any { return &s.holdLow }},
	{"preview_len", "preview-len", "Max subject preview length",
		func(s *wakeSettings) any { return &s.previewLen }},
	{"bell", "bell", "Ring terminal bell on new messages",
		func(s *wakeSettings) any { return &s.bell }},
	{"defer_while_input", "defer-while-input", "Best-effort: defer non-interrupt injection while terminal input appears active",
		func(s *wakeSettings) any { return &s.deferWhileInput }},
	{"hook_doorbell", "hook-doorbell", "Let the harness's own background hook ring this seat; the wake types only when no hook waits",
		func(s *wakeSettings) any { return &s.hookDoorbell }},
	{"input_guard", "input-guard", "Type the doorbell only into a terminal that read no input since the wake's own write (macOS, built-in typing). Off uses the quiet window",
		func(s *wakeSettings) any { return &s.inputGuard }},
	{"input_stale_for", "input-stale-for", "Type a full doorbell after this long without another read on a guarded terminal (0 = never, at least 5m for a likely draft or hook doorbell)",
		func(s *wakeSettings) any { return &s.inputStaleFor }},
	{"input_quiet_for", "input-quiet-for", "Quiet window before deferred injection (advisory only on Linux; tty atime granularity is ~8s)",
		func(s *wakeSettings) any { return &s.inputQuietFor }},
	{"input_poll_interval", "input-poll-interval", "Polling interval while waiting for quiet terminal input",
		func(s *wakeSettings) any { return &s.inputPollInterval }},
	{"input_max_hold", "input-max-hold", "Maximum time to defer one wake injection (0 = no hold)",
		func(s *wakeSettings) any { return &s.inputMaxHold }},
	{"interrupt", "interrupt", "Enable interrupt injection for urgent interrupt messages",
		func(s *wakeSettings) any { return &s.interrupt }},
	{"interrupt_label", "interrupt-label", "Label required to trigger interrupt",
		func(s *wakeSettings) any { return &s.interruptLabel }},
	{"interrupt_priority", "interrupt-priority", "Priority required to trigger interrupt",
		func(s *wakeSettings) any { return &s.interruptPriority }},
	{"interrupt_notice", "interrupt-notice", "Custom interrupt notice (default: auto)",
		func(s *wakeSettings) any { return &s.interruptNotice }},
	{"interrupt_cooldown", "interrupt-cooldown", "Minimum time between interrupts",
		func(s *wakeSettings) any { return &s.interruptCooldown }},
	{"inject_timeout", "inject-timeout", "Timeout for one --inject-via command",
		func(s *wakeSettings) any { return &s.injectTimeout }},
	{"self_upgrade", "self-upgrade", "Allow automatic replacement by a newer installed AMQ image (false stops it live; true needs a wake started without --no-self-upgrade)",
		func(s *wakeSettings) any { return &s.selfUpgrade }},
	{"held_notice", "held-notice", "Show a desktop notification at once when a harness dialog holds the doorbell (macOS osascript, Linux notify-send)",
		func(s *wakeSettings) any { return &s.heldNotice }},
	{"attended", "attended", "A person works in this terminal: never type the doorbell; show a notice only. Applies to a wake of this release or newer; a live wake reports its applied value as attended in amq wake check --json (false with no live wake; read the setting with amq wake config)",
		func(s *wakeSettings) any { return &s.attended }},
}

// wakeRestartOnlyFlags are the amq wake flags bound into the running wake's
// identity or transport. amq wake config refuses them.
var wakeRestartOnlyFlags = []string{
	"inject-mode",
	"harness",
	"inject-via",
	"inject-arg",
	"inject-cmd",
	"interrupt-cmd",
	"retry-until",
}

func lookupWakeSettingDef(key string) (wakeSettingDef, bool) {
	for _, def := range wakeSettingDefs {
		if def.key == key {
			return def, true
		}
	}
	return wakeSettingDef{}, false
}

// wakeSettingsKeys lists the JSON keys in table order.
func wakeSettingsKeys() []string {
	keys := make([]string, 0, len(wakeSettingDefs))
	for _, def := range wakeSettingDefs {
		keys = append(keys, def.key)
	}
	return keys
}

// copyWakeSetting copies one key's value from src to dst.
func copyWakeSetting(def wakeSettingDef, dst *wakeSettings, src wakeSettings) {
	switch p := def.field(dst).(type) {
	case *time.Duration:
		*p = *def.field(&src).(*time.Duration)
	case *int:
		*p = *def.field(&src).(*int)
	case *bool:
		*p = *def.field(&src).(*bool)
	case *string:
		*p = *def.field(&src).(*string)
	}
}

// registerWakeSettingsFlags registers every settings flag on fs with its
// default and help text and returns the value the flags parse into.
func registerWakeSettingsFlags(fs *flag.FlagSet) *wakeSettings {
	values := defaultWakeSettings()
	defaults := defaultWakeSettings()
	for _, def := range wakeSettingDefs {
		switch p := def.field(&values).(type) {
		case *time.Duration:
			fs.DurationVar(p, def.flag, *def.field(&defaults).(*time.Duration), def.usage)
		case *int:
			fs.IntVar(p, def.flag, *def.field(&defaults).(*int), def.usage)
		case *bool:
			fs.BoolVar(p, def.flag, *def.field(&defaults).(*bool), def.usage)
		case *string:
			fs.StringVar(p, def.flag, *def.field(&defaults).(*string), def.usage)
		}
	}
	return &values
}

// visitedWakeSettingsKeys returns the JSON keys whose flags were set
// explicitly on fs, in table order.
func visitedWakeSettingsKeys(fs *flag.FlagSet) []string {
	var keys []string
	for _, def := range wakeSettingDefs {
		if flagWasVisited(fs, def.flag) {
			keys = append(keys, def.key)
		}
	}
	return keys
}

// changedWakeSettingsKeys lists the keys whose values differ, in table order.
func changedWakeSettingsKeys(previous, next wakeSettings) []string {
	var keys []string
	for _, def := range wakeSettingDefs {
		var a, b wakeSettings
		copyWakeSetting(def, &a, previous)
		copyWakeSetting(def, &b, next)
		if a != b {
			keys = append(keys, def.key)
		}
	}
	return keys
}

// wakeSettingsDoc is the stored form of .wake.settings: the keys an operator
// set and their values. An absent key means the default.
type wakeSettingsDoc struct {
	values  wakeSettings
	present map[string]bool
}

// set stores keys from values. A key given explicitly is always stored, even
// at its default value; only unset removes a key.
func (doc *wakeSettingsDoc) set(values wakeSettings, keys []string) {
	if doc.present == nil {
		doc.present = make(map[string]bool)
	}
	for _, key := range keys {
		def, ok := lookupWakeSettingDef(key)
		if !ok {
			continue
		}
		copyWakeSetting(def, &doc.values, values)
		doc.present[key] = true
	}
}

// unset removes key so it returns to its default.
func (doc *wakeSettingsDoc) unset(key string) error {
	if _, ok := lookupWakeSettingDef(key); !ok {
		return fmt.Errorf(
			"unknown wake setting %q (valid: %s)",
			key,
			strings.Join(wakeSettingsKeys(), ", "),
		)
	}
	delete(doc.present, key)
	return nil
}

// effective overlays the stored keys on the defaults and validates the
// result, which it returns normalized.
func (doc wakeSettingsDoc) effective() (wakeSettings, error) {
	settings := defaultWakeSettings()
	for _, def := range wakeSettingDefs {
		if doc.present[def.key] {
			copyWakeSetting(def, &settings, doc.values)
		}
	}
	return settings.validate()
}

// layerWakeSettings lays the machine doc and then the agent doc over the
// defaults, key by key: built-in < machine < agent. sources maps every key
// to the layer its value came from. The merged value is validated as a
// whole and returned normalized; on error the values and sources are those
// of the merge that was refused.
func layerWakeSettings(machine, agent wakeSettingsDoc) (wakeSettings, map[string]string, error) {
	settings := defaultWakeSettings()
	sources := make(map[string]string, len(wakeSettingDefs))
	for _, def := range wakeSettingDefs {
		sources[def.key] = wakeSettingsSourceDefault
		if machine.present[def.key] {
			copyWakeSetting(def, &settings, machine.values)
			sources[def.key] = wakeSettingsSourceMachine
		}
		if agent.present[def.key] {
			copyWakeSetting(def, &settings, agent.values)
			sources[def.key] = wakeSettingsSourceFile
		}
	}
	validated, err := settings.validate()
	return validated, sources, err
}

// encode returns the canonical file bytes: schema first, stored keys in
// table order, durations as Go duration strings.
func (doc wakeSettingsDoc) encode() ([]byte, error) {
	var buf bytes.Buffer
	fmt.Fprintf(&buf, `{"schema":%d,"settings":{`, wakeSettingsSchemaV1)
	first := true
	for _, def := range wakeSettingDefs {
		if !doc.present[def.key] {
			continue
		}
		var value any
		switch p := def.field(&doc.values).(type) {
		case *time.Duration:
			value = p.String()
		default:
			value = p
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			return nil, fmt.Errorf("encode wake setting %s: %w", def.key, err)
		}
		if !first {
			buf.WriteByte(',')
		}
		first = false
		fmt.Fprintf(&buf, "%q:", def.key)
		buf.Write(encoded)
	}
	buf.WriteString("}}\n")
	return buf.Bytes(), nil
}

// decodeWakeSettingsDoc reads the file strictly: the schema envelope first
// (a newer schema is refused before its fields are looked at), then the
// whole document with unknown fields, unknown keys, wrong types and trailing
// data refused. The caller validates the effective value.
func decodeWakeSettingsDoc(raw []byte) (wakeSettingsDoc, error) {
	var envelope struct {
		Schema *int `json:"schema"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return wakeSettingsDoc{}, fmt.Errorf("decode wake settings: %w", err)
	}
	if envelope.Schema == nil {
		return wakeSettingsDoc{}, errors.New("decode wake settings: schema is missing")
	}
	if *envelope.Schema != wakeSettingsSchemaV1 {
		return wakeSettingsDoc{}, fmt.Errorf(
			"wake settings schema %d is not supported (want %d)",
			*envelope.Schema,
			wakeSettingsSchemaV1,
		)
	}
	var file struct {
		Schema   int                        `json:"schema"`
		Settings map[string]json.RawMessage `json:"settings"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&file); err != nil {
		return wakeSettingsDoc{}, fmt.Errorf("decode wake settings: %w", err)
	}
	if _, err := decoder.Token(); err != io.EOF {
		return wakeSettingsDoc{}, errors.New("decode wake settings: trailing data after the document")
	}
	doc := wakeSettingsDoc{present: make(map[string]bool, len(file.Settings))}
	for key, value := range file.Settings {
		def, ok := lookupWakeSettingDef(key)
		if !ok {
			return wakeSettingsDoc{}, fmt.Errorf(
				"decode wake settings: unknown key %q (valid: %s)",
				key,
				strings.Join(wakeSettingsKeys(), ", "),
			)
		}
		if err := decodeWakeSetting(def, &doc.values, value); err != nil {
			return wakeSettingsDoc{}, err
		}
		doc.present[key] = true
	}
	return doc, nil
}

func decodeWakeSetting(def wakeSettingDef, dst *wakeSettings, value json.RawMessage) error {
	// Unmarshal treats null as "leave unchanged"; a stored key needs a value.
	if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
		return fmt.Errorf("decode wake setting %s: value is null", def.key)
	}
	var err error
	switch p := def.field(dst).(type) {
	case *time.Duration:
		var text string
		if err = json.Unmarshal(value, &text); err == nil {
			*p, err = time.ParseDuration(text)
		}
	case *int:
		err = json.Unmarshal(value, p)
	case *bool:
		err = json.Unmarshal(value, p)
	case *string:
		err = json.Unmarshal(value, p)
	}
	if err != nil {
		return fmt.Errorf("decode wake setting %s: %w", def.key, err)
	}
	return nil
}

// wakeSettingsDigest names one observation of a settings file (the agent
// .wake.settings or the machine file): a sha256 over the exact file bytes,
// or wakeSettingsDigestAbsent when there is no file.
func wakeSettingsDigest(raw []byte, exists bool) string {
	if !exists {
		return wakeSettingsDigestAbsent
	}
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// wakeSettingsObservation is the last read of one settings file the wake
// acted on.
// Change detection compares bytes (and the read error). A running wake's
// source may skip a read only when the file's settled version (inode, size,
// mtime and ctime) is unchanged; the bytes it then returns are the bytes it
// read last, so the comparison stays the authority.
type wakeSettingsObservation struct {
	seen    bool
	exists  bool
	raw     []byte
	readErr string
}

func observeWakeSettings(raw []byte, exists bool, readErr error) wakeSettingsObservation {
	if readErr != nil {
		return wakeSettingsObservation{seen: true, exists: exists, readErr: readErr.Error()}
	}
	return wakeSettingsObservation{seen: true, exists: exists, raw: raw}
}

func (o wakeSettingsObservation) same(other wakeSettingsObservation) bool {
	return o.seen == other.seen &&
		o.exists == other.exists &&
		o.readErr == other.readErr &&
		bytes.Equal(o.raw, other.raw)
}

func (o wakeSettingsObservation) digest() string {
	if o.readErr != "" {
		return ""
	}
	return wakeSettingsDigest(o.raw, o.exists)
}

// machineDigest is the digest the sidecar records for the machine file, ""
// when it was never read. It digests exactly what the read returned, as
// wake config does with readMachineWakeSettings, so a refused read still
// joins: it returns no bytes for a file that exists.
func (o wakeSettingsObservation) machineDigest() string {
	if !o.seen {
		return ""
	}
	return wakeSettingsDigest(o.raw, o.exists)
}

// readWakeSettingsSource reads one settings file through source. ok is false
// when there is no source or the read is no observation of the file: a
// detached agent directory, or a write that renamed the file in during the
// read; the next tick reads it settled.
func readWakeSettingsSource(source func() ([]byte, bool, error)) (observed wakeSettingsObservation, ok bool) {
	if source == nil {
		return wakeSettingsObservation{}, false
	}
	raw, exists, readErr := source()
	var unavailable *wakeSettingsSourceUnavailableError
	var snapshotChanged *wakeSnapshotReadChangedError
	if errors.As(readErr, &unavailable) || errors.As(readErr, &snapshotChanged) {
		return wakeSettingsObservation{}, false
	}
	return observeWakeSettings(raw, exists, readErr), true
}

// wakeSettingsLayerRead is one observation of a settings file, decoded: its
// stored keys, or why the observation is refused.
type wakeSettingsLayerRead struct {
	doc wakeSettingsDoc
	err error
}

func decodeWakeSettingsObservation(o wakeSettingsObservation) wakeSettingsLayerRead {
	if o.readErr != "" {
		return wakeSettingsLayerRead{err: errors.New(o.readErr)}
	}
	if !o.exists {
		return wakeSettingsLayerRead{}
	}
	doc, err := decodeWakeSettingsDoc(o.raw)
	if err != nil {
		return wakeSettingsLayerRead{err: err}
	}
	return wakeSettingsLayerRead{doc: doc}
}

// wakeSettingsLayers is what a wake's settings are made of: the last good
// doc of each file, and why each file's current observation is refused. A
// refused observation never replaces its file's last good doc. There is no
// last good doc at a start, so a file refused there is left out.
type wakeSettingsLayers struct {
	agent   wakeSettingsDoc
	machine wakeSettingsDoc
	// agentErr refuses the agent file observation: unreadable, undecodable,
	// or invalid both over the machine layer and alone.
	agentErr error
	// machineErr refuses the machine file observation: unreadable,
	// undecodable, or invalid alone over the defaults.
	machineErr error
	// machineMerge is set when the machine layer is valid alone but not
	// under the agent layer; it is left out of this merge.
	machineMerge error
	// agentOmitted is set when no agent doc holds over the machine layer:
	// the settings are the machine layer over the defaults alone.
	agentOmitted bool
}

// mergeWakeSettingsLayers resolves one observation of each file against the
// last good layers. The machine doc must be valid alone over the defaults.
// The agent doc goes over the machine layer; when that merge is invalid
// (only the interrupt keys depend on each other) and the agent doc is valid
// alone, the machine layer is left out of this merge and machineMerge says
// why. An agent doc valid in neither is refused and its last good doc stays.
func mergeWakeSettingsLayers(
	agent, machine wakeSettingsLayerRead,
	last wakeSettingsLayers,
) (wakeSettings, wakeSettingsLayers) {
	next := wakeSettingsLayers{
		agent:      last.agent,
		machine:    last.machine,
		agentErr:   agent.err,
		machineErr: machine.err,
	}
	if machine.err == nil {
		if _, err := machine.doc.effective(); err != nil {
			next.machineErr = err
		} else {
			next.machine = machine.doc
		}
	}
	if agent.err == nil {
		settings, err := next.layerAgent(agent.doc)
		if err == nil {
			next.agent = agent.doc
			return settings, next
		}
		next.agentErr = err
	}
	settings, err := next.layerAgent(next.agent)
	if err != nil {
		// The last good agent doc held only over an older machine doc; the
		// machine layer, valid alone, is what remains.
		settings, _, _ = layerWakeSettings(next.machine, wakeSettingsDoc{})
		next.agentOmitted = true
	}
	return settings, next
}

// layerAgent lays agent over the machine layer, or over the defaults alone
// when that merge is invalid, and records in machineMerge whether the
// machine layer was left out.
func (l *wakeSettingsLayers) layerAgent(agent wakeSettingsDoc) (wakeSettings, error) {
	l.machineMerge = nil
	settings, _, err := layerWakeSettings(l.machine, agent)
	if err == nil || len(l.machine.present) == 0 {
		return settings, err
	}
	alone, _, aloneErr := layerWakeSettings(wakeSettingsDoc{}, agent)
	if aloneErr != nil {
		return alone, err
	}
	l.machineMerge = fmt.Errorf("does not combine with %s: %w", wakeSettingsFileName, err)
	return alone, nil
}

// appliedStatus is the sidecar status for the two observations the layers
// were resolved from. The machine fields stay empty when the machine file
// was never read (a wake with no machine source).
func (l wakeSettingsLayers) appliedStatus(agent, machine wakeSettingsObservation) wakeSettingsAppliedStatus {
	status := wakeSettingsAppliedStatus{status: wakeSettingsStatusApplied, digest: agent.digest()}
	if l.agentErr != nil {
		status.status = wakeSettingsStatusRefused
		status.err = l.agentErr.Error()
	}
	if !machine.seen {
		return status
	}
	status.machineDigest = machine.machineDigest()
	switch {
	case l.machineErr != nil:
		status.machineStatus = wakeSettingsStatusRefused
		status.machineErr = l.machineErr.Error()
	case l.machineMerge != nil:
		status.machineStatus = wakeSettingsStatusRefused
		status.machineErr = l.machineMerge.Error()
	case !machine.exists:
		status.machineStatus = wakeSettingsStatusAbsent
	default:
		status.machineStatus = wakeSettingsStatusApplied
	}
	return status
}

// wakeSettingsSourceUnavailableError means the settings file could not be
// looked at from the canonical agent directory. The reload skips without
// recording an observation; the loop's own authority checks handle the cause.
type wakeSettingsSourceUnavailableError struct{ err error }

func (err *wakeSettingsSourceUnavailableError) Error() string { return err.err.Error() }
func (err *wakeSettingsSourceUnavailableError) Unwrap() error { return err.err }

// resolveWakeSettingsFile returns the effective settings for one read of the
// agent file alone: defaults when it is absent, else its keys over the
// defaults. The resume preflight uses it; it never reads the machine file.
func resolveWakeSettingsFile(raw []byte, exists bool, readErr error) (wakeSettings, error) {
	if readErr != nil {
		return wakeSettings{}, readErr
	}
	if !exists {
		return defaultWakeSettings(), nil
	}
	doc, err := decodeWakeSettingsDoc(raw)
	if err != nil {
		return wakeSettings{}, err
	}
	return doc.effective()
}

const (
	wakeSettingsStatusApplied = "applied"
	wakeSettingsStatusRefused = "refused"
	// The machine file does not exist: there is no machine layer to apply.
	wakeSettingsStatusAbsent = "absent"
)

// wakeSettingsAppliedStatus is what the wake reports in
// .wake.settings.applied for one observed agent file digest and one
// observed machine file digest.
type wakeSettingsAppliedStatus struct {
	heldHookOptIn   bool
	heldHookPending bool
	heldSession     string
	doorbell        wakeChannel
	inputGuard      string
	draftSensorOff  bool
	attended        bool
	status          string
	digest          string
	err             string
	machineStatus   string
	machineDigest   string
	machineErr      string
}

// wakeSettingsStartup is how a starting wake resolves its settings.
type wakeSettingsStartup struct {
	settings wakeSettings
	// layers are the docs the settings were made of and why a file was
	// left out: a refused agent file runs the machine layer over the
	// defaults, a refused machine file runs the agent file over them.
	layers          wakeSettingsLayers
	observed        wakeSettingsObservation
	machineObserved wakeSettingsObservation
	// write is the canonical file to store before the wake starts; nil means
	// no write.
	write []byte
	// unseeded is why a resume could not seed an absent file from its
	// argv settings; it runs with them in memory and the loop retries.
	unseeded error
	// seed is the canonical file an unseeded resume still has to store;
	// nil means nothing to seed.
	seed    []byte
	applied wakeSettingsAppliedStatus
}

// planWakeSettingsStartup merges a start's settings flags with one read of
// .wake.settings and one observation of the machine file. The agent file
// owns settings: explicit flags (explicit lists their keys) on a fresh start
// are a set into the file, and every other start takes the file as it is. A
// resume ignores settings flags when the file exists, because self-upgrade
// re-executes the original argv and would undo later live changes. A resume
// with no file seeds it from the flags once: an image that predates the file
// kept its settings only in argv. flags must already be validated. Every
// start lays the agent file over the machine file over the defaults.
//
// The error return refuses the start: an operator gave explicit flags and the
// agent file cannot take them. Any other refused agent file is reported in
// layers and the wake runs without it. A refused machine file never refuses
// a start: the wake runs without the machine layer.
func planWakeSettingsStartup(
	raw []byte,
	exists bool,
	readErr error,
	machine wakeSettingsObservation,
	flags wakeSettings,
	explicit []string,
	resume bool,
) (wakeSettingsStartup, error) {
	machineRead := decodeWakeSettingsObservation(machine)
	if len(explicit) == 0 || (resume && (exists || readErr != nil)) {
		plan := wakeSettingsStartup{
			observed:        observeWakeSettings(raw, exists, readErr),
			machineObserved: machine,
		}
		plan.settings, plan.layers = mergeWakeSettingsLayers(
			decodeWakeSettingsObservation(plan.observed),
			machineRead,
			wakeSettingsLayers{},
		)
		plan.applied = plan.layers.appliedStatus(plan.observed, plan.machineObserved)
		return plan, nil
	}

	if readErr != nil {
		return wakeSettingsStartup{}, readErr
	}
	var doc wakeSettingsDoc
	if exists {
		var err error
		if doc, err = decodeWakeSettingsDoc(raw); err != nil {
			return wakeSettingsStartup{}, err
		}
	}
	doc.set(flags, explicit)
	settings, layers := mergeWakeSettingsLayers(
		wakeSettingsLayerRead{doc: doc},
		machineRead,
		wakeSettingsLayers{},
	)
	if layers.agentErr != nil {
		return wakeSettingsStartup{}, layers.agentErr
	}
	encoded, err := doc.encode()
	if err != nil {
		return wakeSettingsStartup{}, err
	}
	plan := wakeSettingsStartup{
		settings:        settings,
		layers:          layers,
		observed:        observeWakeSettings(encoded, true, nil),
		machineObserved: machine,
	}
	if !exists || !bytes.Equal(raw, encoded) {
		plan.write = encoded
	}
	plan.applied = plan.layers.appliedStatus(plan.observed, plan.machineObserved)
	return plan, nil
}

// machineSettingsName names the machine file in the wake's messages.
func (cfg *wakeConfig) machineSettingsName() string {
	if cfg.machineSettingsPath != "" {
		return cfg.machineSettingsPath
	}
	return wakeMachineSettingsDisplayPath
}

// reloadSettings re-reads .wake.settings and the machine file and, when
// either file's bytes changed, lays them again and replaces cfg.settings. It
// reports whether the settings changed. A refused agent file keeps the last
// good agent layer and a refused machine file the last good machine layer;
// each is logged once per distinct observation. Hold-policy and re-ring
// changes set their scan flags. It runs only on the loop
// goroutine and is a no-op without a settings source.
func (cfg *wakeConfig) reloadSettings() bool {
	if cfg.settingsSource == nil {
		return false
	}
	_ = retryPendingWakeSettingsApplied(cfg)
	agent, agentRead := readWakeSettingsSource(cfg.settingsSource)
	machine, machineRead := readWakeSettingsSource(cfg.machineSettingsSource)
	agentChanged := agentRead && !agent.same(cfg.settingsObserved)
	machineChanged := machineRead && !machine.same(cfg.machineSettingsObserved)
	if !agentChanged && !machineChanged {
		status := cfg.inputGuard.status(cfg.settings)
		sensorOff := cfg.inputGuard.draftSensorFailed()
		if cfg.inputGuard != nil && cfg.settingsObserved.seen &&
			(status != cfg.reportedInputGuard || sensorOff != cfg.reportedDraftSensorOff) &&
			(!cfg.settingsUnseeded || cfg.settingsObserved.exists) {
			noteWakeSettingsApplied(cfg, cfg.settingsLayers.appliedStatus(cfg.settingsObserved, cfg.machineSettingsObserved))
		}
		return false
	}
	last := cfg.settingsLayers
	// An unchanged file keeps its last outcome: its last good doc, or the
	// refusal of its current observation. A refused agent observation can
	// hold over a changed machine layer (the interrupt keys depend on each
	// other), so it is decoded again when the machine file changed. An
	// accepted one keeps its last good doc: on an unseeded resume that doc
	// is the argv settings, not the absent file.
	agentLayer := wakeSettingsLayerRead{doc: last.agent, err: last.agentErr}
	if agentChanged {
		cfg.settingsObserved = agent
		// As in the settings source, only a file read without error ends
		// the seeding of an unseeded resume.
		if agent.exists && agent.readErr == "" {
			cfg.settingsUnseeded = false
		}
	}
	if agentChanged || last.agentErr != nil {
		agentLayer = decodeWakeSettingsObservation(cfg.settingsObserved)
	}
	machineLayer := wakeSettingsLayerRead{doc: last.machine, err: last.machineErr}
	if machineChanged {
		cfg.machineSettingsObserved = machine
		machineLayer = decodeWakeSettingsObservation(machine)
	}
	next, layers := mergeWakeSettingsLayers(agentLayer, machineLayer, last)
	cfg.settingsLayers = layers
	// agentTaken: this reload took the agent file, changed or newly holding
	// over the changed machine layer.
	agentTaken := layers.agentErr == nil && (agentChanged || last.agentErr != nil)
	if layers.agentErr != nil &&
		(agentChanged || last.agentErr == nil || layers.agentOmitted != last.agentOmitted) {
		outcome := "keeping current settings"
		if layers.agentOmitted {
			outcome = "running without it"
		}
		_ = writeWakeDiagnostic(
			cfg,
			"amq wake: %s refused: %v; %s\n",
			wakeSettingsFileName,
			layers.agentErr,
			outcome,
		)
	}
	if machineChanged && layers.machineErr != nil {
		_ = writeWakeDiagnostic(
			cfg,
			"amq wake: %s refused: %v; keeping the last good machine settings\n",
			cfg.machineSettingsName(),
			layers.machineErr,
		)
	}
	if layers.machineMerge != nil &&
		(last.machineMerge == nil || last.machineMerge.Error() != layers.machineMerge.Error()) {
		_ = writeWakeDiagnostic(
			cfg,
			"amq wake: %s refused: %v; running without the machine settings\n",
			cfg.machineSettingsName(),
			layers.machineMerge,
		)
	}
	// Only a file that was taken can change the settings; a refused one
	// keeps the running settings as they are.
	taken := agentTaken || (machineChanged && layers.machineErr == nil)
	var changed []string
	if taken {
		changed = changedWakeSettingsKeys(cfg.settings, next)
	}
	if len(changed) > 0 {
		if next.reRingAfter != cfg.settings.reRingAfter {
			cfg.reRingChanged = true
		}
		if cfg.settings.holdPolicy() != next.holdPolicy() {
			cfg.holdPolicyChanged = true
		}
		if next.attended != cfg.settings.attended {
			// Either direction: the cohort state belongs to the delivery the
			// old setting chose. Off to on, a parked or announced cohort would
			// stay silent for ever under the attended notice; on to off, the
			// announced-attended state would hold the doorbell back. The next
			// scan announces what waits under the new setting.
			cfg.doorbell.reset()
			cfg.attendedChanged = true
		}
		if next.attended && !cfg.settings.attended && cfg.inputDelivery.pending() && !cfg.inputDelivery.oneSubmit {
			// The seat just became attended: an owed Enter or pending payload of
			// an earlier delivery is dropped, never sent. A pending owner command
			// is the owner's own input and stays (oneSubmit).
			clearWakeInputState(cfg)
		}
		inputGuardWasEnabled := cfg.settings.inputGuard
		if next.inputGuard && !inputGuardWasEnabled && cfg.inputGuard != nil {
			// The sensor is startup-only. Enabling the guard later keeps the
			// read-based fallback until the wake restarts.
			cfg.inputGuard.draftSensorOff.Store(true)
		}
		cfg.settings = next
		if !next.inputGuard && inputGuardWasEnabled && cfg.inputGuard != nil {
			_ = cfg.inputGuard.Close()
		}
		var files []string
		if agentTaken {
			files = append(files, wakeSettingsFileName)
		}
		if machineChanged && layers.machineErr == nil && layers.machineMerge == nil {
			files = append(files, cfg.machineSettingsName())
		}
		if len(files) == 0 {
			// The machine layer was left out of this merge: the settings are
			// now the agent file over the defaults.
			files = append(files, wakeSettingsFileName)
		}
		_ = writeWakeDiagnostic(
			cfg,
			"amq wake: applied %s: %s\n",
			strings.Join(files, " and "),
			strings.Join(changed, ", "),
		)
	}
	// An unseeded resume runs its argv settings, not the absent file: no
	// status is published for the absent file until the seed lands.
	if !cfg.settingsUnseeded || cfg.settingsObserved.exists {
		noteWakeSettingsApplied(cfg, layers.appliedStatus(cfg.settingsObserved, cfg.machineSettingsObserved))
	}
	return len(changed) > 0
}

// noteWakeSettingsApplied records status in the applied sidecar, best effort:
// a failed write is logged once and retried on the next reload. It never
// rolls back or blocks the settings swap.
func noteWakeSettingsApplied(cfg *wakeConfig, status wakeSettingsAppliedStatus) {
	if cfg.recordSettingsApplied == nil {
		return
	}
	status.heldHookOptIn = cfg.heldHookSession != "" && cfg.settings.hookDoorbell
	status.heldHookPending = len(cfg.heldHookSubmitted) > 0
	status.heldSession = cfg.heldHookSession
	status.inputGuard = cfg.inputGuard.status(cfg.settings)
	status.draftSensorOff = cfg.inputGuard.draftSensorFailed()
	cfg.reportedInputGuard = status.inputGuard
	cfg.reportedDraftSensorOff = status.draftSensorOff
	status.attended = cfg.settings.attended
	status.doorbell = wakeDoorbellChannel(cfg.settings, cfg)
	pending := status
	cfg.pendingSettingsApplied = &pending
	if err := retryPendingWakeSettingsApplied(cfg); err != nil {
		_ = writeWakeDiagnostic(
			cfg,
			"amq wake: record %s: %v; retrying\n",
			wakeSettingsAppliedFileName,
			err,
		)
		return
	}
}

// The wake changes channel only after its readers can observe the decision
// for this generation. A failed publication retains the last channel.
func retryPendingWakeSettingsApplied(cfg *wakeConfig) error {
	pending := cfg.pendingSettingsApplied
	if pending == nil || cfg.recordSettingsApplied == nil {
		return nil
	}
	if err := cfg.recordSettingsApplied(*pending); err != nil {
		return err
	}
	cfg.applyPublishedChannel(pending.doorbell)
	cfg.pendingSettingsApplied = nil
	return nil
}
