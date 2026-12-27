package main

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/loginservice"
	"github.com/avivsinai/agent-message-queue/internal/ownedfile"
	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
)

const (
	boardUnitMarker      = "written by amq-board service install for store "
	boardServeUnitMarker = "written by amq-board service install for serve store "
)

func storeDigest(storeDir string) string {
	sum := sha256.Sum256([]byte(storeDir))
	return hex.EncodeToString(sum[:])
}

// boardServiceUnit binds one publisher to a store. The full digest in the
// marker distinguishes stores even when their short service names collide.
func boardServiceUnit(digest string) loginservice.Unit {
	u := boardUnitName(digest[:8])
	u.Marker += digest
	return u
}

func boardUnitName(suffix string) loginservice.Unit {
	return loginservice.Unit{
		Program: "amq-board",
		Label:   "io.github.avivsinai.amq-board." + suffix,
		Name:    "amq-board-" + suffix + ".service",
		Marker:  boardUnitMarker,
	}
}

func boardServeUnit(digest string) loginservice.Unit {
	u := boardServeUnitName(digest[:8])
	u.Marker += digest
	return u
}

func boardServeUnitName(suffix string) loginservice.Unit {
	return loginservice.Unit{
		Program: "amq-board",
		Label:   "io.github.avivsinai.amq-board." + suffix + ".serve",
		Name:    "amq-board-" + suffix + "-serve.service",
		Marker:  boardServeUnitMarker,
	}
}

func configureWatch(u *loginservice.Unit, dir, exe, session, notify, as, logPath string) {
	u.Dir, u.Exe, u.LogPath = dir, exe, logPath
	u.Description = "AMQ board for " + dir
	u.Args = []string{"sync", "--watch"}
	if session != "" {
		u.Args = append(u.Args, "--session", session)
	}
	if notify != "" {
		u.Args = append(u.Args, "--notify", notify)
	}
	if as != "" {
		u.Args = append(u.Args, "--as", as)
	}
}

func configureServe(u *loginservice.Unit, dir, exe, session, logPath string) {
	u.Dir, u.Exe, u.LogPath = dir, exe, logPath
	u.Description = "AMQ board page for " + dir
	u.Args = []string{"serve"}
	if session != "" {
		u.Args = append(u.Args, "--session", session)
	}
}

func ensureBoardServeLog(path string) (err error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := root.Close(); err == nil {
			err = closeErr
		}
	}()
	name := filepath.Base(path)
	existing, statErr := root.Lstat(name)
	switch {
	case statErr == nil && !existing.Mode().IsRegular():
		return fmt.Errorf("serve log is not a regular file")
	case statErr != nil && !errors.Is(statErr, os.ErrNotExist):
		return statErr
	}
	flags := os.O_CREATE | os.O_WRONLY | os.O_APPEND
	if errors.Is(statErr, os.ErrNotExist) {
		flags |= os.O_EXCL
	}
	f, err := root.OpenFile(name, flags, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
	}()
	opened, err := f.Stat()
	if err != nil {
		return err
	}
	if !opened.Mode().IsRegular() {
		return fmt.Errorf("serve log is not a regular file")
	}
	if existing != nil && !os.SameFile(existing, opened) {
		return fmt.Errorf("serve log changed while opening")
	}
	owner, ownerOK := ownedfile.FileOwnerUID(opened)
	current, currentOK := ownedfile.CurrentUID()
	if ownerOK && currentOK && owner != current {
		return fmt.Errorf("serve log is owned by uid %d, want current uid %d", owner, current)
	}
	if opened.Mode().Perm() != 0o600 {
		return f.Chmod(0o600)
	}
	return nil
}

// serviceExecutable is the running binary, as os.Executable reports it. It
// is a variable because a test binary is never the binary a service runs.
var serviceExecutable = os.Executable

// boardStableExecutable is this binary's path as the service should run it
// (loginservice.StableBinary): the PATH entry when it names this binary, so
// a Homebrew upgrade does not break the service, else the resolved path with
// a warning. A temporary build is refused.
func boardStableExecutable() (exe, warning string, err error) {
	self, err := serviceExecutable()
	if err != nil {
		return "", "", err
	}
	exe, warning, err = loginservice.StableBinary(self, "amq-board")
	if err != nil {
		return "", "", err
	}
	if loginservice.HasControl(exe) {
		return "", "", fmt.Errorf("executable path %q contains a control character; a login service cannot run it", exe)
	}
	if other, err := exec.LookPath("amq-board"); err == nil {
		if abs, absErr := filepath.Abs(other); absErr == nil {
			other = abs
		}
		warning = strings.ReplaceAll(warning, other, board.ProjectLabel("", other))
	}
	for _, path := range []string{self, exe} {
		if path != "" {
			warning = strings.ReplaceAll(warning, path, board.ProjectLabel("", path))
		}
	}
	if warning != "" {
		warning = "the service " + warning
	}
	return exe, warning, nil
}

func service(args []string) int {
	valid := false
	for _, name := range serviceCommands {
		valid = valid || len(args) > 0 && args[0] == name
	}
	if len(args) == 0 || !valid {
		fmt.Fprint(os.Stderr, boardServiceUsage)
		if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
			return 0
		}
		return exitUsage
	}
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		fmt.Fprintln(os.Stderr, "amq-board: the login service is supported on macOS and Linux")
		return exitUsage
	}
	flags := flag.NewFlagSet("amq-board service "+args[0], flag.ContinueOnError)
	asJSON := flags.Bool("json", false, "print the result as JSON")
	var session *string
	var notify, observer string
	var metricsOut *string
	var serve boardServeOption
	var network serveNetwork
	if args[0] == "install" {
		metricsOut = metricsPathFlag(flags, "metrics-out", validateMetricsOutPath)
		session = sessionFlag(flags, "AMQ session for the service and its notices")
		flags.StringVar(&notify, "notify", "", "send floor problems to these handles and override the digest recipient")
		flags.StringVar(&observer, "as", "", "observer for floor notices and the daily digest")
		flags.Var(&serve, "serve", "run the board page at each login; --serve=false removes its unit")
		network.register(flags)
	}
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return exitUsage
	}
	if flags.NArg() != 0 {
		fmt.Fprintln(os.Stderr, flags.Name()+": unexpected arguments:", strings.Join(flags.Args(), " "))
		return exitUsage
	}
	switch args[0] {
	case "install":
		recipients, err := watchRecipients(notify, observer)
		if err != nil {
			fmt.Fprintln(os.Stderr, flags.Name()+":", err)
			return exitUsage
		}
		network.visit(flags)
		if err := network.validate(); err != nil {
			fmt.Fprintln(os.Stderr, flags.Name()+":", err)
			return exitUsage
		}
		if network.set() && (serve.choice() == nil || !*serve.choice()) {
			fmt.Fprintln(os.Stderr, flags.Name()+": --port and --proxy-origin need --serve")
			return exitUsage
		}
		return runServiceInstall(*session, recipients, observer, serve.choice(), *asJSON, *metricsOut, network)
	case "status":
		return runServiceStatus(*asJSON)
	case "restart":
		return runServiceRestart(*asJSON)
	default:
		return runServiceUninstall(*asJSON)
	}
}

const boardServiceUsage = `usage: amq-board service install [--metrics-out FILE] [--session <name>] [--as <observer> [--notify <handles>]] [--serve[=<bool>] [--port <n>] [--proxy-origin <https origin>]] [--json]
       amq-board service status [--json]
       amq-board service restart [--json]
       amq-board service uninstall [--json]
`

type boardServeOption struct{ set, value bool }

func (o *boardServeOption) String() string   { return strconv.FormatBool(o.value) }
func (o *boardServeOption) IsBoolFlag() bool { return true }
func (o *boardServeOption) Set(raw string) error {
	value, err := strconv.ParseBool(raw)
	if err != nil {
		return err
	}
	o.set, o.value = true, value
	return nil
}
func (o *boardServeOption) choice() *bool {
	if !o.set {
		return nil
	}
	return &o.value
}

// serviceProject is the working directory saved in the service.
func serviceProject() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(dir)
}

// A login service resolves its route from the project and its fixed arguments.
func loginBoardEnv(dir string) board.Env {
	var runner execRunner
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "AM_") {
			runner.amqEnv = append(runner.amqEnv, entry)
		}
	}
	return newEnv(dir, runner)
}

// Resolve the command on the same PATH its children will inherit. Go's
// exec.Command otherwise looks up an unqualified name on the caller's PATH.
func servicePreflightEnv(dir, path string) (board.Env, error) {
	env := loginBoardEnv(dir)
	runner := env.Run.(execRunner)
	for _, bin := range filepath.SplitList(path) {
		if amq, err := exec.LookPath(filepath.Join(bin, "amq")); err == nil {
			runner.amqExe = amq
			runner.amqEnv = append(runner.amqEnv, "PATH="+path) // os/exec takes the last value
			env.Run = runner
			return env, nil
		}
	}
	return board.Env{}, fmt.Errorf("amq is missing from the service PATH %s; install amq in a directory on that PATH", path)
}

func runServiceInstall(session string, recipients []string, observer string, serveChoice *bool, asJSON bool, metricsOut string, network serveNetwork) int {
	withServe := serveChoice != nil && *serveChoice
	notify := strings.Join(recipients, ",")
	dir, err := serviceProject()
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board:", err)
		return exitGeneral
	}
	exe, warning, err := boardStableExecutable()
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board:", err)
		return exitActionRequired
	}
	pathEnv := loginservice.PATH(exe)
	env, err := servicePreflightEnv(dir, pathEnv)
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board:", err)
		return exitActionRequired
	}
	// The store must be initialized already; install never creates one.
	ctx := context.Background()
	store, env, err := resolveBoardSession(ctx, env, session)
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board:", err)
		return exitcode.GetExitCode(err)
	}
	// Verify the full publication before changing the login service. Its
	// evidence grows with the project history and can outlast a view read.
	published, err := store.ReadContext(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board:", err)
		return exitGeneral
	}
	route, err := readBoardContext(ctx, env)
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board:", err)
		return exitGeneral
	}
	var digestRoute *dailyDigestRoute
	if observer != "" {
		cfg, warnings := loadConfig(dir)
		for _, configWarning := range warnings {
			fmt.Fprintln(os.Stderr, "amq-board: config:", configWarning)
		}
		if cfg.Board.DailyDigest != "" {
			resolved, resolveErr := resolveDailyDigestRoute(published, cfg.Board, time.Now(), store.Freshness(), recipients, observer, route.Session)
			if resolveErr != nil {
				digestRoute = &dailyDigestRoute{Error: resolveErr.Error()}
			} else {
				digestRoute = &resolved
			}
		}
	}
	if observer != "" {
		roster, err := notifyRoster(ctx, env)
		if err == nil {
			err = board.ValidateNotifyRoster(route.Session, observer, recipients, roster)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "amq-board: %v; choose distinct handles registered in this session, or select their session with --session\n", err)
			return exitActionRequired
		}
	}
	u := boardServiceUnit(storeDigest(store.Dir))
	previous, err := readBoardInstallation(u)
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board:", err)
		return exitActionRequired
	}
	path, before := previous.path, previous.file
	prior, err := installedBoardInDirectory(dir, path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board:", err)
		return exitActionRequired
	}
	if metricsOut == "" {
		// Like the page unit, a plain reinstall keeps the installed export. The
		// path in the unit of the current store wins over one of another store.
		metricsOut = cmp.Or(installedMetricsOut(before), installedMetricsOut(prior.file))
		if metricsOut != "" {
			// The board must start without its export, so this is no refusal.
			if _, err := validateMetricsOutPath(metricsOut); err != nil {
				kept := fmt.Sprintf("the service keeps --metrics-out %s, but cannot write it now: %v", metricsOut, err)
				if warning != "" {
					kept = warning + "; " + kept
				}
				warning = kept
			}
		}
	}
	configureWatch(&u, dir, exe, session, notify, observer, filepath.Join(store.Dir, "watch.log"))
	if metricsOut != "" {
		u.Args = append(u.Args, "--metrics-out", metricsOut)
	}
	u.PathEnv, u.HasPathEnv = pathEnv, true
	content, err := u.Content()
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board:", err)
		return exitActionRequired
	}
	installedServe, err := locateBoardServe(dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board:", err)
		return exitActionRequired
	}
	serveManaged := withServe || serveChoice == nil && installedServe.file.Owned
	if runtime.GOOS == "darwin" && serveManaged {
		// A failed page-log preflight must leave both units untouched.
		if err := ensureBoardServeLog(filepath.Join(store.Dir, "serve.log")); err != nil {
			fmt.Fprintln(os.Stderr, "amq-board:", err)
			return exitActionRequired
		}
	}
	// The service manager owns its unit directory, which may be a link.
	if _, err := fsq.WriteFileAtomicFollowLinks(filepath.Dir(path), filepath.Base(path), content, 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "amq-board:", err)
		return exitActionRequired
	}
	if prior.file.Owned {
		if err := prior.remove(); err != nil {
			fmt.Fprintf(os.Stderr, "amq-board: could not retire %s: %v; retry amq-board service install\n", prior.path, err)
			return exitActionRequired
		}
	}
	started, err := u.Load(path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "amq-board: wrote %s but could not start it: %v; retry amq-board service install\n", path, err)
		return exitActionRequired
	}
	serveStarted := false
	servePath := ""
	if serveManaged {
		serveUnit := boardServeUnit(storeDigest(store.Dir))
		previousServe, err := readBoardInstallation(serveUnit)
		if err != nil {
			fmt.Fprintln(os.Stderr, "amq-board:", err)
			return exitActionRequired
		}
		servePath = previousServe.path
		priorServe, err := installedServeInDirectory(dir, servePath)
		if err != nil {
			fmt.Fprintln(os.Stderr, "amq-board:", err)
			return exitActionRequired
		}
		configureServe(&serveUnit, dir, exe, session, filepath.Join(store.Dir, "serve.log"))
		// A plain reinstall keeps the installed address, like the metrics path.
		installedNetwork := installedServeNetwork(previousServe.file)
		if len(installedNetwork) == 0 {
			installedNetwork = installedServeNetwork(priorServe.file)
		}
		serveUnit.Args = append(serveUnit.Args, network.over(installedNetwork)...)
		serveUnit.PathEnv, serveUnit.HasPathEnv = pathEnv, true
		content, err := serveUnit.Content()
		if err != nil {
			fmt.Fprintln(os.Stderr, "amq-board:", err)
			return exitActionRequired
		}
		if _, err := fsq.WriteFileAtomicFollowLinks(filepath.Dir(servePath), filepath.Base(servePath), content, 0o644); err != nil {
			fmt.Fprintln(os.Stderr, "amq-board:", err)
			return exitActionRequired
		}
		if priorServe.file.Owned {
			if err := priorServe.remove(); err != nil {
				fmt.Fprintf(os.Stderr, "amq-board: could not retire %s: %v; retry amq-board service install\n", priorServe.path, err)
				return exitActionRequired
			}
		}
		serveStarted, err = serveUnit.Load(servePath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "amq-board: wrote %s but could not start it: %v; retry amq-board service install\n", servePath, err)
			return exitActionRequired
		}
	} else if serveChoice != nil {
		if installedServe.file.Owned {
			if err := installedServe.remove(); err != nil {
				fmt.Fprintf(os.Stderr, "amq-board: could not remove the board page service: %v\n", err)
				return exitActionRequired
			}
		}
	}
	if asJSON {
		result := map[string]any{"installed": true, "replaced": before.Owned || prior.file.Owned, "project": route.Project, "session": route.Session,
			"store": board.ProjectLabel("", store.Dir), "started": started,
			"path": board.ProjectLabel("", path), "dir": board.ProjectLabel(route.Project, dir),
			"executable": board.ProjectLabel("", exe), "notify": notify, "as": observer, "warning": warning}
		if serveManaged {
			result["serve_started"], result["serve_path"], result["store_digest"] = serveStarted, board.ProjectLabel("", servePath), storeDigest(store.Dir)
		}
		if digestRoute != nil {
			result["daily_digest"] = digestRoute
		}
		_ = json.NewEncoder(os.Stdout).Encode(result)
		return 0
	}
	if prior.file.Owned {
		fmt.Printf("Replaced %s, installed for another board store.\n", board.ProjectLabel("", prior.path))
	}
	if before.Owned && before.Dir == dir {
		fmt.Printf("Reinstalled the login service for store %s.\n", board.ProjectLabel("", store.Dir))
	} else if before.Owned {
		fmt.Printf("Replaced the login service for store %s (working directory %s, previously %s).\n", board.ProjectLabel("", store.Dir), board.ProjectLabel(route.Project, dir), board.ProjectLabel("", before.Dir))
	}
	if started {
		fmt.Printf("Installed and started %s: amq-board sync --watch also starts at each login.\n", board.ProjectLabel("", path))
	} else {
		fmt.Printf("Wrote %s: amq-board sync --watch starts at the next login. There is no login session to start it in now.\n", board.ProjectLabel("", path))
	}
	project := board.ProjectLabel(route.Project, dir)
	if digestRoute != nil {
		if digestRoute.Error != "" {
			fmt.Printf("Daily digest route is unresolved: %s.\n", digestRoute.Error)
		} else {
			fmt.Printf("Daily digest goes to %s (%s).\n", strings.Join(digestRoute.Recipients, ","), digestRoute.Source)
		}
	}
	if len(recipients) > 0 {
		fmt.Printf("Floor notices go to %s of %s.\n", board.SessionDescription(route.Session), project)
	} else {
		fmt.Printf("Board route is %s of %s. Floor notices are disabled.\n", board.SessionDescription(route.Session), project)
	}
	if serveManaged {
		if serveStarted {
			fmt.Printf("Installed and started %s: amq-board serve also starts at each login.\n", board.ProjectLabel("", servePath))
		} else {
			fmt.Printf("Wrote %s: amq-board serve starts at the next login.\n", board.ProjectLabel("", servePath))
		}
		fmt.Println("Run amq-board service status for the current board URL.")
	}
	if warning != "" {
		fmt.Printf("Warning: %s.\n", warning)
	}
	return 0
}

// serviceState is the state of one project's login service.
type serviceState struct {
	State                string // missing, current or stale
	Reason               string
	Fix                  string
	Dir                  string
	Path                 string
	Exe                  string
	Version              string
	Notice               string
	LogPath              string
	PathEnv              string
	Session              string
	Running              bool
	Notify               string
	As                   string
	MetricsOut           string
	StoreDigest          string
	requestedStoreDigest string
	otherStore           bool
	Serve                serveServiceState
}

type serveServiceState struct {
	State, Reason, Fix, Dir, Path, Exe, Version string
	PathEnv                                     string
	Session, LogPath, Record, StoreDigest, URL  string
	Running                                     bool
	otherStore                                  bool
}

func runServiceStatus(asJSON bool) int {
	st, err := inspectBoardService(execRunner{})
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board:", err)
		return exitActionRequired
	}
	st.Serve, err = inspectBoardServeForStore(execRunner{}, st.requestedStoreDigest)
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board:", err)
		return exitActionRequired
	}
	dir, err := serviceProject()
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board:", err)
		return exitActionRequired
	}
	session, sessionKnown := st.Session, st.Session != ""
	project := ""
	if st.State != "missing" {
		if env, err := servicePreflightEnv(st.Dir, st.PathEnv); err == nil {
			if route, err := readBoardContext(context.Background(), env); err == nil {
				project = route.Project
				if !sessionKnown {
					session, sessionKnown = route.Session, true
				}
			}
		}
	}
	routes := inspectReviewRoutes(dir, st, session, sessionKnown)
	if asJSON {
		result := map[string]any{
			"state": st.State, "reason": st.Reason, "fix": st.Fix,
			"dir": board.ProjectLabel(project, st.Dir), "path": board.ProjectLabel("", st.Path), "executable": board.ProjectLabel("", st.Exe),
			"service_path":  st.PathEnv,
			"review_routes": routes,
			"version":       st.Version, "notice": st.Notice, "session": st.Session, "running": st.Running, "notify": st.Notify, "as": st.As,
			"metrics_out": st.MetricsOut,
		}
		if st.Serve.State != "missing" {
			result["serve"] = map[string]any{
				"state": st.Serve.State, "reason": st.Serve.Reason, "fix": st.Serve.Fix,
				"dir": board.ProjectLabel(project, st.Serve.Dir), "path": board.ProjectLabel("", st.Serve.Path),
				"executable": board.ProjectLabel("", st.Serve.Exe), "version": st.Serve.Version, "session": st.Serve.Session, "running": st.Serve.Running,
				"store_digest": st.Serve.StoreDigest, "service_path": st.Serve.PathEnv,
			}
		}
		_ = json.NewEncoder(os.Stdout).Encode(result)
		return 0
	}
	for _, route := range routes {
		fmt.Printf("Reviewer route for %s (%s): %s. %s\n", route.Repository, route.Route, route.State, route.Detail)
		if route.Fix != "" {
			fmt.Println("Remedy:", route.Fix)
		}
		fmt.Println(route.Eligibility)
	}
	if st.State == "missing" {
		if len(routes) > 0 {
			fmt.Println("No watch login service for this project.")
			printBoardServeStatus(st.Serve)
		} else if st.Serve.State == "missing" {
			fmt.Println("No login service for this project. Run amq-board service install.")
		} else {
			fmt.Println("No watch login service for this project. Run amq-board service install.")
			printBoardServeStatus(st.Serve)
		}
		return 0
	}
	fmt.Printf("Login service %s: %s (running: %v).\n", board.ProjectLabel("", st.Path), st.State, st.Running)
	if st.Reason != "" {
		fmt.Printf("%s.", st.Reason)
		if st.Fix != "" {
			fmt.Printf(" Run %s.", st.Fix)
		}
		fmt.Println()
	} else if st.Fix != "" {
		fmt.Printf("Run %s.\n", st.Fix)
	}
	if st.Exe != "" {
		fmt.Printf("Runs %s (%s).\n", board.ProjectLabel("", st.Exe), st.Version)
	}
	if st.PathEnv != "" {
		fmt.Printf("Service PATH: %s\n", st.PathEnv)
	}
	if st.Notice != "" {
		fmt.Println(st.Notice)
	}
	if sessionKnown {
		fmt.Printf("Route: %s.\n", board.SessionDescription(session))
	} else {
		fmt.Println("Route: project login route (unavailable).")
	}
	if st.Notify != "" {
		fmt.Printf("Floor notices: --as %s --notify %s.\n", st.As, st.Notify)
	} else if st.As != "" {
		fmt.Printf("Observer: --as %s.\n", st.As)
	}
	if st.MetricsOut != "" {
		fmt.Printf("Metrics: --metrics-out %s\n", st.MetricsOut)
	}
	printBoardServeStatus(st.Serve)
	return 0
}

func printBoardServeStatus(st serveServiceState) {
	if st.State == "missing" {
		return
	}
	fmt.Printf("Page service %s: %s (running: %v).\n", board.ProjectLabel("", st.Path), st.State, st.Running)
	if st.Reason != "" {
		fmt.Printf("%s.\n", st.Reason)
	}
	if st.Fix != "" {
		fmt.Printf("Run %s.\n", st.Fix)
	}
	if st.URL != "" {
		fmt.Printf("Board URL: %s\n", st.URL)
	} else {
		fmt.Printf("Board discovery record: %s\n", board.ProjectLabel("", st.Record))
	}
	if st.PathEnv != "" {
		fmt.Printf("Service PATH: %s\n", st.PathEnv)
	}
}

type servicePublisher struct {
	version  string
	stateDir string
	capable  bool
	known    bool
}

// servicePublisherEvidence reads the store that the unit's marker names and
// never substitutes the installed executable for the publisher's evidence.
func servicePublisherEvidence(dir, pathEnv, session, marker string) servicePublisher {
	env, err := servicePreflightEnv(dir, pathEnv)
	if err != nil {
		return servicePublisher{}
	}
	store, _, err := resolveBoardSession(context.Background(), env, session)
	if err != nil {
		return servicePublisher{}
	}
	digest := storeDigest(store.Dir)
	if marker != boardUnitMarker+digest && marker != boardServeUnitMarker+digest {
		return servicePublisher{}
	}
	publisher := servicePublisher{stateDir: store.Dir}
	state, err := store.ReadView(context.Background())
	if err != nil {
		return publisher
	}
	publisher.version, publisher.capable, publisher.known = state.Input.Version, state.Input.SelfRefresh, true
	return publisher
}

func boardNoSelfUpgrade(args []string) bool {
	for _, arg := range args {
		if arg == "--no-self-upgrade" {
			return true
		}
	}
	return false
}

func runningImageRemedy(u loginservice.Unit, installedExe, processKey string, noSelfUpgrade bool, publisher func() servicePublisher) (string, string, bool) {
	matched, probeErr := u.RunningImageMatches(installedExe)
	if probeErr == nil && matched {
		return "", "", true
	}
	if probeErr != nil {
		return "running binary unknown", "amq-board service restart", false
	}
	runningVersion, err := u.RunningImageVersion()
	if err != nil {
		return "running binary unknown", "amq-board service restart", false
	}
	evidence := publisher()
	decision := selfupgrade.Decision{}
	if evidence.stateDir != "" && processKey != "" {
		decision = selfupgrade.CheckInstalledRefresh(selfupgrade.Config{
			ProcessKey: processKey, Locator: installedExe, RunningVersion: runningVersion,
			StateDir: evidence.stateDir, NoSelfUpgrade: noSelfUpgrade,
		}, boardSelfRefreshCapable(runningVersion), time.Now())
	}
	return imageDriftRemedy(probeErr, matched, decision)
}

func imageDriftRemedy(probeErr error, matched bool, refresh selfupgrade.Decision) (reason, fix string, keepNotice bool) {
	if probeErr == nil && matched {
		return "", "", true
	}
	if probeErr != nil {
		return "running binary unknown", "amq-board service restart", false
	}
	if refresh.State == selfupgrade.StateReady {
		return "refresh pending: running binary differs from disk", "", true
	}
	return "restart needed: running binary differs from disk", "amq-board service restart", false
}

func boardBinaryVersion(runner board.Runner, dir, exe string) string {
	if !filepath.IsAbs(exe) {
		return "invalid executable path"
	}
	if _, err := os.Stat(exe); errors.Is(err, os.ErrNotExist) {
		return "binary missing"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := runner.RunLimited(ctx, dir, []string{exe, "--version"}, 4096)
	if err != nil {
		return "version unavailable"
	}
	return strings.TrimSpace(string(out))
}

type boardInstallation struct {
	unit                 loginservice.Unit
	path                 string
	file                 loginservice.Installed
	otherStore           bool
	requestedStoreDigest string // Resolved project store, not a predecessor in cwd.
}

func readBoardInstallation(u loginservice.Unit) (boardInstallation, error) {
	path, err := u.Path()
	if err != nil {
		return boardInstallation{}, err
	}
	file, err := u.Installed(path)
	return boardInstallation{unit: u, path: path, file: file}, err
}

// locateBoardService uses the canonical store when available. If the route
// or store is gone, only an installed unit naming this exact cwd qualifies.
func locateBoardService(dir string) (boardInstallation, error) {
	return locateBoardUnit(dir, false)
}

func locateBoardServe(dir string) (boardInstallation, error) {
	return locateBoardUnit(dir, true)
}

func locateBoardUnit(dir string, serve bool) (boardInstallation, error) {
	unitForDigest := boardServiceUnit
	scan := installedBoardInDirectory
	if serve {
		unitForDigest, scan = boardServeUnit, installedServeInDirectory
	}
	store, err := resolveStore(context.Background(), loginBoardEnv(dir))
	if err == nil {
		info, err := os.Lstat(store.Dir)
		if err == nil && info.IsDir() {
			requested := storeDigest(store.Dir)
			current, err := readBoardInstallation(unitForDigest(requested))
			if err != nil {
				return boardInstallation{}, err
			}
			current.requestedStoreDigest = requested
			prior, err := scan(dir, current.path)
			if err != nil {
				return boardInstallation{}, err
			}
			if prior.file.Owned {
				prior.otherStore = true
				prior.requestedStoreDigest = requested
				return prior, nil
			}
			return current, nil
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return boardInstallation{}, err
		}
	}
	return scan(dir, "")
}

var boardStoreMarker = regexp.MustCompile(`(?m)^(?:# |<!-- )` + boardUnitMarker + `([0-9a-f]{64})(?: -->)?$`)
var boardServeStoreMarker = regexp.MustCompile(`(?m)^(?:# |<!-- )` + boardServeUnitMarker + `([0-9a-f]{64})(?: -->)?$`)

func installedBoardInDirectory(dir, exclude string) (boardInstallation, error) {
	return installedBoardUnitInDirectory(dir, exclude, false)
}

func installedServeInDirectory(dir, exclude string) (boardInstallation, error) {
	return installedBoardUnitInDirectory(dir, exclude, true)
}

func installedBoardUnitInDirectory(dir, exclude string, serve bool) (boardInstallation, error) {
	unitForDigest, unitName, marker := boardServiceUnit, boardUnitName, boardStoreMarker
	if serve {
		unitForDigest, unitName, marker = boardServeUnit, boardServeUnitName, boardServeStoreMarker
	}
	// Limit the scan to board unit names, even when HOME contains glob characters.
	probe := unitName(strings.Repeat("[0-9a-f]", 8))
	pattern, err := probe.Path()
	if err != nil {
		return boardInstallation{}, err
	}
	unitDir := filepath.Dir(pattern)
	entries, err := os.ReadDir(unitDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return boardInstallation{}, err
	}
	var found boardInstallation
	for _, entry := range entries {
		if matched, _ := filepath.Match(filepath.Base(pattern), entry.Name()); !matched || entry.IsDir() {
			continue
		}
		path := filepath.Join(unitDir, entry.Name())
		if path == exclude {
			continue
		}
		inst, err := probe.Installed(path)
		if err != nil {
			return boardInstallation{}, err
		}
		if !inst.Owned || inst.Dir != dir {
			continue
		}
		match := marker.FindSubmatch(inst.Raw)
		if match == nil {
			return boardInstallation{}, fmt.Errorf("invalid store identity in %s", path)
		}
		u := unitForDigest(string(match[1]))
		expected, err := u.Path()
		if err != nil || path != expected {
			return boardInstallation{}, fmt.Errorf("store identity does not match unit name %s", path)
		}
		if found.file.Owned {
			return boardInstallation{}, fmt.Errorf("both %s and %s name working directory %s; inspect the installed units", found.path, path, dir)
		}
		found = boardInstallation{unit: u, path: path, file: inst}
	}
	return found, nil
}

// installedMetricsOut returns the metrics path of an installed watch unit.
func installedMetricsOut(inst loginservice.Installed) string {
	for i, arg := range inst.Args {
		if arg == "--metrics-out" && i+1 < len(inst.Args) {
			return inst.Args[i+1]
		}
	}
	return ""
}

func inspectBoardService(runner board.Runner) (serviceState, error) {
	dir, err := serviceProject()
	if err != nil {
		return serviceState{}, err
	}
	installation, err := locateBoardService(dir)
	u, path, inst := installation.unit, installation.path, installation.file
	st := serviceState{
		Dir: dir, Path: path, State: "missing", StoreDigest: strings.TrimPrefix(u.Marker, boardUnitMarker),
		requestedStoreDigest: installation.requestedStoreDigest,
		otherStore:           installation.otherStore,
	}
	if err != nil {
		return st, err
	}
	if !inst.Owned {
		return st, nil
	}
	// The log path is launchd's StandardOutPath. It lives under the store, not
	// necessarily under this directory, so read it back from the unit itself.
	st.Dir, st.LogPath, st.PathEnv = inst.Dir, inst.LogPath, inst.PathEnv

	st.Exe = inst.Exe
	st.Version = boardBinaryVersion(runner, inst.Dir, st.Exe)
	st.Running = u.Running() == nil
	st.MetricsOut = installedMetricsOut(inst)
	for i, arg := range inst.Args {
		if arg == "--session" && i+1 < len(inst.Args) {
			st.Session = inst.Args[i+1]
		}
		if arg == "--notify" && i+1 < len(inst.Args) {
			st.Notify = inst.Args[i+1]
		}
		if arg == "--as" && i+1 < len(inst.Args) {
			st.As = inst.Args[i+1]
		}
	}
	if installation.otherStore {
		st.State, st.Reason, st.Fix = "stale", "installed for another board store", "amq-board service install"
		return st, nil
	}
	exe, _, err := boardStableExecutable()
	if err != nil {
		return st, err
	}
	if !inst.HasPathEnv {
		st.State, st.Fix = "stale", "amq-board service install"
		return st, nil
	}
	configureWatch(&u, st.Dir, exe, st.Session, st.Notify, st.As, st.LogPath)
	if st.MetricsOut != "" {
		u.Args = append(u.Args, "--metrics-out", st.MetricsOut)
	}
	u.PathEnv, u.HasPathEnv = inst.PathEnv, true
	content, err := u.Content()
	if err != nil {
		return st, err
	}
	if loginservice.SameDefinition(inst.Raw, content) {
		st.State = "current"
	} else {
		st.State, st.Fix = "stale", "amq-board service install"
	}
	publisher := servicePublisherEvidence(st.Dir, st.PathEnv, st.Session, u.Marker)
	st.Notice = "publisher version unavailable"
	if publisher.known {
		st.Notice = OlderPublisherNoticeWithCapability(publisher.version, version, publisher.capable)
	}
	if st.Running && st.State == "current" {
		reason, fix, keepNotice := runningImageRemedy(u, exe, "board-watch", boardNoSelfUpgrade(inst.Args), func() servicePublisher { return publisher })
		if reason != "" {
			st.State, st.Reason, st.Fix = "stale", reason, fix
			if !keepNotice {
				st.Notice = ""
			}
		}
	}
	return st, nil
}

func inspectBoardServe(runner board.Runner) (serveServiceState, error) {
	return inspectBoardServeForStore(runner, "")
}

func inspectBoardServeForStore(runner board.Runner, digest string) (serveServiceState, error) {
	dir, err := serviceProject()
	if err != nil {
		return serveServiceState{}, err
	}
	// Reuse the watch unit's resolved store instead of running `amq env` again.
	installation := boardInstallation{}
	if digest != "" {
		current, readErr := readBoardInstallation(boardServeUnit(digest))
		if readErr != nil {
			return serveServiceState{}, readErr
		}
		installation = current
		if !current.file.Owned {
			prior, priorErr := installedServeInDirectory(dir, current.path)
			if prior.path != "" {
				installation, installation.otherStore = prior, true
			}
			err = priorErr
		}
	} else {
		// A discovered unit is not proof of the requested store.
		installation, err = installedServeInDirectory(dir, "")
	}
	u, path, inst := installation.unit, installation.path, installation.file
	st := serveServiceState{Dir: dir, Path: path, State: "missing", Record: serveRecordPath(), otherStore: installation.otherStore}
	if st.Record == "" {
		st.Record = "~/.amq/board/serve.json"
	}
	if err != nil {
		return st, err
	}
	if !inst.Owned {
		return st, nil
	}
	st.Dir, st.LogPath, st.PathEnv = inst.Dir, inst.LogPath, inst.PathEnv
	st.Exe, st.Version = inst.Exe, boardBinaryVersion(runner, inst.Dir, inst.Exe)
	st.Running = u.Running() == nil
	for i, arg := range inst.Args {
		if arg == "--session" && i+1 < len(inst.Args) {
			st.Session = inst.Args[i+1]
		}
	}
	st.StoreDigest = strings.TrimPrefix(u.Marker, boardServeUnitMarker)
	if installation.otherStore {
		st.State, st.Reason, st.Fix = "stale", "installed for another board store", "amq-board service install --serve=true"
		return st, nil
	}
	if digest == "" {
		st.Reason = "requested store is unresolved; page URL withheld"
	} else if st.Running {
		if pid, ok := u.ProcessID(); ok {
			record, recordPath, found := serveRecordForStore(digest, pid)
			if recordPath != "" {
				st.Record = recordPath
			}
			if found && boardServeProcessMatches(u, record) {
				st.URL = boardServeStatusURL(record)
			}
		}
	}
	exe, _, err := boardStableExecutable()
	if err != nil {
		return st, err
	}
	if !inst.HasPathEnv {
		st.State, st.Fix = "stale", "amq-board service install --serve=true"
		return st, nil
	}
	configureServe(&u, st.Dir, exe, st.Session, st.LogPath)
	u.Args = append(u.Args, installedServeNetwork(inst)...)
	u.PathEnv, u.HasPathEnv = inst.PathEnv, true
	content, err := u.Content()
	if err != nil {
		return st, err
	}
	if loginservice.SameDefinition(inst.Raw, content) {
		st.State = "current"
	} else {
		st.State, st.Fix = "stale", "amq-board service install --serve=true"
	}
	if st.Running && st.State == "current" {
		publisher := func() servicePublisher {
			evidence := servicePublisherEvidence(st.Dir, st.PathEnv, st.Session, u.Marker)
			home, err := amqhome.Dir()
			if err != nil {
				evidence.stateDir = ""
				return evidence
			}
			evidence.stateDir = filepath.Join(home, "board")
			return evidence
		}
		processKey := ""
		if pid, ok := u.ProcessID(); ok {
			processKey = fmt.Sprintf("board-serve.%d", pid)
		}
		reason, fix, _ := runningImageRemedy(u, exe, processKey, boardNoSelfUpgrade(inst.Args), publisher)
		if reason != "" {
			st.State, st.Reason, st.Fix = "stale", reason, fix
		}
	}
	return st, nil
}

func boardServeProcessMatches(u loginservice.Unit, r serveRecord) bool {
	pid, ok := u.ProcessID()
	if !ok || r.PID != pid || r.ProcessStart == "" {
		return false
	}
	owner, err := launch.HolderOf(pid)
	return err == nil && owner.ProcessStart == r.ProcessStart
}

// boardServeIPv4Only confirms that the published IPv4 board is live and has
// no working localhost proof. A missing or stale record permits standalone
// registration on the registration page's own localhost listener.
func boardServeIPv4Only(ctx context.Context, r serveRecord) bool {
	target := boardServeStatusURL(r)
	parsed, err := url.Parse(target)
	if err != nil || parsed.Hostname() != "127.0.0.1" {
		return false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target+"model.json", nil)
	if err != nil {
		return false
	}
	client := &http.Client{
		Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true},
		Timeout:   500 * time.Millisecond,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	response, err := client.Do(req)
	if err != nil {
		return false
	}
	_ = response.Body.Close()
	return response.StatusCode == http.StatusOK
}

func boardServeStatusURL(r serveRecord) string {
	if !isHex32(r.Token) || loginservice.HasControl(r.URL) {
		return ""
	}
	parsed, err := url.Parse(r.URL)
	// Records use the released IPv4 form; transitional serves used localhost.
	if err != nil || parsed.Scheme != "http" || (parsed.Hostname() != "localhost" && parsed.Hostname() != "127.0.0.1") || parsed.User != nil || parsed.Opaque != "" || parsed.Path != "" || parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" {
		return ""
	}
	port, err := strconv.Atoi(parsed.Port())
	if err != nil || port < 1 || port > 65535 {
		return ""
	}
	base := fmt.Sprintf("http://%s:%d", parsed.Hostname(), port)
	if r.URL != base {
		return ""
	}
	if boardServeLocalhostProven(r.Token, port) {
		base = fmt.Sprintf("http://localhost:%d", port)
	} else {
		base = fmt.Sprintf("http://127.0.0.1:%d", port)
	}
	return base + "/" + r.Token + "/"
}

// boardServeLocalhostProven distinguishes a new dual-loopback serve from a
// released IPv4-only serve without changing the sealed record. It sends no
// token: only the board that holds the token and the [::1] listener can
// answer the random challenge for that listener address.
func boardServeLocalhostProven(token string, port int) bool {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return false
	}
	nonce := hex.EncodeToString(raw[:])
	address := net.JoinHostPort("::1", strconv.Itoa(port))
	req, err := http.NewRequest(http.MethodGet, "http://"+address+board.LoopbackProofPath+"?"+nonce, nil)
	if err != nil {
		return false
	}
	req.Host = net.JoinHostPort("localhost", strconv.Itoa(port))
	transport := &http.Transport{
		Proxy:             nil,
		DialContext:       (&net.Dialer{Timeout: 250 * time.Millisecond}).DialContext,
		DisableKeepAlives: true,
	}
	client := &http.Client{
		Transport: transport,
		Timeout:   500 * time.Millisecond,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	response, err := client.Do(req)
	if err != nil {
		return false
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(response.Body, 65))
	return err == nil && response.StatusCode == http.StatusOK &&
		hmac.Equal(body, []byte(board.LoopbackProof(token, address, nonce)))
}

func runServiceUninstall(asJSON bool) int {
	dir, err := serviceProject()
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board:", err)
		return exitGeneral
	}
	installation, err := locateBoardService(dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board:", err)
		return exitActionRequired
	}
	serveInstallation, err := locateBoardServe(dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board:", err)
		return exitActionRequired
	}
	if !installation.file.Owned && !serveInstallation.file.Owned {
		if asJSON {
			_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"removed": false, "path": board.ProjectLabel("", installation.path)})
			return 0
		}
		fmt.Println("No login service for this project.")
		return 0
	}
	if installation.file.Owned {
		if err := installation.remove(); err != nil {
			fmt.Fprintf(os.Stderr, "amq-board: %v; retry amq-board service uninstall\n", err)
			return exitActionRequired
		}
	}
	if serveInstallation.file.Owned {
		if err := serveInstallation.remove(); err != nil {
			fmt.Fprintf(os.Stderr, "amq-board: %v; retry amq-board service uninstall\n", err)
			return exitActionRequired
		}
	}
	if asJSON {
		removedPath := installation.path
		if !installation.file.Owned {
			removedPath = serveInstallation.path
		}
		result := map[string]any{"removed": true, "path": board.ProjectLabel("", removedPath)}
		if serveInstallation.file.Owned {
			result["serve_path"] = board.ProjectLabel("", serveInstallation.path)
		}
		_ = json.NewEncoder(os.Stdout).Encode(result)
		return 0
	}
	if installation.file.Owned {
		fmt.Printf("Stopped and removed %s.\n", board.ProjectLabel("", installation.path))
	}
	if serveInstallation.file.Owned {
		fmt.Printf("Stopped and removed %s.\n", board.ProjectLabel("", serveInstallation.path))
	}
	return 0
}

func (i boardInstallation) remove() error {
	if err := i.unit.Unload(); err != nil {
		return fmt.Errorf("could not stop service: %w", err)
	}
	if logPath := i.file.LogPath; logPath != "" {
		// Only remove this role's output files in its own board store.
		storeDir := filepath.Dir(logPath)
		logName := "watch.log"
		marker := boardUnitMarker
		if i.unit.Marker == boardServeUnitMarker+storeDigest(storeDir) {
			logName, marker = "serve.log", boardServeUnitMarker
		}
		if !filepath.IsAbs(logPath) || filepath.Clean(logPath) != logPath || !strings.HasSuffix(logPath, "/extensions/board/"+logName) ||
			i.unit.Marker != marker+storeDigest(storeDir) {
			return fmt.Errorf("unexpected board log path %q; inspect %s", logPath, i.path)
		}
		for _, suffix := range []string{"", ".1", ".lock"} {
			if err := os.Remove(logPath + suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	return i.unit.Remove(i.path)
}
