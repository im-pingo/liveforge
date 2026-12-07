package main

import (
	"testing"

	"github.com/im-pingo/liveforge/core"
)

func TestPublishVersionExposesLinkTimeVersion(t *testing.T) {
	oldVersion, oldCoreVersion := version, core.Version
	t.Cleanup(func() { version, core.Version = oldVersion, oldCoreVersion })

	version = "v9.9.9-test"
	publishVersion()
	if core.Version != "v9.9.9-test" {
		t.Fatalf("core.Version = %q, want the link-time main.version", core.Version)
	}
}
