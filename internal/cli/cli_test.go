package cli

import (
	"bytes"
	"strings"
	"testing"
)

func TestMainLeavesServerFlagsUnhandled(t *testing.T) {
	cases := [][]string{
		nil,
		{"-c", "configs/liveforge.yaml"},
		{"-v"},
		{"--flag", "value"},
	}
	for _, args := range cases {
		var stdout, stderr bytes.Buffer
		code, handled := Main(args, "v1.2.3", &stdout, &stderr)
		if handled {
			t.Fatalf("Main(%v) handled = true, want false", args)
		}
		if code != 0 || stdout.Len() != 0 || stderr.Len() != 0 {
			t.Fatalf("Main(%v) = code %d, stdout %q, stderr %q; want silent zero", args, code, stdout.String(), stderr.String())
		}
	}
}

func TestMainVersionAndHelp(t *testing.T) {
	code, stdout, stderr := runSubcommand(t, "v1.2.3", "version")
	if code != 0 || strings.TrimSpace(stdout) != "liveforge v1.2.3" || stderr != "" {
		t.Fatalf("version = code %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	code, stdout, stderr = runSubcommand(t, "v1.2.3", "help")
	if code != 0 || stderr != "" {
		t.Fatalf("help = code %d, stderr %q", code, stderr)
	}
	for _, want := range []string{"liveforge init", "liveforge doctor", "liveforge token"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("help output missing %q:\n%s", want, stdout)
		}
	}
}

func TestSubcommandHelpExitsZero(t *testing.T) {
	for _, name := range []string{"init", "doctor", "token"} {
		var stdout, stderr bytes.Buffer
		code, handled := Main([]string{name, "-h"}, "test", &stdout, &stderr)
		if !handled || code != 0 {
			t.Fatalf("%s -h = handled %v code %d", name, handled, code)
		}
		if !strings.Contains(stderr.String(), "Usage:") {
			t.Fatalf("%s -h usage missing: %q", name, stderr.String())
		}
	}
}

func TestSubcommandsRejectUnknownFlagsAndArgs(t *testing.T) {
	for _, name := range []string{"init", "doctor", "token"} {
		var stdout, stderr bytes.Buffer
		code, handled := Main([]string{name, "--definitely-not-a-flag"}, "test", &stdout, &stderr)
		if !handled || code != 2 {
			t.Fatalf("%s unknown flag = handled %v code %d", name, handled, code)
		}
		stdout.Reset()
		stderr.Reset()
		code, handled = Main([]string{name, "extra-arg"}, "test", &stdout, &stderr)
		if !handled || code != 2 {
			t.Fatalf("%s extra arg = handled %v code %d", name, handled, code)
		}
		if !strings.Contains(stderr.String(), "unexpected argument") {
			t.Fatalf("%s extra arg stderr = %q", name, stderr.String())
		}
	}
}
