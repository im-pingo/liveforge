package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"golang.org/x/net/html"
)

func TestConsoleLocalizationMarkupContract(t *testing.T) {
	doc, script := consoleDocument(t)
	elements := consoleElementsByID(doc)

	selectNode := elements["console-language"]
	if selectNode == nil {
		t.Fatal("console is missing the console-language selector")
	}
	if consoleAttribute(selectNode, "aria-label") == "" {
		t.Error("console-language selector must expose an aria-label")
	}
	options := map[string]bool{}
	var walk func(*html.Node)
	walk = func(node *html.Node) {
		if node.Type == html.ElementNode && node.Data == "option" {
			options[consoleAttribute(node, "value")] = true
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(selectNode)
	for _, code := range []string{"en", "zh-CN"} {
		if !options[code] {
			t.Errorf("console-language selector is missing option %q", code)
		}
	}

	themeButton := elements["btn-theme"]
	if themeButton == nil {
		t.Fatal("console is missing the theme toggle button")
	}
	if consoleAttribute(themeButton, "type") != "button" {
		t.Error("theme toggle must be a type=button control")
	}
	if consoleAttribute(themeButton, "aria-label") == "" {
		t.Error("theme toggle must expose an aria-label")
	}

	if elements["main-content"] == nil {
		t.Error("console is missing the main-content landmark target")
	}
	skip := false
	walk = func(node *html.Node) {
		if node.Type == html.ElementNode && node.Data == "a" && consoleAttribute(node, "class") == "skip-link" && consoleAttribute(node, "href") == "#main-content" {
			skip = true
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(doc)
	if !skip {
		t.Error("console must provide a skip link to #main-content")
	}

	htmlText := string(consoleHTML)
	i18nIndex := strings.Index(htmlText, `<script src="/console/static/console-i18n.js"></script>`)
	zhIndex := strings.Index(htmlText, `<script src="/console/static/console-i18n.zh-CN.js"></script>`)
	themeScriptIndex := strings.Index(htmlText, `<script src="/console/static/console-theme.js"></script>`)
	mediaIndex := strings.Index(htmlText, `<script src="/console/static/console-media.js"></script>`)
	if i18nIndex == -1 || zhIndex == -1 || themeScriptIndex == -1 {
		t.Fatal("console must load console-i18n.js, console-i18n.zh-CN.js, and console-theme.js")
	}
	if !(i18nIndex < zhIndex && zhIndex < themeScriptIndex && themeScriptIndex < mediaIndex) {
		t.Error("localization runtime and dictionaries must load before theme and view scripts")
	}

	for _, fn := range []string{"setConsoleLanguage", "consoleText", "consoleFormat", "consoleFormatDateTime", "initializeConsoleLanguage"} {
		if !strings.Contains(script, "function "+fn+"(") {
			t.Errorf("console i18n runtime is missing %s", fn)
		}
	}
	if !strings.Contains(script, "liveforge.console.language") {
		t.Error("console language preference must persist through localStorage")
	}

	themeScript := string(staticFile(t, "console-theme.js"))
	for _, fragment := range []string{"liveforge.console.theme", "function toggleConsoleTheme(", "function initializeConsoleTheme(", "prefers-color-scheme"} {
		if !strings.Contains(themeScript, fragment) {
			t.Errorf("console theme script is missing %q", fragment)
		}
	}

	dictionary := consoleLanguageDictionary(t)
	if len(dictionary) < 400 {
		t.Errorf("zh-CN dictionary has %d entries, want at least 400", len(dictionary))
	}
	for _, key := range []string{
		"LiveForge - Login", "Username", "Password", "Sign In", "Invalid username or password",
		"Streams", "SIP Calls", "Storage", "Cluster", "Configuration", "Security & Audit",
		"Language", "Switch to light theme", "Switch to dark theme", "Skip to main content",
	} {
		if dictionary[key] == "" {
			t.Errorf("zh-CN dictionary is missing key %q", key)
		}
	}
}

func TestConsoleLoginPageLoadsLocalizationRuntime(t *testing.T) {
	for name, page := range map[string][]byte{"login": loginHTML, "login failure": loginFailHTML} {
		pageText := string(page)
		for _, fragment := range []string{
			`id="console-language"`,
			`<option value="en">English</option>`,
			`<option value="zh-CN">简体中文</option>`,
			`<script src="/console/static/console-i18n.js"></script>`,
			`<script src="/console/static/console-i18n.zh-CN.js"></script>`,
			`initializeConsoleLanguage()`,
		} {
			if !strings.Contains(pageText, fragment) {
				t.Errorf("%s page is missing %q", name, fragment)
			}
		}
	}
	if !strings.Contains(string(loginFailHTML), "Invalid username or password") {
		t.Error("login failure page must keep the English error source string")
	}
}

func TestConsoleStaticAssetsRemainReachableBeforeLogin(t *testing.T) {
	cfg := newTestConfig()
	cfg.API.Console.Username = "admin"
	cfg.API.Console.Password = "pass123"
	_, _, addr := newTestModule(t, cfg)
	client := &http.Client{
		Timeout: 2 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	resp, err := client.Get(addr + "/console/static/console-i18n.zh-CN.js")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("public localization asset status=%d, want 200", resp.StatusCode)
	}
	if !strings.Contains(string(body), `consoleRegisterLanguage("zh-CN"`) {
		t.Error("served asset is not the zh-CN console dictionary")
	}

	resp, err = client.Get(addr + "/console")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/console/login" {
		t.Errorf("console without session status=%d location=%q, want redirect to login", resp.StatusCode, resp.Header.Get("Location"))
	}
}

func TestConsoleLanguageBrowserSwitch(t *testing.T) {
	withConsoleBrowser(t, func(browserCtx context.Context) {
		type switchResult struct {
			Lang   string `json:"lang"`
			Stored string `json:"stored"`
			Tab    string `json:"tab"`
			Title  string `json:"title"`
		}
		choose := func(code string) switchResult {
			var got switchResult
			expression := `(() => {
				const select = document.getElementById("console-language");
				if (!select) return { lang: "missing-select" };
				select.value = "` + code + `";
				select.dispatchEvent(new Event("change", { bubbles: true }));
				return {
					lang: document.documentElement.lang,
					stored: localStorage.getItem("liveforge.console.language"),
					tab: document.getElementById("tab-streams").textContent.trim(),
					title: document.title
				};
			})()`
			if err := chromedp.Run(browserCtx, chromedp.Evaluate(expression, &got)); err != nil {
				t.Fatalf("switch console language to %s: %v", code, err)
			}
			return got
		}

		zh := choose("zh-CN")
		if zh.Lang != "zh-CN" || zh.Stored != "zh-CN" {
			t.Errorf("zh selection lang=%q stored=%q, want zh-CN", zh.Lang, zh.Stored)
		}
		if zh.Tab != "直播流" {
			t.Errorf("Streams tab text=%q, want translated label", zh.Tab)
		}
		if zh.Title != "LiveForge 控制台" {
			t.Errorf("document title=%q, want translated title", zh.Title)
		}

		// The preference must survive a reload through localStorage.
		if err := chromedp.Run(browserCtx, chromedp.Reload(), chromedp.WaitReady("body")); err != nil {
			t.Fatalf("reload console: %v", err)
		}
		var persisted struct {
			Lang string `json:"lang"`
			Tab  string `json:"tab"`
		}
		reloadExpression := `(() => {
			if (typeof stopActiveViewPolling === "function") stopActiveViewPolling();
			return {
				lang: document.documentElement.lang,
				tab: document.getElementById("tab-streams").textContent.trim()
			};
		})()`
		if err := chromedp.Run(browserCtx, consoleAwait(reloadExpression, &persisted)); err != nil {
			t.Fatalf("read persisted console language: %v", err)
		}
		if persisted.Lang != "zh-CN" || persisted.Tab != "直播流" {
			t.Errorf("after reload lang=%q tab=%q, want persisted zh-CN", persisted.Lang, persisted.Tab)
		}

		en := choose("en")
		if en.Lang != "en" || en.Stored != "en" {
			t.Errorf("en selection lang=%q stored=%q, want en", en.Lang, en.Stored)
		}
		if en.Tab != "Streams" {
			t.Errorf("Streams tab text=%q after switching back to English, want source label", en.Tab)
		}
		if en.Title != "LiveForge Console" {
			t.Errorf("document title=%q after switching back to English, want source title", en.Title)
		}
	})
}

func TestConsoleThemeBrowserToggle(t *testing.T) {
	withConsoleBrowser(t, func(browserCtx context.Context) {
		type toggleResult struct {
			Initial string `json:"initial"`
			After   string `json:"after"`
			Stored  string `json:"stored"`
			Label   string `json:"label"`
			Pressed string `json:"pressed"`
			Next    string `json:"next"`
		}
		expression := `(() => {
			const button = document.getElementById("btn-theme");
			if (!button) return { initial: "missing-button" };
			const initial = document.documentElement.getAttribute("data-theme");
			button.click();
			return {
				initial,
				after: document.documentElement.getAttribute("data-theme"),
				stored: localStorage.getItem("liveforge.console.theme"),
				label: button.getAttribute("aria-label"),
				pressed: button.getAttribute("aria-pressed"),
				next: button.getAttribute("data-theme-next")
			};
		})()`
		var got toggleResult
		if err := chromedp.Run(browserCtx, chromedp.Evaluate(expression, &got)); err != nil {
			t.Fatalf("toggle console theme: %v", err)
		}
		if got.Initial != "dark" && got.Initial != "light" {
			t.Fatalf("initial data-theme=%q, want dark or light", got.Initial)
		}
		wantAfter := "light"
		if got.Initial == "light" {
			wantAfter = "dark"
		}
		if got.After != wantAfter || got.Stored != wantAfter {
			t.Errorf("theme after toggle=%q stored=%q, want %q", got.After, got.Stored, wantAfter)
		}
		if got.Pressed != "true" && got.After == "light" {
			t.Errorf("aria-pressed=%q when light theme is active", got.Pressed)
		}
		if got.Next == "" || got.Label == "" {
			t.Errorf("theme toggle state next=%q label=%q, want both populated", got.Next, got.Label)
		}
	})
}

func TestConsoleLoginLanguageBrowserSwitch(t *testing.T) {
	if testing.Short() {
		if os.Getenv("LIVEFORGE_REQUIRE_BROWSER") == "1" {
			t.Fatal("LIVEFORGE_REQUIRE_BROWSER=1 cannot be combined with -short")
		}
		t.Skip("skipping login console browser behavior in short mode")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/console/login" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write(loginFailHTML)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/console/static/") {
			staticHandler().ServeHTTP(w, r)
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()

	allocCtx, allocCancel := chromedp.NewExecAllocator(context.Background(), append(chromedp.DefaultExecAllocatorOptions[:],
		chromedp.ExecPath(os.Getenv("CHROME_BIN")),
		chromedp.Flag("headless", true),
		chromedp.Flag("disable-gpu", true),
		chromedp.Flag("no-sandbox", true),
		chromedp.Flag("disable-dev-shm-usage", true),
	)...)
	defer allocCancel()
	browserCtx, browserCancel := chromedp.NewContext(allocCtx)
	defer browserCancel()
	if err := chromedp.Run(browserCtx, chromedp.Navigate(server.URL+"/console/login"), chromedp.WaitReady("body")); err != nil {
		if strings.Contains(err.Error(), "websocket url timeout") || strings.Contains(err.Error(), "executable file not found") {
			if os.Getenv("LIVEFORGE_REQUIRE_BROWSER") == "1" {
				t.Fatalf("required headless Chrome unavailable: %v", err)
			}
			t.Skipf("headless Chrome unavailable: %v", err)
		}
		t.Fatalf("open login page: %v", err)
	}

	type loginResult struct {
		Lang   string `json:"lang"`
		Title  string `json:"title"`
		Error  string `json:"error"`
		Label  string `json:"label"`
		Button string `json:"button"`
	}
	expression := `(() => {
		const select = document.getElementById("console-language");
		if (!select) return { lang: "missing-select" };
		select.value = "zh-CN";
		select.dispatchEvent(new Event("change", { bubbles: true }));
		return {
			lang: document.documentElement.lang,
			title: document.title,
			error: document.querySelector(".error").textContent.trim(),
			label: document.querySelector("label[for=username]").textContent.trim(),
			button: document.querySelector("button[type=submit]").textContent.trim()
		};
	})()`
	var got loginResult
	if err := chromedp.Run(browserCtx, chromedp.Evaluate(expression, &got)); err != nil {
		t.Fatalf("switch login language: %v", err)
	}
	if got.Lang != "zh-CN" {
		t.Errorf("login html lang=%q, want zh-CN", got.Lang)
	}
	if got.Title != "LiveForge - 登录" {
		t.Errorf("login title=%q, want translated title", got.Title)
	}
	if got.Error != "用户名或密码错误" || got.Label != "用户名" || got.Button != "登录" {
		t.Errorf("login translated fields error=%q label=%q button=%q", got.Error, got.Label, got.Button)
	}
}

var consoleLanguageEntryPattern = regexp.MustCompile(`^\s*"((?:[^"\\]|\\.)*)":\s*"((?:[^"\\]|\\.)*)",?\s*$`)

func consoleLanguageDictionary(t *testing.T) map[string]string {
	t.Helper()
	content := string(staticFile(t, "console-i18n.zh-CN.js"))
	if !strings.Contains(content, `consoleRegisterLanguage("zh-CN", {`) {
		t.Fatal("console-i18n.zh-CN.js does not register the zh-CN dictionary")
	}
	dictionary := map[string]string{}
	duplicates := []string{}
	for _, line := range strings.Split(content, "\n") {
		match := consoleLanguageEntryPattern.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		if _, exists := dictionary[match[1]]; exists {
			duplicates = append(duplicates, match[1])
		}
		dictionary[match[1]] = match[2]
	}
	if len(duplicates) > 0 {
		t.Errorf("zh-CN dictionary has duplicate keys: %v", duplicates)
	}
	return dictionary
}

func staticFile(t *testing.T, name string) []byte {
	t.Helper()
	content, err := staticFS.ReadFile("static/" + name)
	if err != nil {
		t.Fatalf("read embedded static file %s: %v", name, err)
	}
	return content
}
