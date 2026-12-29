package adapter

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
)

type CommandRunner interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
}

type ExecRunner struct{}

func (ExecRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, name, args...).CombinedOutput()
}

type Ghostty struct {
	Runner CommandRunner
}

const ghosttyTerminalTargetPrefix = "ghostty:terminal:"

func (Ghostty) Name() string {
	return "ghostty"
}

// Capability declares the full-strength TTY seat on delivery and session:
// the adapter submits the payload (text + Enter) into an exact existing
// terminal surface with no human in the loop. Activation is None because
// Inject types into a pinned terminal id WITHOUT raising/focusing it
// (`activate`/`AXRaise` are banned in adapter scripts); it does not claim to
// bring the surface to the foreground.
func (Ghostty) Capability() Capability {
	return Capability{
		Activation:    ActivationNone,
		Delivery:      DeliverySubmitted,
		Session:       SessionExistingExact,
		RequiresHuman: false,
	}
}

func (Ghostty) NormalizeTarget(target string) (string, error) {
	id, err := parseGhosttyTerminalTarget(target)
	if err != nil {
		return "", err
	}
	return ghosttyTerminalTargetPrefix + id, nil
}

func (g Ghostty) Discover(ctx context.Context) (string, error) {
	if err := requireDarwin(); err != nil {
		return "", err
	}
	out, err := g.runner().Run(ctx, "osascript", "-l", "JavaScript", "-e", ghosttyReadScript, "discover")
	if err != nil {
		return "", fmt.Errorf("discover Ghostty terminal: %w: %s", err, strings.TrimSpace(string(out)))
	}
	id := strings.TrimSpace(string(out))
	if id == "false" {
		return "", errors.New("discover Ghostty terminal: Ghostty is not running")
	}
	if id == "" {
		return "", errors.New("discover Ghostty terminal: empty terminal id")
	}
	return g.NormalizeTarget(ghosttyTerminalTargetPrefix + id)
}

func (g Ghostty) Probe(ctx context.Context, target string) error {
	if err := requireDarwin(); err != nil {
		return err
	}
	id, err := parseGhosttyTerminalTarget(target)
	if err != nil {
		return err
	}
	out, err := g.runner().Run(ctx, "osascript", "-l", "JavaScript", "-e", ghosttyReadScript, "probe", id)
	if err != nil {
		if strings.Contains(string(out), "no Ghostty terminal with id:") {
			return fmt.Errorf("%w: probe Ghostty target %q: %v: %s", ErrTargetNotFound, target, err, strings.TrimSpace(string(out)))
		}
		return fmt.Errorf("probe Ghostty target %q: %w: %s", target, err, strings.TrimSpace(string(out)))
	}
	if strings.TrimSpace(string(out)) == "false" {
		return fmt.Errorf("%w: Ghostty is not running", ErrTargetNotFound)
	}
	return nil
}

func (g Ghostty) Inject(ctx context.Context, target string, payload string) error {
	if err := requireDarwin(); err != nil {
		return err
	}
	id, err := parseGhosttyTerminalTarget(target)
	if err != nil {
		return err
	}
	payload = sanitizePayloadForSubmit(payload)
	out, err := g.runner().Run(ctx, "osascript", "-e", ghosttyInjectTextScript, id, payload)
	if err != nil {
		return fmt.Errorf("inject text into Ghostty target %q: %w: %s", target, err, strings.TrimSpace(string(out)))
	}
	out, err = g.runner().Run(ctx, "osascript", "-e", ghosttyInjectSubmitScript, id)
	if err != nil {
		return fmt.Errorf("%w: submit Ghostty target %q: %v: %s", ErrInjectUncertain, target, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (g Ghostty) runner() CommandRunner {
	if g.Runner != nil {
		return g.Runner
	}
	return ExecRunner{}
}

func requireDarwin() error {
	if runtime.GOOS != "darwin" {
		return fmt.Errorf("ghostty adapter requires macOS, got %s", runtime.GOOS)
	}
	return nil
}

func parseGhosttyTerminalTarget(target string) (string, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		return "", errors.New("ghostty adapter target is required")
	}
	id, ok := strings.CutPrefix(target, ghosttyTerminalTargetPrefix)
	if !ok {
		return "", fmt.Errorf("unsupported Ghostty target %q; reattach required: run reattach --adapter ghostty to register a terminal-id target", target)
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return "", errors.New("ghostty terminal target is missing an id")
	}
	return strings.ToUpper(id), nil
}

func sanitizePayloadForSubmit(payload string) string {
	return strings.TrimRight(payload, "\r\n")
}

// ghosttyReadScript addresses Apple events to one verified running process.
// AppleScript by name can start Ghostty after a separate process-list check if
// the app quits between the check and dispatch. The generation check also
// rejects a response from a replacement process that reused the same PID.
// Probe uses one filtered Count event: a partial index walk cannot prove
// that a terminal is absent while the terminal list changes.
const ghosttyReadScript = `
ObjC.import('AppKit');
function four(code) {
  return Array.from(code).reduce((value, ch) => value * 256 + ch.charCodeAt(0), 0);
}
function specifier(want, form, selected, parent) {
  const desc = $.NSAppleEventDescriptor;
  const spec = desc.recordDescriptor;
  spec.setDescriptorForKeyword(desc.descriptorWithTypeCode(four(want)), four('want'));
  spec.setDescriptorForKeyword(desc.descriptorWithEnumCode(four(form)), four('form'));
  spec.setDescriptorForKeyword(selected, four('seld'));
  spec.setDescriptorForKeyword(parent, four('from'));
  return spec.coerceToDescriptorType(four('obj '));
}
function property(code, parent) {
  return specifier('prop', 'prop', $.NSAppleEventDescriptor.descriptorWithTypeCode(four(code)), parent);
}
function idEquals(value) {
  const desc = $.NSAppleEventDescriptor;
  const examined = desc.descriptorWithDescriptorTypeBytesLength(four('exmn'), null, 0);
  const test = desc.recordDescriptor;
  test.setDescriptorForKeyword(desc.descriptorWithEnumCode(four('=   ')), four('relo'));
  test.setDescriptorForKeyword(property('ID  ', examined), four('obj1'));
  test.setDescriptorForKeyword(desc.descriptorWithString(value), four('obj2'));
  return test.coerceToDescriptorType(four('cmpd'));
}
function identity() {
  const apps = $.NSRunningApplication.runningApplicationsWithBundleIdentifier('com.mitchellh.ghostty');
  if (Number(apps.count) === 0) return null;
  if (Number(apps.count) !== 1) throw Error('Ghostty process is ambiguous');
  const app = apps.objectAtIndex(0);
  const pid = Number(app.processIdentifier);
  const started = Number(app.launchDate.timeIntervalSince1970);
  if (!(pid > 0 && started > 0)) throw Error('Ghostty process generation unavailable');
  return {pid: pid, started: started};
}
function requireSameIdentity(before) {
  const after = identity();
  if (!after || after.pid !== before.pid || after.started !== before.started)
    throw Error('Ghostty process generation changed');
}
function read(target, spec, operation) {
  const desc = $.NSAppleEventDescriptor;
  const event = desc.appleEventWithEventClassEventIDTargetDescriptorReturnIDTransactionID(
    four('core'), four(operation || 'getd'), target, -1, 0);
  if (operation === 'cnte') {
    event.setParamDescriptorForKeyword(desc.descriptorWithTypeCode(four(spec.kind)), four('kocl'));
    event.setParamDescriptorForKeyword(spec.filter || desc.nullDescriptor, four('----'));
  } else {
    event.setParamDescriptorForKeyword(spec, four('----'));
  }
  const error = Ref();
  const reply = event.sendEventWithOptionsTimeoutError(3, 4, error);
  if (!reply || reply.isNil()) throw Error('Ghostty read failed');
  const errn = reply.paramDescriptorForKeyword(four('errn'));
  if (errn && !errn.isNil() && Number(errn.int32Value) !== 0)
    throw Error('Ghostty read failed with Apple event error ' + Number(errn.int32Value));
  const value = reply.paramDescriptorForKeyword(four('----'));
  if (!value || value.isNil()) throw Error('Ghostty read returned no value');
  return value;
}
function run(argv) {
  const before = identity();
  if (!before) return 'false';
  const desc = $.NSAppleEventDescriptor;
  const target = desc.descriptorWithProcessIdentifier(before.pid);
  if (argv[0] === 'discover') {
    const root = desc.nullDescriptor;
    const window = property('GFWn', root);
    const tab = property('GWsT', window);
    const terminal = property('GTfT', tab);
    const value = read(target, property('ID  ', terminal));
    requireSameIdentity(before);
    return ObjC.unwrap(value.stringValue);
  }
  if (argv[0] === 'probe') {
    const wanted = String(argv[1]).toUpperCase();
    const filter = specifier('Gtrm', 'test', idEquals(wanted), desc.nullDescriptor);
    const countValue = read(target, {kind: 'cobj', filter: filter}, 'cnte');
    requireSameIdentity(before);
    const matches = Number(countValue.int32Value);
    if (matches === 1) return 'ok';
    if (matches === 0) throw Error('no Ghostty terminal with id: ' + wanted);
    throw Error('ambiguous Ghostty terminal id: ' + wanted);
  }
  throw Error('unknown Ghostty read operation');
}
`

const ghosttyInjectTextScript = `
on run argv
	set targetID to item 1 of argv
	set payload to item 2 of argv
	tell application "Ghostty"
		set matches to terminals whose id is targetID
		set matchCount to count of matches
		if matchCount is 0 then error "no Ghostty terminal with id: " & targetID
		if matchCount is greater than 1 then error "ambiguous Ghostty terminal id: " & targetID
		set targetTerminal to item 1 of matches
		input text payload to targetTerminal
	end tell
end run
`

const ghosttyInjectSubmitScript = `
on run argv
	set targetID to item 1 of argv
	tell application "Ghostty"
		set matches to terminals whose id is targetID
		set matchCount to count of matches
		if matchCount is 0 then error "no Ghostty terminal with id: " & targetID
		if matchCount is greater than 1 then error "ambiguous Ghostty terminal id: " & targetID
		set targetTerminal to item 1 of matches
		send key "enter" to targetTerminal
	end tell
end run
`
