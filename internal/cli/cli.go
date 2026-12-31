// Package cli implements the operator subcommands of the liveforge binary:
// configuration generation (init), preflight checks (doctor), and auth token
// minting (token). Main dispatches subcommands so the classic server flags
// (-c, -v) keep working unchanged.
package cli

import (
	"fmt"
	"io"
)

// Main dispatches a subcommand. It returns handled=false when args do not
// start with a known subcommand so the caller can fall back to the server
// flag parser.
func Main(args []string, version string, stdout, stderr io.Writer) (code int, handled bool) {
	if len(args) == 0 {
		return 0, false
	}
	switch args[0] {
	case "init":
		return runInit(args[1:], stdout, stderr), true
	case "doctor":
		return runDoctor(args[1:], stdout, stderr), true
	case "token":
		return runToken(args[1:], stdout, stderr), true
	case "version", "--version":
		fmt.Fprintf(stdout, "liveforge %s\n", version)
		return 0, true
	case "help", "-h", "--help":
		Usage(stdout)
		return 0, true
	}
	return 0, false
}

// Usage writes the top-level CLI help.
func Usage(w io.Writer) {
	fmt.Fprint(w, `LiveForge live streaming server

Usage:
  liveforge -c <config>             Run the server with a YAML configuration
  liveforge init ...                Generate a safe starter configuration
  liveforge doctor ...              Check configuration, ports, and tools
  liveforge token ...               Mint publish or subscribe auth tokens
  liveforge version                 Print the version

Run "liveforge <command> -h" for command flags.
`)
}
