package api

import (
	"context"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"
	"golang.org/x/net/html"
)

func TestConsoleEnterpriseMarkupContract(t *testing.T) {
	doc, script := consoleDocument(t)
	elements := consoleElementsByID(doc)
	for _, id := range []string{
		"security-api-keys", "security-mfa", "security-oidc",
		"api-key-form", "api-key-name", "api-key-role", "api-key-scopes",
		"api-key-tenant", "api-key-expires", "api-key-create",
		"api-key-token", "api-key-tbody", "api-key-empty",
		"mfa-state", "mfa-recovery-remaining", "mfa-activated-at",
		"mfa-enroll", "mfa-enrollment", "mfa-activate-form", "mfa-activate-code",
		"mfa-recovery-codes", "mfa-disable-form", "mfa-disable-code",
		"ai-quota-persist",
	} {
		if elements[id] == nil {
			t.Errorf("security console is missing element %q", id)
		}
	}
	for _, id := range []string{"api-key-create", "mfa-enroll", "mfa-disable-form"} {
		if node := elements[id]; node != nil && !consoleContainsAdminControl(node) {
			t.Errorf("%q must be gated on the admin console role", id)
		}
	}
	for _, id := range []string{"api-key-token", "mfa-enrollment", "mfa-activate-form", "mfa-recovery-codes", "mfa-disable-form"} {
		if node := elements[id]; node != nil && !consoleHasAttribute(node, "hidden") {
			t.Errorf("%q must start hidden until it is populated", id)
		}
	}
	if node := elements["mfa-activate-code"]; node != nil && consoleAttribute(node, "autocomplete") != "one-time-code" {
		t.Error("MFA verification inputs must opt into one-time-code autofill")
	}
	for _, fn := range []string{"createAPIKey", "revokeAPIKey", "enrollMFA", "activateMFA", "disableMFA", "renderAPIKeyPanel", "renderMFAPanel"} {
		if !strings.Contains(script, "function "+fn+"(") {
			t.Errorf("console scripts are missing function %s", fn)
		}
	}
	if !strings.Contains(script, `"api-key-revoke"`) {
		t.Error("API key revoke action is not registered as a dynamic DOM action")
	}
}

func TestConsoleEnterpriseSecurityRefreshRendersAPIKeysAndMFA(t *testing.T) {
	withConsoleBrowser(t, func(ctx context.Context) {
		var result struct {
			APIKeys, MFA, OIDC string
			Rows               int
			FirstName          string
			FirstRole          string
			FirstScopes        string
			FirstTenant        string
			FirstStatus        string
			FirstExpires       string
			FirstLastUsed      string
			SecondStatus       string
			RevokeIDs          []string
			MFAState           string
			RecoveryRemaining  string
			Activated          string
			EnrollHidden       bool
			ActivateHidden     bool
			DisableHidden      bool
		}
		err := chromedp.Run(ctx, consoleAwait(`(async function(){
          managementRole="admin";
          stopActiveViewPolling();
          apiFetch=function(url) {
            if (url === "/api/v1/security/status") return Promise.resolve({
              console_role:"admin", audit_enabled:true,
              api_keys_enabled:true, api_keys_active:2,
              mfa_enabled:true, mfa_enrolled:true,
              oidc_enabled:true, oidc_issuer:"https://idp.example.com"
            });
            if (url === "/api/v1/audit") return Promise.resolve([]);
            if (url === "/api/v1/auth/api-keys") return Promise.resolve({enabled:true, max_keys:10, keys:[
              {id:"k1", name:"ci", role:"operator", scopes:["streams:read"], tenant:"acme", active:true, expires_at:"2026-02-01T00:00:00Z", last_used_at:"2026-01-02T00:00:00Z"},
              {id:"k2", name:"old", role:"viewer", active:false, revoked_at:"2026-01-03T00:00:00Z"}
            ]});
            if (url === "/api/v1/auth/mfa/status") return Promise.resolve({enabled:true, enrolled:true, recovery_codes_remaining:7, activated_at:"2026-01-01T00:00:00Z", issuer:"LiveForge"});
            return Promise.resolve({});
          };
          await refreshSecurity();
          var rows=Array.from(document.querySelectorAll("#api-key-tbody tr"));
          var first=rows[0]?Array.from(rows[0].cells).map(function(cell){return cell.textContent;}):[];
          var second=rows[1]?Array.from(rows[1].cells).map(function(cell){return cell.textContent;}):[];
          return {
            APIKeys:document.getElementById("security-api-keys").textContent,
            MFA:document.getElementById("security-mfa").textContent,
            OIDC:document.getElementById("security-oidc").textContent,
            Rows:rows.length,
            FirstName:first[0]||"", FirstRole:first[1]||"", FirstScopes:first[2]||"",
            FirstTenant:first[3]||"", FirstStatus:first[4]||"", FirstExpires:first[5]||"", FirstLastUsed:first[6]||"",
            SecondStatus:second[4]||"",
            RevokeIDs:Array.from(document.querySelectorAll("#api-key-tbody [data-action='api-key-revoke']")).map(function(button){return button.dataset.actionId;}),
            MFAState:document.getElementById("mfa-state").textContent,
            RecoveryRemaining:document.getElementById("mfa-recovery-remaining").textContent,
            Activated:document.getElementById("mfa-activated-at").textContent,
            EnrollHidden:document.getElementById("mfa-enroll").hidden,
            ActivateHidden:document.getElementById("mfa-activate-form").hidden,
            DisableHidden:document.getElementById("mfa-disable-form").hidden
          };
        })()`, &result))
		if err != nil {
			t.Fatal(err)
		}
		if result.APIKeys != "Enabled (2)" || result.MFA != "Enabled" || result.OIDC != "Enabled" {
			t.Errorf("security enterprise status = %#v", result)
		}
		if result.Rows != 2 || result.FirstName != "ci" || result.FirstRole != "operator" || result.FirstScopes != "streams:read" || result.FirstTenant != "acme" || result.FirstStatus != "Active" || result.FirstExpires == "-" || result.FirstLastUsed == "-" || result.SecondStatus != "Revoked" {
			t.Errorf("API key table = %#v", result)
		}
		if len(result.RevokeIDs) != 1 || result.RevokeIDs[0] != "k1" {
			t.Errorf("revocable keys = %v, want only active key k1", result.RevokeIDs)
		}
		if result.MFAState != "Enabled" || result.RecoveryRemaining != "7" || result.Activated == "-" || !result.EnrollHidden || !result.ActivateHidden || result.DisableHidden {
			t.Errorf("MFA panel = %#v", result)
		}
	})
}

func TestConsoleEnterpriseAPIKeyCreateAndRevoke(t *testing.T) {
	withConsoleBrowser(t, func(ctx context.Context) {
		var result struct {
			TokenVisible    bool
			TokenText       string
			CreatedToast    string
			NameCleared     bool
			MissingToast    string
			PostCount       int
			PostBody        map[string]any
			RevokedToast    string
			DeleteURL       string
			ModalOpen       bool
			ViewerPostCount int
		}
		err := chromedp.Run(ctx, consoleAwait(`(async function(){
          managementRole="admin";
          stopActiveViewPolling();
          var calls=[];
          apiFetch=function(url, options) {
            options=options||{};
            calls.push({url:url, method:options.method||"GET", body:options.body||""});
            if (url === "/api/v1/auth/api-keys" && (!options.method || options.method === "GET")) return Promise.resolve({enabled:true, max_keys:5, keys:[]});
            if (url === "/api/v1/auth/api-keys" && options.method === "POST") return Promise.resolve({token:"lf_secret_token", key:{id:"k9", name:"ci", role:"operator", active:true}});
            if (url === "/api/v1/auth/api-keys/k1" && options.method === "DELETE") return Promise.resolve({id:"k1", revoked:true});
            return Promise.resolve({});
          };
          document.getElementById("api-key-name").value="ci";
          document.getElementById("api-key-role").value="operator";
          document.getElementById("api-key-scopes").value="streams:read, streams:write";
          document.getElementById("api-key-tenant").value="acme";
          document.getElementById("api-key-expires").value="720h";
          await createAPIKey();
          var tokenBox=document.getElementById("api-key-token");
          var toast=document.getElementById("toast").textContent;
          var nameCleared=document.getElementById("api-key-name").value === "";
          document.getElementById("api-key-name").value="";
          await createAPIKey();
          var missingToast=document.getElementById("toast").textContent;
          var posts=calls.filter(function(call){return call.method === "POST";});
          var body=posts.length ? JSON.parse(posts[0].body) : {};
          dynamicActionHandlers["api-key-revoke"]("k1");
          var modalOpen=document.getElementById("modal").classList.contains("active");
          document.getElementById("modal-confirm").click();
          await new Promise(function(resolve){ setTimeout(resolve, 50); });
          var deletes=calls.filter(function(call){return call.method === "DELETE";});
          var revokedToast=document.getElementById("toast").textContent;
          managementRole="viewer";
          document.getElementById("api-key-name").value="denied";
          await createAPIKey();
          var viewerPosts=calls.filter(function(call){return call.method === "POST";}).length;
          return {
            TokenVisible:!tokenBox.hidden, TokenText:tokenBox.textContent,
            CreatedToast:toast, NameCleared:nameCleared, MissingToast:missingToast,
            PostCount:posts.length, PostBody:body,
            RevokedToast:revokedToast, DeleteURL:deletes.length ? deletes[0].url : "",
            ModalOpen:modalOpen, ViewerPostCount:viewerPosts
          };
        })()`, &result))
		if err != nil {
			t.Fatal(err)
		}
		if !result.TokenVisible || !strings.Contains(result.TokenText, "lf_secret_token") || result.CreatedToast != "API key created" || !result.NameCleared {
			t.Errorf("API key creation feedback = %#v", result)
		}
		if result.PostCount != 1 {
			t.Fatalf("API key POST count = %d, want 1", result.PostCount)
		}
		if result.PostBody["name"] != "ci" || result.PostBody["role"] != "operator" || result.PostBody["tenant"] != "acme" || result.PostBody["expires_in"] != "720h" {
			t.Errorf("API key POST body = %#v", result.PostBody)
		}
		scopes, _ := result.PostBody["scopes"].([]any)
		if len(scopes) != 2 || scopes[0] != "streams:read" || scopes[1] != "streams:write" {
			t.Errorf("API key POST scopes = %#v", result.PostBody["scopes"])
		}
		if result.MissingToast != "Enter a key name" || result.PostCount != 1 {
			t.Errorf("empty API key name must be rejected locally: %#v", result)
		}
		if !result.ModalOpen || result.DeleteURL != "/api/v1/auth/api-keys/k1" || result.RevokedToast != "API key revoked" {
			t.Errorf("API key revoke flow = %#v", result)
		}
		if result.ViewerPostCount != 1 {
			t.Errorf("viewer created %d API keys, want 0 beyond the admin's", result.ViewerPostCount)
		}
	})
}

func TestConsoleEnterpriseMFAEnrollmentAndDisableFlows(t *testing.T) {
	withConsoleBrowser(t, func(ctx context.Context) {
		var result struct {
			OffState      string
			OffEnrollHid  bool
			EnrollVisible bool
			EnrollText    string
			ActivateOpen  bool
			CodesVisible  bool
			CodesText     string
			ActivatedMFA  string
			DisableOpen   bool
			DisableHidden bool
			CodesHidden   bool
			DisabledState string
			Codes         []string
			EnrollState   string
		}
		err := chromedp.Run(ctx, consoleAwait(`(async function(){
          managementRole="admin";
          stopActiveViewPolling();
          var mfa={enabled:false, enrolled:false, pending:false, recovery_codes_remaining:0};
          var codes=[];
          apiFetch=function(url, options) {
            options=options||{};
            if (url === "/api/v1/auth/mfa/status") return Promise.resolve(Object.assign({}, mfa));
            if (url === "/api/v1/auth/mfa/enroll") {
              mfa.pending=true;
              return Promise.resolve({secret:"JBSWY3DPEHPK3PXP", otpauth_url:"otpauth://totp/LiveForge:admin?secret=JBSWY3DPEHPK3PXP"});
            }
            if (url === "/api/v1/auth/mfa/activate") {
              codes.push(JSON.parse(options.body).code);
              mfa.enrolled=true; mfa.pending=false; mfa.recovery_codes_remaining=2; mfa.activated_at="2026-01-01T00:00:00Z";
              return Promise.resolve({enabled:true, recovery_codes:["AAAA-BBBB","CCCC-DDDD"]});
            }
            if (url === "/api/v1/auth/mfa/disable") {
              codes.push(JSON.parse(options.body).code);
              mfa.enrolled=false; mfa.recovery_codes_remaining=0;
              return Promise.resolve({enabled:false});
            }
            return Promise.resolve({});
          };
          await refreshMFAStatus();
          var off={state:document.getElementById("mfa-state").textContent, enrollHidden:document.getElementById("mfa-enroll").hidden};
          mfa.enabled=true;
          await refreshMFAStatus();
          var enrollState=document.getElementById("mfa-state").textContent;
          await enrollMFA();
          var enrollmentBox=document.getElementById("mfa-enrollment");
          var enroll={visible:!enrollmentBox.hidden, text:enrollmentBox.textContent, activateHidden:document.getElementById("mfa-activate-form").hidden};
          document.getElementById("mfa-activate-code").value="123456";
          await activateMFA();
          var recoveryBox=document.getElementById("mfa-recovery-codes");
          var activated={codesVisible:!recoveryBox.hidden, codesText:recoveryBox.textContent, state:document.getElementById("mfa-state").textContent,
            activateHidden:document.getElementById("mfa-activate-form").hidden, enrollHidden:document.getElementById("mfa-enroll").hidden,
            disableHidden:document.getElementById("mfa-disable-form").hidden};
          document.getElementById("mfa-disable-code").value="654321";
          await disableMFA();
          var disabled={state:document.getElementById("mfa-state").textContent, disableHidden:document.getElementById("mfa-disable-form").hidden, codesHidden:recoveryBox.hidden};
          return {
            OffState:off.state, OffEnrollHid:off.enrollHidden, EnrollState:enrollState,
            EnrollVisible:enroll.visible, EnrollText:enroll.text, ActivateOpen:!enroll.activateHidden,
            CodesVisible:activated.codesVisible, CodesText:activated.codesText, ActivatedMFA:activated.state,
            DisableOpen:!activated.disableHidden, DisableHidden:disabled.disableHidden, CodesHidden:disabled.codesHidden,
            DisabledState:disabled.state, Codes:codes
          };
        })()`, &result))
		if err != nil {
			t.Fatal(err)
		}
		if result.OffState != "Disabled" || !result.OffEnrollHid {
			t.Errorf("disabled MFA panel = %#v", result)
		}
		if result.EnrollState != "Not enrolled" {
			t.Errorf("enabled but unenrolled MFA state = %q", result.EnrollState)
		}
		if !result.EnrollVisible || !strings.Contains(result.EnrollText, "JBSWY3DPEHPK3PXP") || !strings.Contains(result.EnrollText, "otpauth://totp/") || !result.ActivateOpen {
			t.Errorf("MFA enrollment disclosure = %#v", result)
		}
		if !result.CodesVisible || !strings.Contains(result.CodesText, "AAAA-BBBB") || !strings.Contains(result.CodesText, "CCCC-DDDD") || result.ActivatedMFA != "Enabled" || !result.DisableOpen {
			t.Errorf("MFA activation = %#v", result)
		}
		if result.DisabledState != "Not enrolled" || !result.DisableHidden || !result.CodesHidden {
			t.Errorf("MFA disable = %#v", result)
		}
		if len(result.Codes) != 2 || result.Codes[0] != "123456" || result.Codes[1] != "654321" {
			t.Errorf("MFA verification codes = %v", result.Codes)
		}
	})
}

func TestConsoleEnterpriseQuotaPersistStatus(t *testing.T) {
	withConsoleBrowser(t, func(ctx context.Context) {
		var result struct {
			FailedText, FailedTitle, FailedClass string
			HealthyText, HealthyClass            string
			DisabledText                         string
		}
		err := chromedp.Run(ctx, consoleAwait(`(function(){
          stopActiveViewPolling();
          var base={enabled:true, window:"1h", totals:{}, tenants:[]};
          renderAIQuota(Object.assign({}, base, {persist:{enabled:true, healthy:false, last_saved_at:"2026-01-01T00:00:00Z", last_error:"disk full"}}));
          var failed=document.getElementById("ai-quota-persist");
          var failedText=failed.textContent, failedTitle=failed.title, failedClass=failed.className;
          renderAIQuota(Object.assign({}, base, {persist:{enabled:true, healthy:true, last_saved_at:"2026-01-01T00:00:00Z"}}));
          var healthy=document.getElementById("ai-quota-persist");
          var healthyText=healthy.textContent, healthyClass=healthy.className;
          renderAIQuota(base);
          return {FailedText:failedText, FailedTitle:failedTitle, FailedClass:failedClass, HealthyText:healthyText, HealthyClass:healthyClass, DisabledText:document.getElementById("ai-quota-persist").textContent};
        })()`, &result))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(result.FailedText, "Unhealthy") || result.FailedTitle != "disk full" || !strings.Contains(result.FailedClass, "health-bad") {
			t.Errorf("unhealthy quota persist status = %#v", result)
		}
		if !strings.HasPrefix(result.HealthyText, "Healthy") || strings.Contains(result.HealthyText, "Unhealthy") || !strings.Contains(result.HealthyClass, "health-good") {
			t.Errorf("healthy quota persist status = %#v", result)
		}
		if result.DisabledText != "Disabled" {
			t.Errorf("disabled quota persist status = %q", result.DisabledText)
		}
	})
}

func TestConsoleEnterpriseLocalizationCoversSecurityPanel(t *testing.T) {
	dictionary := consoleLanguageDictionary(t)
	for _, key := range []string{
		"API keys", "API Keys", "MFA", "Single sign-on", "Key name", "Key role",
		"Scopes (comma separated)", "Expires in (e.g. 720h)", "Create API key",
		"No API keys", "Multi-Factor Authentication", "Recovery codes remaining",
		"Activated", "Set up authenticator", "Verification code", "Verify",
		"Disable MFA", "State persistence", "Not enrolled", "Pending activation",
		"Revoke API key", "API key created", "API key revoked", "Enter a key name",
		"Enter a verification code", "MFA enabled", "MFA disabled", "MFA enrollment started",
		"Copy this API key now. It will not be shown again.",
		"Store these recovery codes now. They will not be shown again.",
		"Add this secret to your authenticator app:",
		"Revoke this API key? Requests using it will fail immediately.",
	} {
		if dictionary[key] == "" {
			t.Errorf("zh-CN dictionary is missing security panel key %q", key)
		}
	}
}

func consoleContainsAdminControl(node *html.Node) bool {
	found := false
	var walk func(*html.Node)
	walk = func(current *html.Node) {
		if current.Type == html.ElementNode && current.Data == "button" && consoleAttribute(current, "data-permission") == "admin" {
			found = true
		}
		for child := current.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(node)
	return found
}
