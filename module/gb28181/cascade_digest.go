package gb28181

import (
	"crypto/md5" //nolint:gosec // G501: SIP digest authentication (RFC 2617, RFC 3261 section 22) requires MD5
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// parseCascadeDigestChallenge extracts parameters from a Digest challenge
// header such as WWW-Authenticate or Proxy-Authenticate.
func parseCascadeDigestChallenge(value string) (map[string]string, bool) {
	value = strings.TrimSpace(value)
	if len(value) < 6 || !strings.EqualFold(value[:6], "digest") {
		return nil, false
	}
	if len(value) > 6 && value[6] != ' ' && value[6] != '\t' {
		return nil, false
	}
	params := make(map[string]string)
	i := 6
	for i < len(value) {
		for i < len(value) && (value[i] == ' ' || value[i] == '\t' || value[i] == ',') {
			i++
		}
		if i >= len(value) {
			break
		}
		keyStart := i
		for i < len(value) && value[i] != '=' && value[i] != ',' {
			i++
		}
		if i >= len(value) || value[i] != '=' {
			for i < len(value) && value[i] != ',' {
				i++
			}
			continue
		}
		key := strings.ToLower(strings.TrimSpace(value[keyStart:i]))
		i++
		for i < len(value) && (value[i] == ' ' || value[i] == '\t') {
			i++
		}
		var val string
		if i < len(value) && value[i] == '"' {
			i++
			var b strings.Builder
			for i < len(value) {
				if value[i] == '\\' && i+1 < len(value) {
					b.WriteByte(value[i+1])
					i += 2
					continue
				}
				if value[i] == '"' {
					i++
					break
				}
				b.WriteByte(value[i])
				i++
			}
			val = b.String()
		} else {
			start := i
			for i < len(value) && value[i] != ',' {
				i++
			}
			val = strings.TrimSpace(value[start:i])
		}
		if key != "" {
			params[key] = val
		}
	}
	return params, len(params) > 0
}

// buildCascadeDigestAuthorization builds an Authorization or
// Proxy-Authorization header value for a SIP digest (MD5) challenge.
func buildCascadeDigestAuthorization(username, password, method, uri string, challenge map[string]string) (string, bool) {
	realm := challenge["realm"]
	nonce := challenge["nonce"]
	if realm == "" || nonce == "" {
		return "", false
	}
	if algorithm := challenge["algorithm"]; algorithm != "" && !strings.EqualFold(algorithm, "MD5") {
		return "", false
	}
	ha1 := cascadeMD5Hex(username + ":" + realm + ":" + password)
	ha2 := cascadeMD5Hex(method + ":" + uri)

	parts := []string{
		fmt.Sprintf(`username="%s"`, escapeDigestValue(username)),
		fmt.Sprintf(`realm="%s"`, escapeDigestValue(realm)),
		fmt.Sprintf(`nonce="%s"`, escapeDigestValue(nonce)),
		fmt.Sprintf(`uri="%s"`, escapeDigestValue(uri)),
	}
	qop := strings.TrimSpace(challenge["qop"])
	if qop != "" {
		hasAuth := false
		for _, offered := range strings.Split(qop, ",") {
			if strings.EqualFold(strings.TrimSpace(offered), "auth") {
				hasAuth = true
				break
			}
		}
		if !hasAuth {
			return "", false
		}
		cnonce := randomCascadeCnonce()
		nc := "00000001"
		response := cascadeMD5Hex(ha1 + ":" + nonce + ":" + nc + ":" + cnonce + ":auth:" + ha2)
		parts = append(parts,
			fmt.Sprintf(`response="%s"`, response),
			"algorithm=MD5",
			"qop=auth",
			"nc="+nc,
			fmt.Sprintf(`cnonce="%s"`, cnonce),
		)
	} else {
		response := cascadeMD5Hex(ha1 + ":" + nonce + ":" + ha2)
		parts = append(parts,
			fmt.Sprintf(`response="%s"`, response),
			"algorithm=MD5",
		)
	}
	if opaque := challenge["opaque"]; opaque != "" {
		parts = append(parts, fmt.Sprintf(`opaque="%s"`, escapeDigestValue(opaque)))
	}
	return "Digest " + strings.Join(parts, ", "), true
}

func escapeDigestValue(value string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(value)
}

func cascadeMD5Hex(input string) string {
	sum := md5.Sum([]byte(input)) //nolint:gosec // RFC 2617 SIP Digest uses MD5
	return hex.EncodeToString(sum[:])
}

func randomCascadeCnonce() string {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 16)
	}
	return hex.EncodeToString(buf[:])
}
