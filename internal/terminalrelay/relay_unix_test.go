//go:build darwin || linux

package terminalrelay

import (
	"bufio"
	"io"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"
	"golang.org/x/term"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case HelperCommand:
			os.Exit(RunHelper(os.Args[2:]))
		case "relay-target":
			if _, err := term.MakeRaw(int(os.Stdin.Fd())); err != nil {
				os.Exit(1)
			}
			_ = syscall.Kill(os.Getpid(), syscall.SIGTSTP)
			_, _ = os.Stdout.WriteString("resumed target\n")
			var data [1]byte
			if _, err := io.ReadFull(os.Stdin, data[:]); err != nil {
				os.Exit(1)
			}
			_, _ = os.Stdout.WriteString("raw byte " + string(data[:]) + "\n")
			os.Exit(23)
		case "relay-echo-target":
			line, err := bufio.NewReader(os.Stdin).ReadString('\n')
			if err != nil {
				os.Exit(1)
			}
			_, _ = os.Stdout.WriteString("got " + line)
			os.Exit(0)
		case "relay-answer-outer":
			code, err := Run(os.Args[0], []string{os.Args[0], "relay-echo-target"}, os.Environ(), func(input io.Writer) io.Writer {
				_, _ = io.WriteString(input, "answer\r")
				return endNote{os.Stdout}
			})
			if err != nil {
				_, _ = os.Stderr.WriteString(err.Error())
				os.Exit(1)
			}
			os.Exit(code)
		case "relay-outer":
			code, err := Run(os.Args[0], []string{os.Args[0], "relay-target"}, os.Environ(), func(io.Writer) io.Writer { return os.Stdout })
			if err != nil {
				_, _ = os.Stderr.WriteString(err.Error())
				os.Exit(1)
			}
			os.Exit(code)
		}
	}
	os.Exit(m.Run())
}

// P4 pre-merge review, agent-message-queue-feh (relay stop/resume): a direct
// PTY child is an orphaned group, so SIGTSTP was discarded. This real process
// boundary also checks the outer terminal is restored before the shell sees
// the stop; parser/unit tests cannot exercise kernel job control.
func TestTargetStopRestoresTerminalAndResumes(t *testing.T) {
	master, slave, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = master.Close() }()
	defer func() { _ = slave.Close() }()
	initial, err := terminalState(int(master.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(executable, "relay-outer")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_ = slave.Close()
	var waitDone chan struct{}
	defer func() {
		_ = cmd.Process.Kill()
		if waitDone == nil {
			_ = cmd.Wait()
		} else {
			<-waitDone
		}
	}()
	output := make(chan string, 1)
	var mu sync.Mutex
	var text strings.Builder
	go func() {
		buf := make([]byte, 1024)
		for {
			n, err := master.Read(buf)
			mu.Lock()
			text.Write(buf[:n])
			mu.Unlock()
			if err != nil {
				mu.Lock()
				data := text.String()
				mu.Unlock()
				output <- data
				return
			}
		}
	}()
	deadline := time.Now().Add(2 * time.Second)
	for {
		var status syscall.WaitStatus
		pid, err := syscall.Wait4(cmd.Process.Pid, &status, syscall.WUNTRACED|syscall.WNOHANG, nil)
		if err != nil {
			t.Fatal(err)
		}
		if pid != 0 {
			if status&0x7f != 0x7f {
				t.Fatalf("relay exited instead of stopping: %v", status)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("target SIGTSTP did not stop relay")
		}
		time.Sleep(5 * time.Millisecond)
	}
	stopped, err := terminalState(int(master.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(initial, stopped) {
		t.Fatalf("outer terminal configuration was not restored before stop: initial=%+v stopped=%+v", initial, stopped)
	}
	if err := cmd.Process.Signal(syscall.SIGCONT); err != nil {
		t.Fatal(err)
	}
	resumeDeadline := time.Now().Add(time.Second)
	for {
		mu.Lock()
		resumed := strings.Contains(text.String(), "resumed target")
		mu.Unlock()
		if resumed {
			break
		}
		if time.Now().After(resumeDeadline) {
			t.Fatal("target did not resume after a repeated continue")
		}
		// Darwin can report a group stop while Mach still holds the task.
		// A later continue clears that transient hold, as when a user retries fg.
		if err := cmd.Process.Signal(syscall.SIGCONT); err != nil {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := master.Write([]byte("Q")); err != nil {
		t.Fatal(err)
	}
	waitDone = make(chan struct{})
	var waitErr error
	go func() { waitErr = cmd.Wait(); close(waitDone) }()
	select {
	case <-waitDone:
		if waitErr == nil || cmd.ProcessState.ExitCode() != 23 {
			t.Fatalf("target status not preserved: %v", waitErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("relay did not resume and exit")
	}
	select {
	case data := <-output:
		if !strings.Contains(data, "raw byte Q") {
			t.Fatalf("missing resumed raw byte echo: %q", data)
		}
	case <-time.After(100 * time.Millisecond):
		t.Fatal("relay output stayed open")
	}
}

// endNote is an output side that writes a note when Run ends its output,
// and another if Run closes it.
type endNote struct{ io.Writer }

func (e endNote) EndOutput() error {
	_, err := io.WriteString(e.Writer, "output ended\n")
	return err
}

func (e endNote) Close() error {
	_, err := io.WriteString(e.Writer, "output closed\n")
	return err
}

// The output side gets the target's input, so it can answer a terminal
// query the target writes: what it writes there reaches the target's stdin.
// When the target's output ends, Run ends the output side, so a writer that
// holds bytes back can show them. Run never closes the writer, which may be
// the caller's own stdout.
func TestRunGivesTheOutputSideTheTargetInput(t *testing.T) {
	master, slave, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = master.Close() }()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(executable, "relay-answer-outer")
	// Three nested processes: a race build sleeps 1 s at each exit unless
	// told not to.
	cmd.Env = append(os.Environ(), "GORACE=atexit_sleep_ms=0")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_ = slave.Close()
	output := make(chan string, 1)
	go func() {
		data, _ := io.ReadAll(master)
		output <- string(data)
	}()
	waitDone := make(chan error, 1)
	go func() { waitDone <- cmd.Wait() }()
	select {
	case err := <-waitDone:
		if err != nil {
			t.Fatalf("relay: %v", err)
		}
	case <-time.After(3 * time.Second):
		_ = cmd.Process.Kill()
		<-waitDone
		t.Fatal("the target never read the output side's answer")
	}
	select {
	case data := <-output:
		if !strings.Contains(data, "got answer") {
			t.Fatalf("output %q, want the target to echo the answer", data)
		}
		if at := strings.Index(data, "output ended"); at < strings.Index(data, "got answer") || strings.Contains(data, "output closed") {
			t.Fatalf("output %q, want the output side ended after the target's output, and not closed", data)
		}
	case <-time.After(time.Second):
		t.Fatal("relay output stayed open")
	}
}
