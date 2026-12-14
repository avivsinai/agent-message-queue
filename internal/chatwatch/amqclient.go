package chatwatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/sessionpin"
	"github.com/avivsinai/agent-message-queue/internal/usagetransport/command"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

const (
	SenderHandle   = "chat-watch"
	maxAMQResponse = 128 << 10
	amqTimeout     = 30 * time.Second
)

type AMQClient struct {
	Path    string
	Timeout time.Duration
	Run     edge.Runner
}

func NewAMQClient() (AMQClient, error) {
	path, err := exec.LookPath("amq")
	if err != nil {
		return AMQClient{}, fmt.Errorf("find amq executable: %w", err)
	}
	return AMQClient{Path: path}, nil
}

func (c AMQClient) call(ctx context.Context, route Route, args []string, stdin []byte) ([]byte, error) {
	if err := validateRoute(route); err != nil {
		return nil, err
	}
	if c.Path == "" {
		return nil, errors.New("amq executable is required")
	}
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = amqTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	run := c.Run
	if run == nil {
		run = command.Run
	}
	reply := run(ctx, edge.Command{
		Path: c.Path, Args: args, Env: routeEnv(route), Stdin: stdin, MaxOut: maxAMQResponse,
	})
	if reply.Err != nil {
		return nil, fmt.Errorf("amq %s: %w", args[0], reply.Err)
	}
	code, ok := reply.ExitCode.Get()
	if !ok || code != 0 {
		if !ok {
			code = -1
		}
		return nil, fmt.Errorf("amq %s exited %d; route or recipient may need operator action", args[0], code)
	}
	return reply.Stdout, nil
}

func routeEnv(route Route) []string {
	return []string{
		sessionpin.EnvRoot + "=" + route.Root,
		sessionpin.EnvBaseRoot + "=" + route.BaseRoot,
		sessionpin.EnvRootID + "=" + route.RootID,
		sessionpin.EnvBaseRootID + "=" + route.BaseRootID,
		sessionpin.EnvSession + "=" + route.Session,
		"AMQ_CHATWATCH=1",
	}
}

type environment struct {
	Root        string `json:"root"`
	RootID      string `json:"root_id"`
	BaseRoot    string `json:"base_root"`
	BaseRootID  string `json:"base_root_id"`
	SessionName string `json:"session_name"`
	InSession   bool   `json:"in_session"`
}

func (c AMQClient) environment(ctx context.Context, route Route) (environment, error) {
	if err := validateRoute(route); err != nil {
		return environment{}, err
	}
	data, err := c.call(ctx, route, []string{"env", "--root", route.Root, "--json"}, nil)
	if err != nil {
		return environment{}, err
	}
	var got environment
	if err := json.Unmarshal(data, &got); err != nil {
		return environment{}, fmt.Errorf("invalid AMQ environment result: %w", err)
	}
	if got.Root != route.Root || got.BaseRoot != route.BaseRoot ||
		got.RootID != route.RootID || got.BaseRootID != route.BaseRootID ||
		got.SessionName != route.Session || got.InSession != (route.Session != "") {
		return environment{}, fmt.Errorf("AMQ route identity changed; refusing to send")
	}
	return got, nil
}

func (c AMQClient) Discover(ctx context.Context) (Route, error) {
	if c.Path == "" {
		return Route{}, errors.New("amq executable not found")
	}
	ctx, cancel := context.WithTimeout(ctx, amqTimeout)
	defer cancel()
	runner := c.Run
	if runner == nil {
		runner = command.Run
	}
	reply := runner(ctx, edge.Command{Path: c.Path, Args: []string{"env", "--json"}, MaxOut: maxAMQResponse})
	if reply.Err != nil {
		return Route{}, fmt.Errorf("resolve AMQ environment: %w", reply.Err)
	}
	if code, ok := reply.ExitCode.Get(); !ok || code != 0 {
		return Route{}, fmt.Errorf("amq env could not resolve an initialized base; use the intended session context")
	}
	var got environment
	if err := json.Unmarshal(reply.Stdout, &got); err != nil {
		return Route{}, fmt.Errorf("invalid AMQ environment result: %w", err)
	}
	route := Route{Root: got.Root, RootID: got.RootID, BaseRoot: got.BaseRoot, BaseRootID: got.BaseRootID, Session: got.SessionName}
	if err := validateRoute(route); err != nil {
		return Route{}, fmt.Errorf("AMQ environment is not authenticated: %w", err)
	}
	return route, nil
}

func (c AMQClient) ValidateRecipient(ctx context.Context, route Route, handle string) error {
	if _, err := c.environment(ctx, route); err != nil {
		return err
	}
	data, err := c.call(ctx, route, []string{"who", "--root", route.Root, "--strict", "--json"}, nil)
	if err != nil {
		return err
	}
	var scopes []struct {
		Name   string `json:"name"`
		Root   string `json:"root"`
		Agents []struct {
			Handle string `json:"handle"`
		} `json:"agents"`
	}
	if err := json.Unmarshal(data, &scopes); err != nil {
		return fmt.Errorf("invalid AMQ recipient lookup: %w", err)
	}
	for _, session := range scopes {
		if session.Name != route.Session || session.Root != route.Root {
			continue
		}
		for _, agent := range session.Agents {
			if agent.Handle == handle {
				return nil
			}
		}
	}
	return fmt.Errorf("recipient %q is not declared in the selected AMQ scope; use the correct --context or notify another registered handle", handle)
}

func (c AMQClient) ValidateWatch(ctx context.Context, spec WatchSpec) error {
	if _, err := newWatch(spec, "0000000000000000", time.Now()); err != nil {
		return err
	}
	return c.ValidateRecipient(ctx, spec.Route, spec.Notify)
}

// RegisterSender declares only the companion in the selected AMQ scope.
// The CLI's --add operation preserves the rest of the roster. It runs only
// on explicit configure/add commands, not on every polling pass.
func (c AMQClient) RegisterSender(ctx context.Context, selected Route) error {
	_, err := c.call(ctx, selected, []string{"init", "--root", selected.Root, "--agents", SenderHandle, "--add"}, nil)
	if err != nil {
		return fmt.Errorf("register chat-watch sender: %w", err)
	}
	return c.Heartbeat(ctx, selected)
}

func (c AMQClient) Heartbeat(ctx context.Context, base Route) error {
	return c.setPresence(ctx, base, "active", "chat reply watcher active")
}

func (c AMQClient) SetIdle(ctx context.Context, base Route) error {
	return c.setPresence(ctx, base, "idle", "chat reply watcher stopped")
}

func (c AMQClient) setPresence(ctx context.Context, base Route, status, note string) error {
	_, err := c.call(ctx, Route{Root: base.BaseRoot, RootID: base.BaseRootID, BaseRoot: base.BaseRoot, BaseRootID: base.BaseRootID},
		[]string{"presence", "set", "--root", base.BaseRoot, "--me", SenderHandle, "--status", status, "--note", note, "--json"}, nil)
	if err != nil {
		return fmt.Errorf("update chat-watch presence: %w", err)
	}
	return nil
}

func (c AMQClient) Send(ctx context.Context, route Route, handle, subject, body string) (string, error) {
	if strings.ContainsRune(body, '\x00') {
		return "", errors.New("notification body contains a NUL byte")
	}
	if _, err := c.environment(ctx, route); err != nil {
		return "", err
	}
	data, err := c.call(ctx, route, []string{
		"send", "--root", route.Root, "--to", handle, "--me", SenderHandle,
		"--kind", "status", "--subject", subject, "--thread", "chat-watch/" + handle,
		"--body", "-", "--strict", "--notify", "wake", "--json",
	}, []byte(body))
	if err != nil {
		return "", err
	}
	var result struct {
		ID   string   `json:"id"`
		Root string   `json:"root"`
		To   []string `json:"to"`
	}
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("invalid AMQ send receipt: %w", err)
	}
	if result.Root != route.Root || len(result.To) != 1 || result.To[0] != handle {
		return "", errors.New("AMQ send receipt identifies a different destination; refusing to advance cursor")
	}
	if _, ok := format.IDTime(result.ID); !ok {
		return "", errors.New("AMQ send receipt has no valid message id; refusing to advance cursor")
	}
	return result.ID, nil
}
