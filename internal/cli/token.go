package cli

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/pkg/authtoken"
)

// jwtHeader is the fixed HS256 header accepted by the auth module.
const jwtHeader = authtoken.Header

// MintAuthToken signs an HS256 JWT compatible with the auth module's token
// mode. The server verifies the signature with the rule's token secret and
// checks exp, action, and sub (the stream key) when present.
func MintAuthToken(secret, action, stream string, issuedAt, expiresAt time.Time) (string, error) {
	return authtoken.Mint(secret, action, stream, issuedAt, expiresAt)
}

func authRuleForAction(cfg *config.Config, action string) (config.AuthRuleConfig, error) {
	if !cfg.Auth.Enabled {
		return config.AuthRuleConfig{}, fmt.Errorf("auth is disabled in the configuration; enable auth and set %s mode to token", actionRulePath(action))
	}
	switch action {
	case "publish":
		return cfg.Auth.Publish, nil
	case "subscribe":
		return cfg.Auth.Subscribe, nil
	default:
		return config.AuthRuleConfig{}, fmt.Errorf("action must be publish or subscribe, got %q", action)
	}
}

func actionRulePath(action string) string {
	switch action {
	case "publish":
		return "auth.publish"
	case "subscribe":
		return "auth.subscribe"
	}
	return "auth"
}

func runToken(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("token", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("c", "configs/liveforge.yaml", "config file path")
	action := fs.String("action", "publish", "token action: publish or subscribe")
	stream := fs.String("stream", "", "stream key the token is bound to (for example live/demo)")
	ttl := fs.Duration("ttl", time.Hour, "token lifetime")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "Usage: liveforge token [-c configs/liveforge.yaml] --action publish|subscribe --stream live/demo [--ttl 1h]")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "liveforge token: unexpected argument %q\n", fs.Arg(0))
		return 2
	}
	act := strings.ToLower(strings.TrimSpace(*action))
	if act != "publish" && act != "subscribe" {
		fmt.Fprintf(stderr, "liveforge token: --action must be publish or subscribe, got %q\n", *action)
		return 2
	}
	streamKey := strings.TrimSpace(*stream)
	if streamKey == "" {
		fmt.Fprintln(stderr, "liveforge token: --stream is required (for example live/demo)")
		return 2
	}
	if strings.ContainsAny(streamKey, " \t\r\n") {
		fmt.Fprintln(stderr, "liveforge token: --stream must not contain whitespace")
		return 2
	}
	if *ttl <= 0 {
		fmt.Fprintln(stderr, "liveforge token: --ttl must be greater than zero")
		return 2
	}

	cfg, err := config.Load(*configPath)
	if err != nil {
		fmt.Fprintf(stderr, "liveforge token: load config: %v\n", err)
		return 1
	}
	rule, err := authRuleForAction(cfg, act)
	if err != nil {
		fmt.Fprintf(stderr, "liveforge token: %v\n", err)
		return 1
	}
	mode := normalizeAuthMode(rule.Mode)
	if mode != "token" && mode != "token+callback" {
		fmt.Fprintf(stderr, "liveforge token: %s.mode is %q; token mode is required to mint a token\n", actionRulePath(act), mode)
		return 1
	}
	secret := strings.TrimSpace(rule.Token.Secret)
	if secret == "" {
		fmt.Fprintf(stderr, "liveforge token: %s.token.secret is empty\n", actionRulePath(act))
		return 1
	}
	now := time.Now()
	token, err := MintAuthToken(secret, act, streamKey, now, now.Add(*ttl))
	if err != nil {
		fmt.Fprintf(stderr, "liveforge token: %v\n", err)
		return 1
	}
	fmt.Fprintln(stdout, token)
	return 0
}
