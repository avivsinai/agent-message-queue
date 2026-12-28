package cli

import (
	"strings"
	"testing"
)

func TestDoctorNormalOutputOmitsTheTwoComputerDemo(t *testing.T) {
	output, err := captureEnvStdout(t, func() error { return runDoctor(nil) })
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(output, "amq-zap demo") {
		t.Fatalf("normal doctor output names the demo outside help:\n%s", output)
	}
}

func TestDoctorHelpNamesTheTwoComputerDemo(t *testing.T) {
	output, err := captureEnvStdout(t, func() error { return runDoctor([]string{"--help"}) })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output, "amq-zap demo USER@HOST") {
		t.Fatalf("doctor help does not name the demo:\n%s", output)
	}
}
