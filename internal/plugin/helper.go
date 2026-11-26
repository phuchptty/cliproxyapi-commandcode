package plugin

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"strings"
)

const setupPath = "/v0/resource/plugins/commandcode/setup"

//go:embed assets/windows-setup.html
var setupPage []byte

//go:embed assets/windows-login.ps1
var windowsHelper []byte

func helperURL(base, state string, s *session) (string, error) {
	u, err := url.Parse(base)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("invalid CMDC_PUBLIC_URL")
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && u.Hostname() == "127.0.0.1") {
		return "", errors.New("CMDC_PUBLIC_URL must use HTTPS for remote CPA")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	s.helperKey = make([]byte, 64)
	if _, err := rand.Read(s.helperKey); err != nil {
		return "", err
	}
	data, _ := json.Marshal(object{"state": state, "key": base64.StdEncoding.EncodeToString(s.helperKey)})
	page := u.JoinPath(setupPath)
	page.Fragment = base64.RawURLEncoding.EncodeToString(data)
	return page.String(), nil
}

func helperResource(path string) object {
	headers := map[string][]string{"Cache-Control": {"no-store"}, "Referrer-Policy": {"no-referrer"}, "X-Content-Type-Options": {"nosniff"}}
	var body []byte
	switch path {
	case setupPath:
		headers["Content-Type"] = []string{"text/html; charset=utf-8"}
		body = setupPage
	case setupPath + "/helper.ps1":
		headers["Content-Type"] = []string{"text/plain; charset=utf-8"}
		body = windowsHelper
	default:
		return object{"StatusCode": 404}
	}
	return object{"StatusCode": 200, "Headers": headers, "Body": body}
}

// openHelperPayload checks the MAC before decrypting. The login state is bound to the payload.
func openHelperPayload(key []byte, state, code string) (credential, bool) {
	var c credential
	if len(code) > 16000 {
		return c, false
	}
	b, err := base64.RawURLEncoding.DecodeString(code)
	if err != nil || len(b) < 2*aes.BlockSize+sha256.Size {
		return c, false
	}
	payload, tag := b[:len(b)-sha256.Size], b[len(b)-sha256.Size:]
	mac := hmac.New(sha256.New, key[32:])
	mac.Write([]byte(state))
	mac.Write(payload)
	if !hmac.Equal(tag, mac.Sum(nil)) {
		return c, false
	}
	block, _ := aes.NewCipher(key[:32])
	iv, encrypted := payload[:aes.BlockSize], payload[aes.BlockSize:]
	if len(encrypted)%aes.BlockSize != 0 {
		return c, false
	}
	plain := make([]byte, len(encrypted))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(plain, encrypted)
	padding := int(plain[len(plain)-1])
	if padding < 1 || padding > aes.BlockSize {
		return c, false
	}
	for _, value := range plain[len(plain)-padding:] {
		if int(value) != padding {
			return c, false
		}
	}
	if json.Unmarshal(plain[:len(plain)-padding], &c) != nil || !c.valid() {
		return c, false
	}
	return c, true
}

func readCallbackFile(path string) []byte {
	info, err := os.Stat(path)
	if err != nil || info.Size() > 20000 {
		return nil
	}
	raw, _ := os.ReadFile(path)
	return raw
}
