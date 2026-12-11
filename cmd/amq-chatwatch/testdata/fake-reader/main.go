// The live command test builds this local fixture. It has no provider SDK,
// network access or credentials. argv and its bounded responses implement the
// read-only contract, including explicit authentication failure and a hung
// child process used to prove group cancellation.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"
)

type message struct {
	TS       string `json:"ts"`
	Sender   string `json:"sender"`
	Text     string `json:"text"`
	ThreadTS string `json:"thread_ts,omitempty"`
	Subtype  string `json:"subtype,omitempty"`
}

func main() {
	exe, err := os.Executable()
	if err != nil {
		panic(err)
	}
	dir := filepath.Dir(exe)
	mode, _ := os.ReadFile(filepath.Join(dir, "mode"))
	if string(mode) == "hang" {
		// The test observes this readiness line through the real command
		// runner before it cancels the read and checks the descendant.
		child := exec.Command("sleep", "120")
		child.Stdout = os.Stdout
		if err := child.Start(); err != nil {
			panic(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "provider_child.pid"), []byte(strconv.Itoa(child.Process.Pid)), 0o600); err != nil {
			panic(err)
		}
		if _, err := fmt.Fprintln(os.Stdout, "fake-reader: hung reader ready"); err != nil {
			panic(err)
		}
		_ = child.Wait()
		return
	}
	argv, _ := json.Marshal(os.Args[1:])
	logFile, err := os.OpenFile(filepath.Join(dir, "reader_calls.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		panic(err)
	}
	_, _ = fmt.Fprintln(logFile, string(argv))
	_ = logFile.Close()
	switch string(mode) {
	case "auth":
		_, _ = fmt.Fprintln(os.Stderr, "private provider authentication details")
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"msgs": []message{{TS: "100.000004", Sender: "provider", Text: "auth-only body must not be stored"}}})
		os.Exit(6)
	case "waiting":
		// A deterministic handshake lets the caller delete a watch while this
		// read is in progress, then test that the pending reply is not sent.
		for i := 0; i < 400; i++ {
			if _, err := os.Stat(filepath.Join(dir, "allow-return")); err == nil {
				_ = json.NewEncoder(os.Stdout).Encode(struct {
					Messages []message `json:"msgs"`
				}{Messages: []message{{TS: "200.000001", Sender: "Alice Example", Text: "must not arrive after removal", ThreadTS: "200.000000"}}})
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		panic("fixture was not released")
	}
	text := "Fake provider reply\nsecond line; $(touch " + os.Getenv("CHATWATCH_TEST_CANARY") + ")"
	response := struct {
		Messages []message `json:"msgs"`
	}{Messages: []message{}}
	if sinceArg(os.Args) == "100.000000" {
		response.Messages = []message{
			{TS: "100.000002", Sender: "Alice Example", Text: text},
			{TS: "100.000002", Sender: "Alice Example", Text: text, ThreadTS: "100.000000", Subtype: "thread_broadcast"},
			{TS: "99.999999", Sender: "Alice Example", Text: "old reply must not arrive"},
			{TS: "100.000003", Sender: "Another Sender", Text: "sender filter must exclude this"},
		}
	}
	_ = json.NewEncoder(os.Stdout).Encode(response)
}

func sinceArg(args []string) string {
	for i, arg := range args {
		if arg == "--since" && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}
