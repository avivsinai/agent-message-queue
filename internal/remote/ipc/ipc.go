// Package ipc is the local carrier between the amq-remote CLI and the
// endpoint process: bounded, LF-framed JSON records over an owner-only Unix
// domain socket. Ordinary connections carry one request and one response.
// A consented capture connection carries its metadata probe and one content
// frame, so consent never moves to a replacement channel.
package ipc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/remote/core"
	"github.com/avivsinai/agent-message-queue/internal/remote/protocol"
	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
)

// MaxRecordBytes bounds one IPC record; commands are already bounded by the
// protocol, and replies carry at most one bounded result.
const MaxRecordBytes = 1024 * 1024

// responseRecordBytes carries one complete protocol snapshot in its outer
// Response envelope. Command admission, Activity and link keep separate caps.
const responseRecordBytes = protocol.MaxRecordBytes + protocol.MaxRecordOverhead

// callReadDeadline bounds a client's wait for the endpoint's response. It
// protects the SHORT verbs (submit, status, cancel, sessions, doctor) from a
// wedged endpoint. A wait request adds its own server-side timeout on top of
// this, or opts out of a client deadline entirely; see Call.
// A test shortens it to prove the wait path does not inherit it.
var callReadDeadline = 30 * time.Second

// LocalHost is the authenticated source recorded for commands that arrive
// over the local socket: the OS user owning the socket.
const LocalHost = core.LocalHost

// Request is one IPC record from a client.
type Request struct {
	// Command is an ordinary protocol command, or nil when Wait is set.
	Command *protocol.Command `json:"command,omitempty"`
	// Wait blocks for a request to reach a terminal or uncertain state.
	Wait *WaitRequest `json:"wait,omitempty"`
	// NativeSession, when set, requires the command's target to be attached
	// to exactly this native session; any other session refuses with
	// unshared before the endpoint sees the command, and a submit stays
	// bound to it until its handoff. Local-only: the native identity never
	// enters the session wire schema.
	NativeSession string `json:"native_session,omitempty"`
	// Native asks which native session a target is attached to, so a local
	// sharing choice can pin it. Local-only, like NativeSession.
	Native *NativeQuery `json:"native,omitempty"`
	// Register attaches one more adapter to the running endpoint, the way
	// startup attaches manifest entries, and persists it for restarts.
	// Local-only: `amq-remote attach --self` sends it for the session the
	// owner is typing in.
	Register *RegisterRequest `json:"register,omitempty"`
	// Link calls a linked server's tools (operation link.v1). Local-only:
	// the endpoint's own link carries it, with the device key that never
	// leaves the endpoint.
	Link *LinkRequest `json:"link.v1,omitempty"`
	// Features asks which features the endpoint serves. An endpoint that
	// predates the question answers it as a request with no operation.
	Features bool `json:"features,omitempty"`
	// Activity streams the native activity of one running request. Local-only
	// and read-only: see ActivityRequest.
	Activity *ActivityRequest `json:"activity,omitempty"`
	// Release ends one uncertain request failed with released_by_owner, so
	// its target admits new work. Local-only: it is the owner's action on
	// the machine and never enters the command wire.
	Release *ReleaseRequest `json:"release,omitempty"`
	// Prompt reports one prompt of a session to the attachment its locator
	// names and asks for the text of the granted request whose stub raised
	// it. Local-only: a session's prompt hook sends it.
	Prompt *PromptRequest `json:"prompt,omitempty"`
}

// PromptRequest is a session hook's report of one prompt: the attachment
// instance its locator named, the native session, the permission mode the
// harness gave the hook, the id of a granted stub when the prompt is one,
// and how long the hook still waits.
// The prompt carries exact native input for an opted-in owner terminal. Its
// bytes, source identity, observed time and body digest are separate facts;
// none changes the granted-stub reply contract.
type PromptRequest struct {
	TargetID         string `json:"target_id"`
	Instance         string `json:"instance"`
	NativeSession    string `json:"native_session"`
	Harness          string `json:"harness,omitempty"`
	Mode             string `json:"mode"`
	Words            string `json:"words,omitempty"`
	EventID          string `json:"event_id,omitempty"`
	ObservedAt       string `json:"observed_at,omitempty"`
	SourceBodySHA256 string `json:"source_body_sha256,omitempty"`
	CaptureProbe     bool   `json:"capture_probe,omitempty"`
	StubID           string `json:"stub_id,omitempty"`
	WaitMS           int    `json:"wait_ms,omitempty"`
}

// PromptReply carries the text of the granted request, or nothing. Capture is
// true only after a metadata-only probe proves the enabled exact terminal
// binding and consents to one content frame on the same connection.
type PromptReply struct {
	Text          string `json:"text,omitempty"`
	Capture       bool   `json:"capture,omitempty"`
	CaptureStatus string `json:"capture_status,omitempty"`
}

// PromptHandler answers a prompt report. serve supplies it; without one the
// endpoint refuses the report.
type PromptHandler func(PromptRequest) PromptReply

// ReleaseRequest names the uncertain request to release.
type ReleaseRequest struct {
	RequestRef string `json:"request_ref"`
}

// ActivityRequest asks for the native activity of one request while it runs:
// streamed text, tool calls and plan updates of the target's attached
// session, as ACP session update objects. It is the one operation whose
// connection carries many response records: each record's Reply is one
// update, the stream ends with EOF once the request is terminal or uncertain,
// and an error record ends it with a refusal. Nothing on it can submit,
// cancel or answer anything.
type ActivityRequest struct {
	RequestRef string `json:"request_ref"`
}

// ActivityHandler serves an activity stream. send writes one update record
// and fails once the client is gone; ctx ends when the client closes the
// connection or the endpoint stops. native is the request's native pin, or ""
// when the request carries none.
type ActivityHandler func(ctx context.Context, req ActivityRequest, native string, send func(json.RawMessage) error) error

// LinkRequest is one link.v1 operation: list the server's tools, call one,
// or read a call's state. WaitMS bounds how long the endpoint waits for the
// server; the client's read deadline is that wait plus slack.
type LinkRequest struct {
	Name           string          `json:"name,omitempty"`
	Op             string          `json:"op"` // tools, call, call_get, held, page, page_result
	CallID         string          `json:"call_id,omitempty"`
	Tool           string          `json:"tool,omitempty"`
	Arguments      json.RawMessage `json:"arguments,omitempty"`
	IdempotencyKey string          `json:"idempotency_key,omitempty"`
	// Binding names the calling session's native binding. The endpoint
	// sends it only while that binding belongs to this link's shares.
	Binding string `json:"binding,omitempty"`
	WaitMS  int64  `json:"wait_ms,omitempty"`
	// Page asks the endpoint for one of its local pages, register or
	// confirm (ConfirmID names the held task). Token names a page for
	// page_result. No operation carries an assertion: only the endpoint's own
	// page takes one.
	Page      string `json:"page,omitempty"`
	ConfirmID string `json:"confirm_id,omitempty"`
	Token     string `json:"token,omitempty"`
}

// LinkHandler serves link.v1 for the endpoint's links.
type LinkHandler func(ctx context.Context, req LinkRequest) (json.RawMessage, error)

// LinkRecordBytes bounds one complete link.v1 record, envelope included: a
// tool result as large as a link frame (4 MiB) plus room for the envelope.
// Every other operation keeps MaxRecordBytes, checked after the read: the
// server reads any record up to this bound before it knows the operation.
// The socket is the owner's alone (0600), so that larger read is the owner's
// own cost.
const LinkRecordBytes = 4<<20 + 64*1024

// PromptRecordBytes admits 1 MiB of decoded interactive words even when JSON
// escaping expands every byte to a six-byte control escape. Every other
// operation keeps MaxRecordBytes.
const PromptRecordBytes = 6<<20 + 64*1024

// linkSlack is added to a link.v1 wait for the client's read deadline.
const linkSlack = 10 * time.Second

// RegisterRequest names one adapter by kind, target and config, exactly as
// a manifest entry does.
type RegisterRequest struct {
	Kind   string          `json:"kind"`
	Target string          `json:"target"`
	Config json.RawMessage `json:"config,omitempty"`
	// Epoch is accepted only for kind fake, as in the manifest.
	Epoch string `json:"epoch,omitempty"`
}

// Registrar attaches one adapter and returns its session. serve supplies it;
// without one the endpoint refuses Register.
type Registrar func(RegisterRequest) (protocol.Session, error)

// NativeQuery names the target whose native session is asked for.
type NativeQuery struct {
	TargetID string `json:"target_id"`
}

// NativeReply is the reply to a NativeQuery.
type NativeReply struct {
	NativeSession string `json:"native_session"`
}

// WaitRequest is the local-only wait operation.
type WaitRequest struct {
	RequestRef string `json:"request_ref"`
	TimeoutMS  int64  `json:"timeout_ms"`
	// AfterRevision, when set, also ends the wait once the request's
	// revision is past it, so a follower sees each pending interaction.
	// Absent keeps the terminal or uncertain wait. Local-only.
	AfterRevision *int64 `json:"after_revision,omitempty"`
}

// Response is one IPC record from the endpoint.
type Response struct {
	Reply json.RawMessage `json:"reply,omitempty"`
	Error *ErrorBody      `json:"error,omitempty"`
	// TimedOut is set when a wait ended without a terminal state.
	TimedOut bool `json:"timed_out,omitempty"`
}

// ErrorBody carries a typed refusal across the socket.
type ErrorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Features is the endpoint's answer to a features request.
type Features struct {
	// Link: this endpoint serves links and keeps a manifest's links block.
	Link bool `json:"link"`
	// Version is the endpoint's own version; empty from an endpoint that
	// does not report it.
	Version     string              `json:"version,omitempty"`
	SelfUpgrade *selfupgrade.Status `json:"self_upgrade,omitempty"`
}

// EndpointFeatures asks the endpoint at stateDir which features it serves.
// An endpoint that predates the question reports none; no endpoint at all is
// ok=false.
func EndpointFeatures(stateDir string) (f Features, ok bool, err error) {
	resp, err := Call(stateDir, Request{Features: true})
	if err != nil {
		var r *protocol.Refusal
		if errors.As(err, &r) && r.Code == protocol.CodeEndpointUnreachable {
			return Features{}, false, nil
		}
		return Features{}, false, err
	}
	if resp.Error != nil {
		return Features{}, true, nil // an older endpoint: it knows no features
	}
	err = json.Unmarshal(resp.Reply, &f)
	return f, true, err
}

// ErrSocketPathTooLong is returned by Listen when the computed socket path
// would exceed the Unix sun_path limit, which would cause bind to fail with
// a bare EINVAL. The limit is platform-specific: maxUnixSocketPathLen
// (108 on Linux, 104 on macOS) is defined in platform-tagged files.
var ErrSocketPathTooLong = errors.New("socket path exceeds unix sun_path limit")

// SocketPath returns the endpoint socket for a state directory. Unix socket
// paths are short-lived and length-limited, so the socket lives beside the
// state directory's lock rather than deep inside a mailbox tree.
func SocketPath(stateDir string) string {
	return filepath.Join(stateDir, "endpoint.sock")
}

// Server accepts local connections and hands commands to the endpoint.
type captureBindingKey struct {
	target, instance, nativeSession string
}

type captureConnection struct {
	key        captureBindingKey
	generation uint64
}

type captureBindingState struct {
	key        captureBindingKey
	generation uint64
}

type Server struct {
	ep        *core.Endpoint
	listener  net.Listener
	path      string
	registrar Registrar
	link      LinkHandler
	activity  ActivityHandler
	prompt    PromptHandler
	version   string

	captureMu         sync.Mutex
	captureConnMu     sync.Mutex
	captureSaveMu     sync.RWMutex
	captureContentMu  sync.Map
	captureBinding    func(PromptRequest) bool
	captureGeneration uint64
	captureRevocation uint64
	captureBindings   map[string]captureBindingState
	captureConns      map[net.Conn]captureConnection
	selfUpgrade       func() *selfupgrade.Status
}

// SetPromptHandler installs the prompt report handler. Call it before Serve.
func (s *Server) SetPromptHandler(h PromptHandler) { s.prompt = h }

// SetCaptureBinding installs the live consent check for capture connections.
// Call it before Serve. A nil check relies on the prompt handler's consent.
func (s *Server) SetCaptureBinding(check func(PromptRequest) bool) {
	s.captureMu.Lock()
	s.captureBinding = check
	s.captureRevocation++
	s.captureMu.Unlock()
}

// SetActivityHandler installs the activity stream handler. Call it before
// Serve.
func (s *Server) SetActivityHandler(h ActivityHandler) { s.activity = h }

// SetLinkHandler installs the link.v1 handler. Call it before Serve.
func (s *Server) SetLinkHandler(h LinkHandler) { s.link = h }

// SetVersion sets the version the endpoint reports. Call it before Serve.
func (s *Server) SetVersion(v string) { s.version = v }

// SetSelfUpgrade installs the bounded refresh observation omitted by older
// endpoints. It is called before Serve accepts connections.
func (s *Server) SetSelfUpgrade(status func() *selfupgrade.Status) { s.selfUpgrade = status }

// SetRegistrar installs the live registration handler. Call it before Serve.
func (s *Server) SetRegistrar(r Registrar) { s.registrar = r }

// Listen binds the socket with owner-only permissions. A stale socket file
// from a dead endpoint is removed only after a connect attempt fails.
func Listen(stateDir string, ep *core.Endpoint) (*Server, error) {
	path := SocketPath(stateDir)
	if len(path) >= maxUnixSocketPathLen {
		usable := maxUnixSocketPathLen - 1 // NUL terminator
		return nil, fmt.Errorf("%w: path is %d bytes, max usable is %d (suffix \"endpoint.sock\" is %d bytes); use a shorter --root (or AM_ROOT) so the state directory is closer to the filesystem root",
			ErrSocketPathTooLong, len(path), usable, len("endpoint.sock"))
	}
	if _, err := os.Stat(path); err == nil {
		conn, err := net.DialTimeout("unix", path, 200*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return nil, protocol.Refuse(protocol.CodeEndpointAlreadyRunning, "an endpoint is listening on %s", path)
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("remove stale socket: %w", err)
		}
	}
	l, err := net.Listen("unix", path)
	if err != nil {
		return nil, fmt.Errorf("listen %s: %w", path, err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		_ = l.Close()
		return nil, fmt.Errorf("chmod socket: %w", err)
	}
	return &Server{ep: ep, listener: l, path: path}, nil
}

// Path is the bound socket path.
func (s *Server) Path() string { return s.path }

func captureRequestKey(req PromptRequest) captureBindingKey {
	return captureBindingKey{target: req.TargetID, instance: req.Instance, nativeSession: req.NativeSession}
}

// updateCaptureBindingLocked closes older connections of this target only.
// Another target's consent is independent. The caller holds captureMu.
func (s *Server) updateCaptureBindingLocked(key captureBindingKey, valid bool) {
	current, ok := s.captureBindings[key.target]
	if valid && ok && key == current.key || !valid && !ok {
		return
	}
	s.captureGeneration++
	s.dropCaptureConnectionsForTarget(key.target)
	if valid {
		if s.captureBindings == nil {
			s.captureBindings = map[string]captureBindingState{}
		}
		s.captureBindings[key.target] = captureBindingState{key: key, generation: s.captureGeneration}
	} else {
		delete(s.captureBindings, key.target)
	}
}

func (s *Server) confirmCaptureConnection(conn net.Conn, req PromptRequest) bool {
	unlock := s.lockCaptureTarget(req.TargetID)
	defer unlock()
	s.captureMu.Lock()
	revocation := s.captureRevocation
	binding := s.captureBinding
	s.captureMu.Unlock()
	valid := binding == nil || binding(req)
	s.captureMu.Lock()
	defer s.captureMu.Unlock()
	if revocation != s.captureRevocation {
		_ = conn.Close()
		return false
	}
	key := captureRequestKey(req)
	s.updateCaptureBindingLocked(key, valid)
	if !valid {
		return false
	}
	s.captureConnMu.Lock()
	if s.captureConns == nil {
		s.captureConns = map[net.Conn]captureConnection{}
	}
	s.captureConns[conn] = captureConnection{key: key, generation: s.captureBindings[key.target].generation}
	s.captureConnMu.Unlock()
	return true
}

// captureConsented checks the connection generation against current live
// consent. The caller holds this target's lock, so an older same-target probe
// cannot replace a newer binding after its live check returns.
func (s *Server) captureConsented(conn net.Conn, req PromptRequest) bool {
	s.captureConnMu.Lock()
	state, ok := s.captureConns[conn]
	s.captureConnMu.Unlock()
	if !ok {
		return false
	}
	s.captureMu.Lock()
	revocation := s.captureRevocation
	binding := s.captureBinding
	s.captureMu.Unlock()
	valid := binding == nil || binding(req)
	s.captureMu.Lock()
	defer s.captureMu.Unlock()
	if revocation != s.captureRevocation {
		_ = conn.Close()
		return false
	}
	key := captureRequestKey(req)
	s.updateCaptureBindingLocked(key, valid)
	current, ok := s.captureBindings[key.target]
	if !valid || state.key != key || !ok || current.key != key || state.generation != current.generation {
		_ = conn.Close()
		return false
	}
	return true
}

func (s *Server) lockCaptureTarget(target string) func() {
	lock, _ := s.captureContentMu.LoadOrStore(target, &sync.Mutex{})
	mu := lock.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// lockCaptureContent serializes content on one target, not all targets.
// captureMu protects binding state, never a live check, connection read or save.
func (s *Server) lockCaptureContent(conn net.Conn, req PromptRequest) (func(), bool) {
	unlock := s.lockCaptureTarget(req.TargetID)
	if !s.captureConsented(conn, req) {
		unlock()
		return nil, false
	}
	return unlock, true
}

func (s *Server) forgetCaptureConnection(conn net.Conn) {
	s.captureConnMu.Lock()
	delete(s.captureConns, conn)
	s.captureConnMu.Unlock()
}

func (s *Server) dropCaptureConnections() {
	s.captureConnMu.Lock()
	for conn := range s.captureConns {
		_ = conn.Close()
		delete(s.captureConns, conn)
	}
	s.captureConnMu.Unlock()
}

func (s *Server) dropCaptureConnectionsForTarget(target string) {
	s.captureConnMu.Lock()
	for conn, state := range s.captureConns {
		if state.key.target == target {
			_ = conn.Close()
			delete(s.captureConns, conn)
		}
	}
	s.captureConnMu.Unlock()
}

// RevokeCaptureBindings closes consent under the old generation. Endpoint
// rebind calls it before applying the replacement.
func (s *Server) RevokeCaptureBindings() {
	// Rebind and shutdown close channels before waiting for a content read.
	s.dropCaptureConnections()
	// A consent check and its save hold the read side. Revocation does not
	// return while such a save can still commit under the old binding.
	s.captureSaveMu.Lock()
	defer s.captureSaveMu.Unlock()
	s.captureMu.Lock()
	s.captureGeneration++
	s.captureRevocation++
	s.dropCaptureConnections()
	clear(s.captureBindings)
	s.captureMu.Unlock()
}

// Serve accepts connections until ctx ends. Ordinary connections carry one
// request. A consented capture connection carries its probe and one content
// frame on the same channel.
func (s *Server) Serve(ctx context.Context) error {
	go func() {
		<-ctx.Done()
		_ = s.listener.Close()
		s.RevokeCaptureBindings()
	}()
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			if ctx.Err() != nil {
				// listener.Close owns the only removal of the socket.
				return nil
			}
			return err
		}
		go s.handle(ctx, conn)
	}
}

func (s *Server) handle(ctx context.Context, conn net.Conn) {
	defer func() { _ = conn.Close() }()
	defer s.forgetCaptureConnection(conn)
	_ = conn.SetReadDeadline(time.Now().Add(30 * time.Second))
	req, n, err := readRecordLimit[Request](conn, max(LinkRecordBytes, PromptRecordBytes))
	if err == nil && req.Link != nil && n > LinkRecordBytes {
		err = fmt.Errorf("record exceeds %d bytes", LinkRecordBytes)
	}
	if err == nil && req.Link == nil && (req.Prompt == nil || req.Prompt.Words == "") && n > MaxRecordBytes {
		err = fmt.Errorf("record exceeds %d bytes", MaxRecordBytes)
	}
	if err != nil {
		writeRecord(conn, Response{Error: &ErrorBody{Code: string(protocol.CodeInvalid), Message: err.Error()}})
		return
	}
	_ = conn.SetReadDeadline(time.Time{})
	// An activity record carries no other operation: checkPin fences the
	// activity ref, so another operation must not ride on that check.
	if req.Activity != nil && (req.Command != nil || req.Wait != nil || req.Native != nil || req.Register != nil || req.Link != nil || req.Features || req.Release != nil || req.Prompt != nil) {
		writeRecord(conn, Response{Error: &ErrorBody{Code: string(protocol.CodeInvalid), Message: "activity request carries another operation"}})
		return
	}
	// The same holds for a release: checkPin fences its ref only.
	if req.Release != nil && (req.Command != nil || req.Wait != nil || req.Native != nil || req.Register != nil || req.Link != nil || req.Features || req.Prompt != nil) {
		writeRecord(conn, Response{Error: &ErrorBody{Code: string(protocol.CodeInvalid), Message: "release request carries another operation"}})
		return
	}
	if err := s.checkPin(req); err != nil {
		writeRecord(conn, errorResponse(err))
		return
	}
	switch {
	case req.Wait != nil:
		// A timeout of 0 is no limit. The wait still ends when the caller
		// goes away: a caller sends nothing after its request, so this read
		// returns only when the connection closes.
		var wctx context.Context
		var cancel context.CancelFunc
		if req.Wait.TimeoutMS > 0 {
			wctx, cancel = context.WithTimeout(ctx, time.Duration(req.Wait.TimeoutMS)*time.Millisecond)
		} else {
			wctx, cancel = context.WithCancel(ctx)
		}
		defer cancel()
		go func() {
			var b [1]byte
			_, _ = conn.Read(b[:])
			cancel()
		}()
		snap, err := s.ep.WaitAfter(wctx, req.Wait.RequestRef, req.Wait.AfterRevision)
		// Wait never cancels work, so NO context error may be reported as
		// failure. DeadlineExceeded is the caller's own timeout; Canceled is
		// the endpoint shutting down underneath a live wait. Both mean "not
		// observed yet" (exit 4), never "the work failed" (exit 1) — an
		// orchestrator told its request failed during a routine endpoint
		// restart would take a destructive recovery path for a request that
		// is still running.
		if err != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
			writeRecord(conn, Response{Reply: mustJSON(snap), TimedOut: true})
			return
		}
		if err != nil {
			writeRecord(conn, errorResponse(err))
			return
		}
		writeRecord(conn, Response{Reply: mustJSON(snap)})
	case req.Link != nil:
		if s.link == nil {
			writeRecord(conn, errorResponse(protocol.Refuse(protocol.CodeUnsupported, "this endpoint has no links")))
			return
		}
		lctx, cancel := context.WithTimeout(ctx, time.Duration(req.Link.WaitMS)*time.Millisecond+linkSlack/2)
		defer cancel()
		reply, err := s.link(lctx, *req.Link)
		if err != nil {
			writeRecord(conn, errorResponse(err))
			return
		}
		writeRecord(conn, Response{Reply: reply})
	case req.Features:
		features := Features{Link: true, Version: s.version}
		if s.selfUpgrade != nil {
			observed := s.selfUpgrade()
			features.SelfUpgrade = observed
		}
		writeRecord(conn, Response{Reply: mustJSON(features)})
	case req.Activity != nil:
		s.streamActivity(ctx, conn, req)
	case req.Register != nil:
		if s.registrar == nil {
			writeRecord(conn, errorResponse(protocol.Refuse(protocol.CodeUnsupported, "this endpoint does not accept live registration")))
			return
		}
		session, err := s.registrar(*req.Register)
		if err != nil {
			writeRecord(conn, errorResponse(err))
			return
		}
		writeRecord(conn, Response{Reply: mustJSON(session)})
	case req.Prompt != nil:
		if req.Prompt.Words != "" && !req.Prompt.CaptureProbe || req.Prompt.CaptureProbe && (req.Prompt.Words != "" || req.Prompt.EventID != "" || req.Prompt.ObservedAt != "" || req.Prompt.SourceBodySHA256 != "") {
			writeRecord(conn, errorResponse(protocol.Refuse(protocol.CodeUnshared, "capture content requires a metadata-only probe and one consented channel")))
			return
		}
		if s.prompt == nil {
			writeRecord(conn, errorResponse(protocol.Refuse(protocol.CodeUnsupported, "this endpoint does not take prompt reports")))
			return
		}
		reply := s.prompt(*req.Prompt)
		if req.Prompt.CaptureProbe && reply.Capture && !s.confirmCaptureConnection(conn, *req.Prompt) {
			reply.Capture = false
		}
		writeRecord(conn, Response{Reply: mustJSON(reply)})
		if req.Prompt.CaptureProbe && reply.Capture {
			s.handleCaptureContent(conn, *req.Prompt)
		}
	case req.Native != nil:
		id := s.ep.NativeSessionID(req.Native.TargetID)
		if id == "" {
			writeRecord(conn, errorResponse(protocol.Refuse(protocol.CodeUnshared, "target %q has no native session identity", req.Native.TargetID)))
			return
		}
		writeRecord(conn, Response{Reply: mustJSON(NativeReply{NativeSession: id})})
	case req.Command != nil:
		// A pinned submit stays bound to the pinned session: core checks it
		// again at every handoff, also after a restart.
		reply, err := s.ep.Handle(req.Command, core.Source{Host: LocalHost, NativeSession: req.NativeSession})
		if err != nil {
			writeRecord(conn, errorResponse(err))
			return
		}
		writeRecord(conn, Response{Reply: mustJSON(reply)})
	case req.Release != nil:
		reply, err := s.ep.Release(req.Release.RequestRef)
		if err != nil {
			writeRecord(conn, errorResponse(err))
			return
		}
		writeRecord(conn, Response{Reply: mustJSON(reply)})
	default:
		writeRecord(conn, Response{Error: &ErrorBody{Code: string(protocol.CodeInvalid), Message: "request carries neither command nor wait"}})
	}
}

const captureContentWait = 2 * time.Second

func (s *Server) handleCaptureContent(conn net.Conn, probe PromptRequest) {
	unlock, ok := s.lockCaptureContent(conn, probe)
	if !ok {
		return
	}
	defer unlock()
	_ = conn.SetReadDeadline(time.Now().Add(captureContentWait))
	req, _, err := readRecordLimit[Request](conn, PromptRecordBytes)
	if err == nil && (req.Prompt == nil || req.Prompt.CaptureProbe || req.Prompt.Words == "" || req.Prompt.StubID != "" || captureRequestKey(*req.Prompt) != captureRequestKey(probe)) {
		err = fmt.Errorf("invalid capture content frame")
	}
	if err != nil {
		return
	}
	s.captureSaveMu.RLock()
	defer s.captureSaveMu.RUnlock()
	if !s.captureConsented(conn, probe) {
		writeRecord(conn, Response{Reply: mustJSON(PromptReply{CaptureStatus: "refused"})})
		return
	}
	reply := s.prompt(*req.Prompt)
	if reply.CaptureStatus == "" {
		reply.CaptureStatus = "refused"
	}
	writeRecord(conn, Response{Reply: mustJSON(reply)})
}

// checkPin refuses a pinned request whose target is not attached to the
// pinned native session. The target comes from the command, or from the
// request reference for get, wait, activity and release, so reads are fenced
// too.
func (s *Server) checkPin(req *Request) error {
	if req.NativeSession == "" {
		return nil
	}
	ref := ""
	target := ""
	switch {
	case req.Wait != nil:
		ref = req.Wait.RequestRef
	case req.Activity != nil:
		ref = req.Activity.RequestRef
	case req.Release != nil:
		ref = req.Release.RequestRef
	case req.Command != nil && req.Command.TargetID != "":
		target = req.Command.TargetID
	case req.Command != nil:
		ref = req.Command.RequestRef
	}
	if ref != "" {
		if _, t, _, err := protocol.DecodeRef(ref); err == nil {
			target = t
		}
	}
	if target == "" || s.ep.NativeSessionID(target) != req.NativeSession {
		return protocol.Refuse(protocol.CodeUnshared, "target %q is not attached to the pinned native session", target)
	}
	return nil
}

// streamActivity runs the activity handler on conn until it returns, the
// client closes the connection, or ctx ends. The client sends nothing after
// its request, so a read that returns means it is gone.
func (s *Server) streamActivity(ctx context.Context, conn net.Conn, req *Request) {
	if s.activity == nil {
		writeRecord(conn, errorResponse(protocol.Refuse(protocol.CodeUnsupported, "this endpoint does not stream activity")))
		return
	}
	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		_, _ = conn.Read(make([]byte, 1))
		cancel()
	}()
	send := func(update json.RawMessage) error {
		if err := sctx.Err(); err != nil {
			return err
		}
		return sendRecord(conn, Response{Reply: update})
	}
	if err := s.activity(sctx, *req.Activity, req.NativeSession, send); err != nil && sctx.Err() == nil {
		writeRecord(conn, errorResponse(err))
	}
}

func errorResponse(err error) Response {
	var r *protocol.Refusal
	if errors.As(err, &r) {
		return Response{Error: &ErrorBody{Code: string(r.Code), Message: r.Message}}
	}
	return Response{Error: &ErrorBody{Code: "error", Message: err.Error()}}
}

func mustJSON(v any) json.RawMessage {
	data, err := json.Marshal(v)
	if err != nil {
		return json.RawMessage(`null`)
	}
	return data
}

// Call sends one request to the endpoint at stateDir and returns its response.
// A missing endpoint is an action-required refusal that names the fix.
func Call(stateDir string, req Request) (*Response, error) {
	path := SocketPath(stateDir)
	conn, err := net.DialTimeout("unix", path, 2*time.Second)
	if err != nil {
		return nil, protocol.Refuse(protocol.CodeEndpointUnreachable, "no endpoint at %s; start one with `amq-remote serve`", path)
	}
	defer func() { _ = conn.Close() }()
	// DialTimeout bounds only the connect. Without a read deadline every CLI
	// verb (submit, status, cancel, sessions, doctor) blocks forever against a
	// wedged endpoint. A wait carries its own server-side timeout, so allow
	// for it plus slack rather than cutting a legitimate long wait short.
	readBound := callReadDeadline
	if req.Wait != nil {
		// A wait is the one verb whose duration the CALLER chose. Bounding it
		// here at the short-verb deadline would report a request that is still
		// running as a failed read, and `wait` maps a non-refusal error to
		// exit 1 ("work failed or cancelled") — so an orchestrator would take
		// the recovery path for untouched, running work. --timeout 0 means no
		// limit (cmd/amq-remote: "0 = no limit"), and the server owns that
		// bound, so the client sets no deadline at all.
		if req.Wait.TimeoutMS <= 0 {
			readBound = 0
		} else {
			readBound = time.Duration(req.Wait.TimeoutMS)*time.Millisecond + callReadDeadline
		}
	}
	limit := responseRecordBytes
	if req.Link != nil {
		readBound = time.Duration(req.Link.WaitMS)*time.Millisecond + linkSlack
		limit = LinkRecordBytes
	}
	if readBound > 0 {
		_ = conn.SetReadDeadline(time.Now().Add(readBound))
	}
	writeRecord(conn, req)
	resp, _, err := readRecordLimit[Response](conn, limit)
	if err != nil {
		return nil, fmt.Errorf("read endpoint response: %w", err)
	}
	return resp, nil
}

func promptFrame(req PromptRequest) ([]byte, error) {
	data, err := json.Marshal(Request{Prompt: &req})
	if err != nil {
		return nil, err
	}
	// The server's frame bound includes the terminating newline.
	if len(data) >= PromptRecordBytes {
		return nil, fmt.Errorf("prompt report exceeds %d bytes", PromptRecordBytes)
	}
	return data, nil
}

// ValidatePromptRequest applies the client's frame bound without dialing or
// transmitting the prompt. Callers can preflight before a metadata-only probe.
func ValidatePromptRequest(req PromptRequest) error {
	_, err := promptFrame(req)
	return err
}

// Prompt sends one prompt report to the endpoint at stateDir and returns its
// reply. The dial, the write and the read all end within within. An
// endpoint that does not know the report answers with an error.
func Prompt(stateDir string, req PromptRequest, within time.Duration) (PromptReply, error) {
	deadline := time.Now().Add(within)
	conn, err := net.DialTimeout("unix", SocketPath(stateDir), within)
	if err != nil {
		return PromptReply{}, protocol.Refuse(protocol.CodeEndpointUnreachable, "no endpoint at %s", SocketPath(stateDir))
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetDeadline(deadline); err != nil {
		return PromptReply{}, err
	}
	data, err := promptFrame(req)
	if err != nil {
		return PromptReply{}, err
	}
	if _, err := conn.Write(append(data, '\n')); err != nil {
		return PromptReply{}, fmt.Errorf("write prompt report: %w", err)
	}
	resp, _, err := readRecordLimit[Response](conn, MaxRecordBytes)
	if err != nil {
		return PromptReply{}, fmt.Errorf("read prompt reply: %w", err)
	}
	if err := resp.AsError(); err != nil {
		return PromptReply{}, err
	}
	var out PromptReply
	if err := json.Unmarshal(resp.Reply, &out); err != nil {
		return PromptReply{}, fmt.Errorf("decode prompt reply: %w", err)
	}
	return out, nil
}

// PromptCaptureSession keeps consent and optional content on one live
// connection. A closed or replaced channel cannot be redialed for content.
type PromptCaptureSession struct{ conn net.Conn }

// OpenPromptCapture sends a metadata-only probe. A session is returned only
// when the endpoint consents on that same connection.
func OpenPromptCapture(stateDir string, req PromptRequest, within time.Duration) (*PromptCaptureSession, PromptReply, error) {
	deadline := time.Now().Add(within)
	conn, err := net.DialTimeout("unix", SocketPath(stateDir), within)
	if err != nil {
		return nil, PromptReply{}, protocol.Refuse(protocol.CodeEndpointUnreachable, "no endpoint at %s", SocketPath(stateDir))
	}
	fail := func(err error) (*PromptCaptureSession, PromptReply, error) {
		_ = conn.Close()
		return nil, PromptReply{}, err
	}
	if err := conn.SetDeadline(deadline); err != nil {
		return fail(err)
	}
	data, err := promptFrame(req)
	if err != nil {
		return fail(err)
	}
	if _, err := conn.Write(append(data, '\n')); err != nil {
		return fail(fmt.Errorf("write prompt probe: %w", err))
	}
	resp, _, err := readRecordLimit[Response](conn, MaxRecordBytes)
	if err != nil {
		return fail(fmt.Errorf("read prompt reply: %w", err))
	}
	if err := resp.AsError(); err != nil {
		return fail(err)
	}
	var reply PromptReply
	if err := json.Unmarshal(resp.Reply, &reply); err != nil {
		return fail(fmt.Errorf("decode prompt reply: %w", err))
	}
	if !reply.Capture {
		_ = conn.Close()
		return nil, reply, nil
	}
	return &PromptCaptureSession{conn: conn}, reply, nil
}

// Close abandons a consented session without sending content.
func (s *PromptCaptureSession) Close() error {
	if s == nil || s.conn == nil {
		return nil
	}
	return s.conn.Close()
}

// Send writes one preflighted content frame on the consented connection.
// It never opens another connection. The connection is always closed afterward.
func (s *PromptCaptureSession) Send(req PromptRequest, within time.Duration) (PromptReply, error) {
	if s == nil || s.conn == nil {
		return PromptReply{}, fmt.Errorf("capture consent channel is closed")
	}
	defer func() { _ = s.conn.Close() }()
	if err := ValidatePromptRequest(req); err != nil {
		return PromptReply{}, err
	}
	if err := s.conn.SetDeadline(time.Now().Add(within)); err != nil {
		return PromptReply{}, err
	}
	data, err := promptFrame(req)
	if err != nil {
		return PromptReply{}, err
	}
	if _, err := s.conn.Write(append(data, '\n')); err != nil {
		return PromptReply{}, fmt.Errorf("write prompt content: %w", err)
	}
	resp, _, err := readRecordLimit[Response](s.conn, MaxRecordBytes)
	if err != nil {
		return PromptReply{}, fmt.Errorf("read capture reply: %w", err)
	}
	if err := resp.AsError(); err != nil {
		return PromptReply{}, err
	}
	var reply PromptReply
	if err := json.Unmarshal(resp.Reply, &reply); err != nil {
		return PromptReply{}, fmt.Errorf("decode capture reply: %w", err)
	}
	return reply, nil
}

// Activity streams the activity of one request from the endpoint at
// stateDir, calling fn with each update in order. It returns nil when the
// stream ends or ctx ends, and the refusal when the endpoint refuses. There is
// no read deadline: the caller ends a quiet stream by cancelling ctx.
func Activity(ctx context.Context, stateDir string, req Request, fn func(json.RawMessage)) error {
	if req.Activity == nil {
		return protocol.Refuse(protocol.CodeInvalid, "activity request is not set")
	}
	path := SocketPath(stateDir)
	conn, err := net.DialTimeout("unix", path, 2*time.Second)
	if err != nil {
		return protocol.Refuse(protocol.CodeEndpointUnreachable, "no endpoint at %s; start one with `amq-remote serve`", path)
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	defer func() { _ = conn.Close() }()
	if err := sendRecord(conn, req); err != nil {
		return err
	}
	br := bufio.NewReaderSize(conn, 64*1024)
	for {
		resp, err := nextRecord(br)
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, io.EOF) {
				return nil
			}
			return fmt.Errorf("read endpoint activity: %w", err)
		}
		if err := resp.AsError(); err != nil {
			return err
		}
		fn(resp.Reply)
	}
}

// nextRecord reads one response record of at most MaxRecordBytes from a
// stream that carries several.
func nextRecord(br *bufio.Reader) (*Response, error) {
	var line []byte
	for {
		chunk, err := br.ReadSlice('\n')
		line = append(line, chunk...)
		if len(line) > MaxRecordBytes {
			return nil, fmt.Errorf("record exceeds %d bytes", MaxRecordBytes)
		}
		if err == nil {
			break
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			if len(line) == 0 {
				return nil, err
			}
			return nil, fmt.Errorf("read record: %w", err)
		}
	}
	var resp Response
	if err := json.Unmarshal(line, &resp); err != nil {
		return nil, fmt.Errorf("decode record: %w", err)
	}
	return &resp, nil
}

// AsError converts a response error body back into a typed refusal.
func (r *Response) AsError() error {
	if r == nil || r.Error == nil {
		return nil
	}
	if r.Error.Code == "error" {
		return errors.New(r.Error.Message)
	}
	return &protocol.Refusal{Code: protocol.Code(r.Error.Code), Message: r.Error.Message}
}

// readRecordLimit reads one newline-terminated record of at most limit
// bytes and returns its length.
func readRecordLimit[T any](r io.Reader, limit int) (*T, int, error) {
	// Cap at the BOUNDARY, not after the fact: ReadBytes grows without limit,
	// so a peer streaming megabytes with no newline could allocate freely
	// inside the read deadline before the size check ever ran. One extra byte
	// is read so an over-long record is still detected rather than silently
	// truncated into a parse error.
	br := bufio.NewReaderSize(io.LimitReader(r, int64(limit)+1), 64*1024)
	line, err := br.ReadBytes('\n')
	if err != nil && (!errors.Is(err, io.EOF) || len(line) == 0) {
		return nil, 0, fmt.Errorf("read record: %w", err)
	}
	if len(line) > limit {
		return nil, len(line), fmt.Errorf("record exceeds %d bytes", limit)
	}
	var v T
	if err := json.Unmarshal(line, &v); err != nil {
		return nil, len(line), fmt.Errorf("decode record: %w", err)
	}
	return &v, len(line), nil
}

// writeResponseDeadline bounds one response write. A client that sends its
// request and then stops reading (a stopped shell, a wedged reader) would
// otherwise block the handler goroutine forever on a full socket buffer,
// leaking the goroutine and its fd for the life of the process.
const writeResponseDeadline = 10 * time.Second

func writeRecord(w io.Writer, v any) { _ = sendRecord(w, v) }

// sendRecord is writeRecord that reports a failed write, for a stream that
// must stop once its reader is gone.
func sendRecord(w io.Writer, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	// Bound the write when the writer is a connection: an unread socket must
	// not hold a handler (or a CLI) indefinitely.
	if c, ok := w.(net.Conn); ok {
		_ = c.SetWriteDeadline(time.Now().Add(writeResponseDeadline))
		defer func() { _ = c.SetWriteDeadline(time.Time{}) }()
	}
	_, err = w.Write(data)
	return err
}
