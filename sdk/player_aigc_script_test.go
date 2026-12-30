package sdk

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestJSPlayerAIGC runs testdata/player_aigc_test.js against liveforge-player.js
// when Node.js is installed.
func TestJSPlayerAIGC(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	sdkPath, err := filepath.Abs("liveforge-player.js")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(node, filepath.Join("testdata", "player_aigc_test.js"))
	cmd.Env = append(os.Environ(), "LIVEFORGE_SDK="+sdkPath)
	out, err := cmd.CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "ok" {
		t.Fatalf("node player AIGC test failed: %v\n%s", err, out)
	}
}
