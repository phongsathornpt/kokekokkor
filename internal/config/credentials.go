package config

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	domainconfig "github.com/phongsathornpt/kokekokkor/internal/domain/config"
)

type CredentialEncryption = domainconfig.CredentialEncryption

func LoadCredentialEncryption() (CredentialEncryption, bool, error) {
	raw := strings.TrimSpace(os.Getenv("KOKEKOKKOR_CREDENTIAL_KEYS_JSON"))
	active := strings.TrimSpace(os.Getenv("KOKEKOKKOR_CREDENTIAL_ACTIVE_KEY_VERSION"))
	if raw == "" && active == "" {
		return CredentialEncryption{}, false, nil
	}
	if raw == "" || active == "" {
		return CredentialEncryption{}, false, fmt.Errorf("KOKEKOKKOR_CREDENTIAL_KEYS_JSON and KOKEKOKKOR_CREDENTIAL_ACTIVE_KEY_VERSION must be configured together")
	}
	var encoded map[string]string
	if err := json.Unmarshal([]byte(raw), &encoded); err != nil {
		return CredentialEncryption{}, false, fmt.Errorf("parse KOKEKOKKOR_CREDENTIAL_KEYS_JSON: %w", err)
	}
	keys := make(map[string][]byte, len(encoded))
	for version, value := range encoded {
		version = strings.TrimSpace(version)
		if version == "" {
			return CredentialEncryption{}, false, fmt.Errorf("credential key version must not be empty")
		}
		key, err := base64.StdEncoding.DecodeString(value)
		if err != nil {
			return CredentialEncryption{}, false, fmt.Errorf("decode credential key %q: %w", version, err)
		}
		if len(key) != 32 {
			return CredentialEncryption{}, false, fmt.Errorf("credential key %q must decode to 32 bytes", version)
		}
		keys[version] = key
	}
	if _, ok := keys[active]; !ok {
		return CredentialEncryption{}, false, fmt.Errorf("active credential key version %q is not present in KOKEKOKKOR_CREDENTIAL_KEYS_JSON", active)
	}
	return CredentialEncryption{ActiveKeyVersion: active, Keys: keys}, true, nil
}

// LoadOrCreateLocalCredentialKey loads a locally generated AES-256 key from
// path (0600). When the file does not exist it creates one so zero-config
// installs can save provider credentials from the admin UI.
func LoadOrCreateLocalCredentialKey(path string) (CredentialEncryption, error) {
	raw, err := os.ReadFile(path)
	if err == nil {
		key, decErr := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
		if decErr != nil || len(key) != 32 {
			return CredentialEncryption{}, fmt.Errorf("invalid local credential key %q", path)
		}
		return CredentialEncryption{ActiveKeyVersion: "local", Keys: map[string][]byte{"local": key}}, nil
	}
	if !os.IsNotExist(err) {
		return CredentialEncryption{}, fmt.Errorf("read local credential key %q: %w", path, err)
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return CredentialEncryption{}, fmt.Errorf("generate local credential key: %w", err)
	}
	if err := os.WriteFile(path, []byte(base64.StdEncoding.EncodeToString(key)+"\n"), 0o600); err != nil {
		return CredentialEncryption{}, fmt.Errorf("write local credential key %q: %w", path, err)
	}
	return CredentialEncryption{ActiveKeyVersion: "local", Keys: map[string][]byte{"local": key}}, nil
}
