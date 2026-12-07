//go:build e2e

package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	fx "kafkalet/e2e/fixtures"
	"kafkalet/internal/profile"
)

func marker(kind string) string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return fmt.Sprintf("E2E-%s-%s", kind, hex.EncodeToString(b))
}

// grepDir returns file -> markers found (plaintext).
func grepDir(t *testing.T, dir string, markers map[string]string) map[string][]string {
	t.Helper()
	hits := map[string][]string{}
	_ = filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return nil
		}
		for kind, m := range markers {
			if strings.Contains(string(data), m) {
				rel, _ := filepath.Rel(dir, p)
				hits[rel] = append(hits[rel], kind)
			}
		}
		return nil
	})
	return hits
}

// keychainHas checks the real login keychain (without printing the secret).
func keychainHas(account string) bool {
	return exec.Command("security", "find-generic-password", "-s", "kafkalet", "-a", account).Run() == nil
}

func usingKeychain() bool {
	return os.Getenv("KAFKALET_E2E_KEYCHAIN") == "real" && runtime.GOOS == "darwin"
}

// TestE2E_Credentials_NoPlaintextSecrets configures every kind of secret the way
// the UI does (BrokerFormDialog sends tls.truststorePassword inside the broker
// payload) and then greps the config dir and the exported settings.
func TestE2E_Credentials_NoPlaintextSecrets(t *testing.T) {
	ta := newTestApp(t)
	m := map[string]string{
		"sasl-password":          marker("SASL"),
		"truststore-password":    marker("TRUSTSTORE"),
		"sr-password":            marker("SR"),
		"sr-truststore-password": marker("SRTRUST"),
	}
	_ = os.WriteFile(filepath.Join(resultsTmp(t), "secret-markers.txt"), []byte(strings.Join(values(m), "\n")+"\n"), 0o600)

	c := ta.addBroker(t, "secrets", brokerOpts{
		addrs: []string{fx.ScramBootstrap},
		tls:   profile.TLSConfig{Enabled: true, TruststorePath: fx.Cert("truststore.jks"), TruststorePassword: m["truststore-password"]},
		mech:  "SCRAM-SHA-512", user: fx.ScramAdminUser, pass: m["sasl-password"],
		srURL: fx.SchemaRegistryURL, srUser: "sr-user", srPass: m["sr-password"],
	})
	// Schema-registry truststore, sent exactly like the form does.
	b, _ := ta.findBroker(c.profileID, c.brokerID)
	nb := *b
	nb.SchemaRegistry.TLS = profile.TLSConfig{Enabled: true, TruststorePath: fx.Cert("truststore.p12"), TruststorePassword: m["sr-truststore-password"]}
	if err := ta.UpdateBroker(c.profileID, nb); err != nil {
		t.Fatal(err)
	}
	if err := ta.SetSchemaRegistryTruststorePassword(c.profileID, c.brokerID, m["sr-truststore-password"]); err != nil {
		t.Fatal(err)
	}

	cfg := configDir(t)
	hits := grepDir(t, cfg, m)
	t.Logf("config dir %s contents: %v", cfg, listDir(cfg))
	for file, kinds := range hits {
		t.Errorf("PLAINTEXT SECRET in %s: %v", file, kinds)
	}

	// Secrets must be in the keychain under the documented keys.
	if usingKeychain() {
		accts := map[string]string{
			"sasl-password":          fmt.Sprintf("profile:%s:broker:%s:cred:%s:password", c.profileID, c.brokerID, c.credID),
			"truststore-password":    fmt.Sprintf("profile:%s:broker:%s:truststore", c.profileID, c.brokerID),
			"sr-password":            fmt.Sprintf("profile:%s:broker:%s:schema-registry", c.profileID, c.brokerID),
			"sr-truststore-password": fmt.Sprintf("profile:%s:broker:%s:schema-registry-truststore", c.profileID, c.brokerID),
		}
		for kind, a := range accts {
			if !keychainHas(a) {
				t.Errorf("%s not found in the macOS keychain (account %s)", kind, a)
			}
		}
		if _, err := os.Stat(filepath.Join(cfg, "secrets.enc")); err == nil {
			t.Errorf("secrets.enc exists although the keychain is available")
		}
	}

	// Export without secrets.
	exp := filepath.Join(resultsTmp(t), "export-no-secrets.json")
	ta.front.setSavePath(exp)
	if err := ta.ExportSettings(false); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(exp)
	for kind, v := range m {
		if strings.Contains(string(data), v) {
			t.Errorf("ExportSettings(includeSecrets=false) contains the %s in plaintext", kind)
		}
	}
	if st, err := os.Stat(exp); err == nil && st.Mode().Perm() != 0o600 {
		t.Errorf("export file mode %v", st.Mode().Perm())
	}

	// Export WITH secrets (by design plaintext) — record what it contains.
	expS := filepath.Join(resultsTmp(t), "export-with-secrets.json")
	ta.front.setSavePath(expS)
	if err := ta.ExportSettings(true); err != nil {
		t.Fatal(err)
	}
	dataS, _ := os.ReadFile(expS)
	var present []string
	for kind, v := range m {
		if strings.Contains(string(dataS), v) {
			present = append(present, kind)
		}
	}
	t.Logf("ExportSettings(true) contains (expected, plaintext by design): %v; file mode 0600", present)
	if !strings.Contains(string(dataS), m["sasl-password"]) {
		t.Errorf("ExportSettings(true) misses the SASL credential password")
	}
	_ = os.Remove(expS) // do not leave plaintext secrets around

	// Deleting the profile must remove every keychain entry it owns.
	if err := ta.DeleteProfile(c.profileID); err != nil {
		t.Fatal(err)
	}
	if usingKeychain() {
		var orphans []string
		for kind, a := range map[string]string{
			"sasl-password (named credential)": fmt.Sprintf("profile:%s:broker:%s:cred:%s:password", c.profileID, c.brokerID, c.credID),
			"truststore-password":              fmt.Sprintf("profile:%s:broker:%s:truststore", c.profileID, c.brokerID),
			"sr-password":                      fmt.Sprintf("profile:%s:broker:%s:schema-registry", c.profileID, c.brokerID),
			"sr-truststore-password":           fmt.Sprintf("profile:%s:broker:%s:schema-registry-truststore", c.profileID, c.brokerID),
		} {
			if keychainHas(a) {
				orphans = append(orphans, kind)
			}
		}
		if len(orphans) > 0 {
			t.Errorf("DeleteProfile left secrets behind in the keychain: %v", orphans)
		}
	}
}

// Broker deletion: same question for DeleteBroker.
func TestE2E_Credentials_DeleteBrokerCleansKeychain(t *testing.T) {
	if !usingKeychain() {
		t.Skip("needs the real keychain")
	}
	ta := newTestApp(t)
	c := ta.addBroker(t, "to-delete", brokerOpts{addrs: []string{fx.ScramBootstrap}, mech: "SCRAM-SHA-512", user: fx.ScramAdminUser, pass: marker("DEL")})
	acct := fmt.Sprintf("profile:%s:broker:%s:cred:%s:password", c.profileID, c.brokerID, c.credID)
	if !keychainHas(acct) {
		t.Fatalf("credential not stored")
	}
	if err := ta.DeleteBroker(c.profileID, c.brokerID); err != nil {
		t.Fatal(err)
	}
	if keychainHas(acct) {
		t.Errorf("DeleteBroker left the named-credential password in the keychain")
	}
}

// Only meaningful with KEYCHAIN=none: the app falls back to secrets.enc. Is it
// protected against another process of the same (or any) local user?
func TestE2E_SecretFileStore(t *testing.T) {
	if os.Getenv("KAFKALET_E2E_KEYCHAIN") != "none" {
		t.Skip("run with KEYCHAIN=none")
	}
	ta := newTestApp(t)
	pw := marker("FILESTORE")
	c := ta.addBroker(t, "filestore", brokerOpts{addrs: []string{fx.ScramBootstrap}, mech: "SCRAM-SHA-512", user: "u", pass: pw})
	enc := filepath.Join(configDir(t), "secrets.enc")
	raw, err := os.ReadFile(enc)
	if err != nil {
		t.Fatalf("no secrets.enc: %v", err)
	}
	if strings.Contains(string(raw), pw) {
		t.Fatalf("secret in plaintext in secrets.enc")
	}
	st, _ := os.Stat(enc)
	t.Logf("secrets.enc mode %v, %d bytes", st.Mode().Perm(), len(raw))

	// Re-derive the key exactly as internal/profile/secret_store.go does, using
	// only world-readable machine data, and decrypt.
	key := sha256.Sum256([]byte("kafkalet-secrets:" + machineIDLikeApp()))
	block, _ := aes.NewCipher(key[:])
	gcm, _ := cipher.NewGCM(block)
	plain, err := gcm.Open(nil, raw[:gcm.NonceSize()], raw[gcm.NonceSize():], nil)
	if err != nil {
		t.Logf("could not decrypt with the re-derived key: %v", err)
		return
	}
	var data map[string]string
	_ = json.Unmarshal(plain, &data)
	for _, v := range data {
		if v == pw {
			t.Errorf("secrets.enc decrypted by an unrelated process using only world-readable machine data (%d entries recovered, incl. the SASL password of broker %s)", len(data), c.brokerID)
		}
	}
}

func machineIDLikeApp() string {
	if runtime.GOOS == "darwin" {
		if b, err := os.ReadFile("/Library/Preferences/SystemConfiguration/com.apple.smb.server.plist"); err == nil {
			return fmt.Sprintf("mac:%x", sha256.Sum256(b))
		}
	}
	if runtime.GOOS == "linux" {
		for _, p := range []string{"/etc/machine-id", "/var/lib/dbus/machine-id"} {
			if b, err := os.ReadFile(p); err == nil && strings.TrimSpace(string(b)) != "" {
				return strings.TrimSpace(string(b))
			}
		}
	}
	host, _ := os.Hostname()
	home, _ := os.UserHomeDir()
	return fmt.Sprintf("fallback:%s:%s", host, home)
}

func values(m map[string]string) []string {
	var out []string
	for _, v := range m {
		out = append(out, v)
	}
	return out
}

// Older versions wrote truststore passwords to profiles.json. On load they must
// move to the keychain and disappear from the file.
func TestE2E_Credentials_MigratesPlaintextTruststorePasswords(t *testing.T) {
	path := filepath.Join(configDir(t), "profiles.json")
	var data struct {
		ActiveProfileID string            `json:"activeProfileID"`
		Profiles        []profile.Profile `json:"profiles"`
	}
	if raw, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(raw, &data); err != nil {
			t.Fatal(err)
		}
	}
	ts, srTS := fx.TruststorePass, marker("LEGACYSRTS") // ts must be real: the broker is used afterwards
	p := profile.Profile{ID: "e2e-legacy-" + marker("P"), Name: "legacy", Brokers: []profile.Broker{{
		ID: "e2e-legacy-broker", Name: "legacy", Addresses: []string{fx.TLSBootstrap},
		TLS:            profile.TLSConfig{Enabled: true, TruststorePath: fx.Cert("truststore.p12"), TruststorePassword: ts},
		SchemaRegistry: profile.SchemaRegistryConfig{URL: "https://sr.invalid", TLS: profile.TLSConfig{Enabled: true, TruststorePath: fx.Cert("truststore.jks"), TruststorePassword: srTS}},
	}}}
	trackSecrets(p.ID, p.Brokers[0].ID, "")
	data.Profiles = append(data.Profiles, p)
	raw, _ := json.Marshal(data)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	store, err := profile.NewStore()
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Delete(p.ID) })

	after, _ := os.ReadFile(path)
	if strings.Contains(string(after), srTS) {
		t.Errorf("legacy plaintext SR truststore password still in profiles.json after load")
	}
	var reread struct {
		Profiles []profile.Profile `json:"profiles"`
	}
	_ = json.Unmarshal(after, &reread)
	for _, rp := range reread.Profiles {
		for _, b := range rp.Brokers {
			if b.TLS.TruststorePassword != "" || b.SchemaRegistry.TLS.TruststorePassword != "" {
				t.Errorf("profiles.json still has a truststore password for broker %s/%s after load", rp.ID, b.ID)
			}
		}
	}
	if got, _ := profile.GetTruststorePassword(p.ID, p.Brokers[0].ID); got != ts {
		t.Errorf("truststore password not migrated to the keychain (got %q)", got)
	}
	if got, _ := profile.GetSchemaRegistryTruststorePassword(p.ID, p.Brokers[0].ID); got != srTS {
		t.Errorf("SR truststore password not migrated to the keychain (got %q)", got)
	}
	// The migrated broker still connects (the password is read from the keychain).
	ta := newTestApp(t)
	if _, err := ta.ListTopics(p.ID, p.Brokers[0].ID); err != nil {
		t.Errorf("ListTopics via migrated truststore password: %v", err)
	}
}

func listDir(dir string) []string {
	var out []string
	_ = filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			rel, _ := filepath.Rel(dir, p)
			out = append(out, fmt.Sprintf("%s(%v)", rel, info.Mode().Perm()))
		}
		return nil
	})
	return out
}
