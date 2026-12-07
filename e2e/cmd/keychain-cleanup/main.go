// keychain-cleanup deletes every secret the app may have stored for the
// profiles in a (sandbox) kafkalet config dir, using the app's own delete
// functions. Used after the UI run, because the app's DeleteProfile does not
// remove all secrets (see REPORT.md).
//
//	go run ./e2e/cmd/keychain-cleanup <profiles.json> [<snapshot.json>...]
package main

import (
	"encoding/json"
	"fmt"
	"os"

	"kafkalet/internal/profile"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: keychain-cleanup <profiles.json>...")
		os.Exit(2)
	}
	var profiles []profile.Profile
	for _, f := range os.Args[1:] {
		raw, err := os.ReadFile(f)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			continue
		}
		var data struct {
			Profiles []profile.Profile `json:"profiles"`
		}
		if err := json.Unmarshal(raw, &data); err != nil {
			fmt.Fprintln(os.Stderr, f, err)
			continue
		}
		profiles = append(profiles, data.Profiles...)
	}
	n := 0
	for _, p := range profiles {
		for _, b := range p.Brokers {
			_ = profile.DeletePassword(p.ID, b.ID)
			_ = profile.DeleteTruststorePassword(p.ID, b.ID)
			_ = profile.DeleteSchemaRegistryPassword(p.ID, b.ID)
			_ = profile.DeleteSchemaRegistryTruststorePassword(p.ID, b.ID)
			for _, c := range b.Credentials {
				_ = profile.DeleteNamedCredentialPassword(p.ID, b.ID, c.ID)
			}
			n++
		}
	}
	fmt.Printf("cleaned secrets for %d broker entries in %d profile entries\n", n, len(profiles))
}
