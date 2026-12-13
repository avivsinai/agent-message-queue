//go:build unix

package zapprocess

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

const psStartLayout = "Mon Jan _2 15:04:05 2006"

func listProcesses(ctx context.Context) ([]process, error) {
	// command gives argv rather than the 16-character executable name. Parse
	// the fixed numeric PID and five-field lstart prefix so spaces in argv0
	// cannot change the meaning of a row.
	cmd := exec.CommandContext(ctx, "ps", "-axo", "pid=,lstart=,command=")
	cmd.WaitDelay = time.Second
	output, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	var processes []process
	var parseErrors []error
	scanner := bufio.NewScanner(bytes.NewReader(output))
	// An argv can be large, but an unbounded token would make this read-only
	// scan an allocation target. Refuse rather than truncate a process row.
	scanner.Buffer(make([]byte, 4096), 1<<20)
	for scanner.Scan() {
		line := scanner.Bytes()
		fields := strings.Fields(string(line))
		if len(fields) == 0 {
			continue
		}
		if len(fields) < 7 {
			parseErrors = append(parseErrors, fmt.Errorf("short process row"))
			continue
		}
		pid, err := strconv.Atoi(fields[0])
		if err != nil || pid <= 0 {
			parseErrors = append(parseErrors, fmt.Errorf("invalid process id"))
			continue
		}
		started, err := time.ParseInLocation(psStartLayout, strings.Join(fields[1:6], " "), time.Local)
		if err != nil {
			parseErrors = append(parseErrors, fmt.Errorf("invalid process start for pid %d", pid))
			continue
		}
		argv0 := fields[6]
		processes = append(processes, process{pid: pid, executable: argv0, args: fields[6:], started: started, startKnown: true})
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read process list: %w", err)
	}
	if len(parseErrors) != 0 {
		// An unreadable row cannot be certified as a non-AMQ process. Refuse
		// the scan instead of returning a partial, apparently clean list.
		return nil, fmt.Errorf("parse process list: %d unreadable rows", len(parseErrors))
	}
	return processes, nil
}
