package api

import (
	"strings"
	"testing"

	"golang.org/x/net/html"
)

func TestConsoleOnboardingContract(t *testing.T) {
	doc, script := consoleDocument(t)
	elements := consoleElementsByID(doc)

	onboarding := elements["onboarding"]
	if onboarding == nil {
		t.Fatal("console is missing the first-login onboarding section")
	}
	if !consoleHasAttribute(onboarding, "hidden") {
		t.Error("onboarding must start hidden until the stream list is known to be empty")
	}

	// The section belongs to the Streams view so it is visible on first login.
	inStreamsView := false
	for node := onboarding.Parent; node != nil; node = node.Parent {
		if node.Type == html.ElementNode && consoleAttribute(node, "id") == "view-streams" {
			inStreamsView = true
			break
		}
	}
	if !inStreamsView {
		t.Error("onboarding must live inside the streams view")
	}

	steps := map[string]bool{}
	var walk func(*html.Node)
	walk = func(node *html.Node) {
		if node.Type == html.ElementNode {
			if step := consoleAttribute(node, "data-onboarding-step"); step != "" {
				steps[step] = true
			}
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(onboarding)
	for _, step := range []string{"push", "preview", "ai"} {
		if !steps[step] {
			t.Errorf("onboarding is missing step %q", step)
		}
	}
	if len(steps) != 3 {
		t.Errorf("onboarding steps = %v, want exactly the three push, preview, and ai steps", steps)
	}

	for _, id := range []string{"onboarding-dismiss", "onboarding-copy", "onboarding-push-command"} {
		if elements[id] == nil {
			t.Errorf("onboarding is missing element %q", id)
		}
	}
	command := elements["onboarding-push-command"]
	if command == nil || !strings.Contains(consoleTextContent(command), "rtmp://HOST:1935/live/demo") {
		t.Error("onboarding push command must show the HOST placeholder URL that the script replaces")
	}

	links := map[string]bool{}
	walk = func(node *html.Node) {
		if node.Type == html.ElementNode && node.Data == "a" {
			links[consoleAttribute(node, "href")] = true
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(onboarding)
	for _, href := range []string{"/console/publish", "/console/ai"} {
		if !links[href] {
			t.Errorf("onboarding must link to %s", href)
		}
	}

	for _, fn := range []string{"initializeOnboarding", "updateOnboarding"} {
		if !strings.Contains(script, "function "+fn+"(") {
			t.Errorf("console script is missing %s", fn)
		}
	}
	if !strings.Contains(script, "liveforge.console.onboarding.dismissed") {
		t.Error("onboarding dismissal must persist through a localStorage key")
	}
	renderStreams := consoleFunctionSource(t, script, "renderStreams")
	if !strings.Contains(renderStreams, "updateOnboarding(") {
		t.Error("renderStreams must update onboarding visibility from the current stream list")
	}
	init := consoleFunctionSource(t, script, "initializeOnboarding")
	if !strings.Contains(init, "onboardingPushCommand()") {
		t.Error("initializeOnboarding must fill the push command from onboardingPushCommand()")
	}
	pushCommand := consoleFunctionSource(t, script, "onboardingPushCommand")
	if !strings.Contains(pushCommand, "location.hostname") {
		t.Error("onboardingPushCommand must use location.hostname for the RTMP host")
	}
	update := consoleFunctionSource(t, script, "updateOnboarding")
	if !strings.Contains(update, "onboardingDismissed()") {
		t.Error("updateOnboarding must respect the dismissed preference")
	}
}

func consoleTextContent(node *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
		}
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(node)
	return b.String()
}
