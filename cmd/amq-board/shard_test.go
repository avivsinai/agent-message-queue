package main

// Most of this package's wall time is waiting for child processes and durable
// writes, in tests that cannot call t.Parallel because they set HOME, PATH,
// the working directory or a package variable. A full run therefore splits the
// tests over several copies of the test binary. Each copy has its own process
// state and runs one test at a time. The tests mostly wait, so there are two
// copies for each test that -test.parallel allows, and eight at most.

import (
	"bytes"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// shardTests runs a full test run in shards and returns its exit code. It
// reports false when this process must run the tests itself: a selected,
// listing, profiled or shuffled run, or a failure to prepare the shards.
func shardTests() (int, bool) {
	// Each shard would report its own share of the coverage.
	if testing.CoverMode() != "" {
		return 0, false
	}
	flag.Parse()
	value := func(name string) string { return flag.Lookup(name).Value.String() }
	for _, name := range []string{"test.run", "test.list", "test.bench", "test.fuzz", "test.coverprofile",
		"test.cpuprofile", "test.memprofile", "test.blockprofile", "test.mutexprofile", "test.trace"} {
		if value(name) != "" {
			return 0, false
		}
	}
	parallel, err := strconv.Atoi(value("test.parallel"))
	// -test.parallel 1 asks for one test at a time.
	if err != nil || parallel < 2 || flag.NArg() > 0 || value("test.shuffle") != "off" {
		return 0, false
	}
	// Eight shards used about one and a half processors in a full run. The
	// cap keeps a many-core machine at that measured load.
	shards := min(2*parallel, 8)
	self, err := os.Executable()
	if err != nil {
		return 0, false
	}
	// A shard must not write the parent's test log. Without that log the go
	// command does not cache the result.
	args := slices.DeleteFunc(slices.Clone(os.Args[1:]), func(arg string) bool {
		return strings.HasPrefix(arg, "-test.testlogfile")
	})
	list := exec.Command(self, append(slices.Clone(args), "-test.list=.")...)
	list.Stderr = os.Stderr
	listed, err := list.Output()
	if err != nil {
		return 0, false
	}
	names := make([][]string, shards)
	count := 0
	for _, name := range strings.Fields(string(listed)) {
		if strings.HasPrefix(name, "Test") || strings.HasPrefix(name, "Example") || strings.HasPrefix(name, "Fuzz") {
			names[count%shards] = append(names[count%shards], regexp.QuoteMeta(name))
			count++
		}
	}
	if count < shards {
		return 0, false
	}
	// Some tests write a fake amq beside the test binary, so each shard needs
	// its own directory. A copy, not a link: the service tests identify a
	// running image by its path.
	root, err := os.MkdirTemp(filepath.Dir(self), "shards-")
	if err != nil {
		return 0, false
	}
	defer func() { _ = os.RemoveAll(root) }()
	commands := make([]*exec.Cmd, shards)
	for i := range commands {
		exe := filepath.Join(root, strconv.Itoa(i), filepath.Base(self))
		if err := copyTestBinary(self, exe); err != nil {
			return 0, false
		}
		commands[i] = exec.Command(exe, append(slices.Clone(args),
			"-test.run=^("+strings.Join(names[i], "|")+")$", "-test.parallel=1")...)
	}
	type result struct {
		out []byte
		err error
	}
	results := make(chan result)
	for _, command := range commands {
		go func() {
			out, err := command.CombinedOutput()
			results <- result{out, err}
		}()
	}
	// Each shard's output is written whole, so test2json reads one test at a
	// time. Its closing PASS or FAIL line gives way to one line for the run.
	code := 0
	for range commands {
		done := <-results
		lines := bytes.SplitAfter(done.out, []byte("\n"))
		for i := len(lines) - 1; i >= 0; i-- {
			if last := strings.TrimPrefix(string(lines[i]), "\x16"); last == "PASS\n" || last == "FAIL\n" {
				lines = slices.Delete(lines, i, i+1)
				break
			}
		}
		_, _ = os.Stdout.Write(bytes.Join(lines, nil))
		if done.err != nil {
			code = 1
			_, _ = fmt.Fprintf(os.Stdout, "test shard: %v\n", done.err)
		}
	}
	marker := ""
	if value("test.v") == "test2json" {
		marker = "\x16"
	}
	verdict := "PASS"
	if code != 0 {
		verdict = "FAIL"
	}
	_, _ = fmt.Fprintln(os.Stdout, marker+verdict)
	return code, true
}

func copyTestBinary(from, to string) error {
	if err := os.Mkdir(filepath.Dir(to), 0o700); err != nil {
		return err
	}
	source, err := os.Open(from)
	if err != nil {
		return err
	}
	defer func() { _ = source.Close() }()
	target, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o700)
	if err != nil {
		return err
	}
	_, err = io.Copy(target, source)
	if closeErr := target.Close(); err == nil {
		err = closeErr
	}
	return err
}
