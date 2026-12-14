//go:build unix

package zapprocess

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const psStartLayout = "Mon Jan _2 15:04:05 2006"

func listProcesses(ctx context.Context) ([]process, error) {
	// ucomm is the kernel's executable basename, independent of argv0. This
	// matters when argv0 contains spaces or was changed by the process.
	cmd := exec.CommandContext(ctx, "ps", "-axo", "pid=,lstart=,ucomm=,command=")
	cmd.Env = []string{"LC_ALL=C"}
	cmd.WaitDelay = time.Second
	output, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	return parseProcessList(output)
}

func parseProcessList(output []byte) ([]process, error) {
	var processes []process
	var parseErrors int
	scanner := bufio.NewScanner(bytes.NewReader(output))
	// An argv can be large, but an unbounded token would make this read-only
	// scan an allocation target. Refuse rather than truncate a process row.
	scanner.Buffer(make([]byte, 4096), 1<<20)
	for scanner.Scan() {
		p, ok, err := parseProcessRow(scanner.Text())
		if err != nil {
			parseErrors++
			continue
		}
		if ok {
			processes = append(processes, p)
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read process list: %w", err)
	}
	if parseErrors != 0 {
		// An unreadable row cannot be certified as a non-AMQ process. Refuse
		// the scan instead of returning a partial, apparently clean list.
		return nil, fmt.Errorf("parse process list: %d unreadable rows", parseErrors)
	}
	return processes, nil
}

func parseProcessRow(line string) (process, bool, error) {
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return process{}, false, nil
	}
	if len(fields) < 7 {
		return process{}, false, fmt.Errorf("short process row")
	}
	pid, err := strconv.Atoi(fields[0])
	if err != nil || pid <= 0 {
		return process{}, false, fmt.Errorf("invalid process id")
	}
	executable := executableName(fields[6])
	// On Linux up executes /proc/self/exe with the installed argv0. The
	// kernel reports "exe". Treat it as a candidate, never as proof.
	if runtime.GOOS == "linux" && executable == "exe" {
		if _, ok := consumeArgv0(fields[7:], "amq-remote"); ok {
			executable = "amq-remote"
		}
	}
	if !amqFamily(executable) {
		return process{}, false, nil
	}
	p := process{pid: pid, executable: executable}
	// A nil args slice means argv0 could not be proven. The caller may still
	// pass a known-newer process, but never certify an old one from argv text.
	if args, ok := consumeArgv0(fields[7:], executable); ok {
		p.args = args
	}
	started, err := time.ParseInLocation(psStartLayout, strings.Join(fields[1:6], " "), time.Local)
	if err != nil {
		// The executable is known even when its timestamp is malformed. Keep
		// the row so the pure filter returns WRITERS_UNRESOLVED, not a generic
		// listing failure that loses the required refusal class.
		return p, true, nil
	}
	p.started = started
	p.startKnown = true
	return p, true, nil
}

func consumeArgv0(fields []string, executable string) ([]string, bool) {
	for i, field := range fields {
		if executableName(field) != executable {
			continue
		}
		// Either argv0 is exactly the executable, or the fields reconstruct
		// an executable path. Do not consume a later argument that merely
		// happens to equal the executable after a renamed argv0.
		if i != 0 && !strings.Contains(fields[0], "/") {
			return nil, false
		}
		args := fields[i+1:]
		if args == nil {
			args = []string{}
		}
		return args, true
	}
	return nil, false
}
