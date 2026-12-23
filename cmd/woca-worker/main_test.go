package main

import (
	"testing"

	"github.com/rs/zerolog"
)

// Given a worker root command pointed at --db none, When it executes,
// Then it fails because the worker requires a shared database.
func TestWorkerHelp(t *testing.T) {
	// The worker requires a shared database; calling it without one errors.
	root := newWorkerRoot()
	root.SetArgs([]string{"--db", "none"})
	root.SilenceUsage = true
	root.SilenceErrors = true
	if err := root.Execute(); err == nil {
		t.Fatal("worker without a database succeeded")
	}
}

// Given a worker root command with --log-level bogus, When it executes,
// Then the bogus log level is rejected with an error.
func TestWorkerBadLogLevel(t *testing.T) {
	root := newWorkerRoot()
	root.SetArgs([]string{"--log-level", "bogus"})
	root.SilenceUsage = true
	root.SilenceErrors = true
	if err := root.Execute(); err == nil {
		t.Fatal("bogus log level accepted")
	}
}

// Given the "off" probe posture, When serveProbes runs, Then it starts
// cleanly and its returned stop is a no-op.
func TestServeProbesOff(t *testing.T) {
	stop, err := serveProbes(t.Context(), "off", zerolog.Nop(), nil)
	if err != nil {
		t.Fatalf("serveProbes(off) err = %v", err)
	}
	stop() // no-op for the disabled posture
}
