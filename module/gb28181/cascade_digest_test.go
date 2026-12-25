package gb28181

import (
	"strings"
	"testing"
)

func TestParseCascadeDigestChallenge(t *testing.T) {
	t.Run("standard challenge", func(t *testing.T) {
		params, ok := parseCascadeDigestChallenge(`Digest realm="3402000000", nonce="abc123", algorithm=MD5, qop="auth,auth-int", stale=false, opaque="op-1"`)
		if !ok {
			t.Fatal("parseCascadeDigestChallenge returned false")
		}
		want := map[string]string{
			"realm":     "3402000000",
			"nonce":     "abc123",
			"algorithm": "MD5",
			"qop":       "auth,auth-int",
			"stale":     "false",
			"opaque":    "op-1",
		}
		if len(params) != len(want) {
			t.Fatalf("params = %#v, want %#v", params, want)
		}
		for key, value := range want {
			if params[key] != value {
				t.Fatalf("params[%q] = %q, want %q", key, params[key], value)
			}
		}
	})

	t.Run("escaped quoted value", func(t *testing.T) {
		params, ok := parseCascadeDigestChallenge(`digest realm="a\"b\\c", nonce="n1"`)
		if !ok {
			t.Fatal("parseCascadeDigestChallenge returned false")
		}
		if params["realm"] != `a"b\c` {
			t.Fatalf("realm = %q, want %q", params["realm"], `a"b\c`)
		}
		if params["nonce"] != "n1" {
			t.Fatalf("nonce = %q, want n1", params["nonce"])
		}
	})

	t.Run("mixed spacing and upper case keys", func(t *testing.T) {
		params, ok := parseCascadeDigestChallenge("  DIGEST   Realm=\"realm1\" ,NONCE = \"nonce1\" ,QOP=\"auth\"")
		if !ok {
			t.Fatal("parseCascadeDigestChallenge returned false")
		}
		if params["realm"] != "realm1" || params["nonce"] != "nonce1" || params["qop"] != "auth" {
			t.Fatalf("params = %#v", params)
		}
	})

	t.Run("unquoted values and bare tokens", func(t *testing.T) {
		params, ok := parseCascadeDigestChallenge(`Digest realm="r", algorithm=MD5, stale, nonce="n"`)
		if !ok {
			t.Fatal("parseCascadeDigestChallenge returned false")
		}
		if params["algorithm"] != "MD5" || params["nonce"] != "n" {
			t.Fatalf("params = %#v", params)
		}
		if _, exists := params["stale"]; exists {
			t.Fatalf("bare token should be skipped, params = %#v", params)
		}
	})

	invalid := []string{"", "   ", "Digest", "Basic realm=\"x\"", "Digestive realm=\"x\"", "Digest realm"}
	for _, value := range invalid {
		if params, ok := parseCascadeDigestChallenge(value); ok {
			t.Fatalf("parseCascadeDigestChallenge(%q) = %#v, true; want false", value, params)
		}
	}
}

func TestBuildCascadeDigestAuthorizationRFC2617Vector(t *testing.T) {
	challenge := map[string]string{
		"realm":  "testrealm@host.com",
		"nonce":  "dcd98b7102dd2f0e8b11d0f600bfb0c093",
		"opaque": "5ccc069c403ebaf9f0171e9517f40e41",
	}
	value, ok := buildCascadeDigestAuthorization("Mufasa", "Circle Of Life", "GET", "/dir/index.html", challenge)
	if !ok {
		t.Fatal("buildCascadeDigestAuthorization returned false")
	}
	if !strings.HasPrefix(value, "Digest ") {
		t.Fatalf("authorization = %q, want Digest prefix", value)
	}
	if !strings.Contains(value, `response="670fd8c2df070c60b045671b8b24ff02"`) {
		t.Fatalf("authorization missing RFC 2617 response: %s", value)
	}
	for _, want := range []string{
		`username="Mufasa"`,
		`realm="testrealm@host.com"`,
		`nonce="dcd98b7102dd2f0e8b11d0f600bfb0c093"`,
		`uri="/dir/index.html"`,
		"algorithm=MD5",
		`opaque="5ccc069c403ebaf9f0171e9517f40e41"`,
	} {
		if !strings.Contains(value, want) {
			t.Fatalf("authorization missing %q: %s", want, value)
		}
	}
	if strings.Contains(value, "qop=") || strings.Contains(value, "cnonce=") || strings.Contains(value, "nc=") {
		t.Fatalf("authorization without qop challenge must not include qop fields: %s", value)
	}
}

func TestBuildCascadeDigestAuthorizationWithQoPAuth(t *testing.T) {
	challenge := map[string]string{
		"realm":     "3402000000",
		"nonce":     "nonce-1",
		"qop":       "auth-int, auth",
		"algorithm": "md5",
	}
	const (
		username = "34020000002000000001"
		password = "s3cret"
		method   = "REGISTER"
		uri      = "sip:34020000002000000001@3402000000@10.0.0.1:5060"
	)
	value, ok := buildCascadeDigestAuthorization(username, password, method, uri, challenge)
	if !ok {
		t.Fatal("buildCascadeDigestAuthorization returned false")
	}
	params, ok := parseCascadeDigestChallenge(value)
	if !ok {
		t.Fatalf("built authorization is not parseable: %s", value)
	}
	if params["username"] != username || params["realm"] != "3402000000" || params["nonce"] != "nonce-1" || params["uri"] != uri {
		t.Fatalf("authorization params = %#v", params)
	}
	if params["qop"] != "auth" || params["nc"] != "00000001" || params["algorithm"] != "MD5" {
		t.Fatalf("qop fields = %#v", params)
	}
	if params["cnonce"] == "" {
		t.Fatalf("cnonce is empty: %#v", params)
	}
	ha1 := cascadeMD5Hex(username + ":" + "3402000000" + ":" + password)
	ha2 := cascadeMD5Hex(method + ":" + uri)
	want := cascadeMD5Hex(ha1 + ":nonce-1:00000001:" + params["cnonce"] + ":auth:" + ha2)
	if params["response"] != want {
		t.Fatalf("response = %q, want %q", params["response"], want)
	}

	// Every authorization must use a fresh client nonce.
	second, ok := buildCascadeDigestAuthorization(username, password, method, uri, challenge)
	if !ok {
		t.Fatal("second buildCascadeDigestAuthorization returned false")
	}
	secondParams, _ := parseCascadeDigestChallenge(second)
	if secondParams["cnonce"] == params["cnonce"] {
		t.Fatal("cnonce was reused across authorizations")
	}
}

func TestBuildCascadeDigestAuthorizationRejectsInvalidChallenges(t *testing.T) {
	base := func() map[string]string {
		return map[string]string{"realm": "r", "nonce": "n"}
	}
	cases := []struct {
		name   string
		mutate func(map[string]string)
	}{
		{name: "missing realm", mutate: func(m map[string]string) { delete(m, "realm") }},
		{name: "missing nonce", mutate: func(m map[string]string) { delete(m, "nonce") }},
		{name: "empty realm", mutate: func(m map[string]string) { m["realm"] = "" }},
		{name: "unsupported algorithm", mutate: func(m map[string]string) { m["algorithm"] = "SHA-256" }},
		{name: "unsupported qop", mutate: func(m map[string]string) { m["qop"] = "auth-int" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			challenge := base()
			tc.mutate(challenge)
			if value, ok := buildCascadeDigestAuthorization("u", "p", "REGISTER", "sip:x@y", challenge); ok {
				t.Fatalf("buildCascadeDigestAuthorization = %q, true; want false", value)
			}
		})
	}
}

func TestEscapeDigestValue(t *testing.T) {
	if got := escapeDigestValue(`a"b\c`); got != `a\"b\\c` {
		t.Fatalf("escapeDigestValue = %q", got)
	}
	challenge := map[string]string{"realm": `re"alm`, "nonce": `no\nce`}
	value, ok := buildCascadeDigestAuthorization("u", "p", "REGISTER", "sip:x@y", challenge)
	if !ok {
		t.Fatal("buildCascadeDigestAuthorization failed")
	}
	params, ok := parseCascadeDigestChallenge(value)
	if !ok {
		t.Fatalf("unparseable authorization: %s", value)
	}
	if params["realm"] != `re"alm` || params["nonce"] != `no\nce` {
		t.Fatalf("round-trip params = %#v", params)
	}
}
