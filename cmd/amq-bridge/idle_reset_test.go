package main

import (
	"io"
	"sync/atomic"
	"testing"
	"time"
)

func TestIdleResetReaderAllowsProgressThenStalls(t *testing.T) {
	input, output := io.Pipe()
	var expired atomic.Bool
	timer := time.AfterFunc(150*time.Millisecond, func() {
		expired.Store(true)
		_ = input.Close()
	})
	defer timer.Stop()
	reader := &idleResetReader{reader: input, reset: func() { timer.Reset(150 * time.Millisecond) }}
	go func() {
		_, _ = output.Write([]byte("first"))
		time.Sleep(100 * time.Millisecond)
		_, _ = output.Write([]byte("second"))
	}()
	buf := make([]byte, 5)
	if _, err := io.ReadFull(reader, buf); err != nil {
		t.Fatal(err)
	}
	time.Sleep(75 * time.Millisecond)
	if expired.Load() {
		t.Fatal("input progress did not reset the idle deadline")
	}
	second := make([]byte, 6)
	if _, err := io.ReadFull(reader, second); err != nil {
		t.Fatal(err)
	}
	if _, err := reader.Read(buf); err == nil || !expired.Load() {
		t.Fatalf("stalled input = %v, expired=%t", err, expired.Load())
	}
}
