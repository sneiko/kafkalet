//go:build e2e

package main

import (
	"os"
	"path/filepath"
	"testing"

	fx "kafkalet/e2e/fixtures"
)

// Captures the e2e.string stream exactly as the frontend receives it (input for
// e2e/ui/export-check.mjs) and checks the Go half of the export: SaveTextFile
// writes the content byte-for-byte to the path the native dialog returned.
func TestE2E_Export_StreamDumpAndSaveTextFile(t *testing.T) {
	ta := newTestApp(t)
	c := ta.addBroker(t, "plain", plainOpts())
	msgs := observeAll(t, ta, c, fx.TopicString, fx.CountString)
	if len(msgs) != fx.CountString {
		t.Fatalf("got %d/%d", len(msgs), fx.CountString)
	}
	nullKeys := 0
	for _, m := range msgs {
		if m.Key == "" {
			nullKeys++
		}
	}
	t.Logf("%d of %d messages have a null key; in the payload they are indistinguishable from an empty-string key", nullKeys, len(msgs))
	dumpStream(t, "stream-"+fx.TopicString+".json", msgs)

	content := "partition,offset\n\"日本語 🚀\",\"a\"\"b\"\r\n"
	dst := filepath.Join(resultsTmp(t), "savetextfile-probe.csv")
	ta.front.setSavePath(dst)
	if err := ta.SaveTextFile("x.csv", content); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(dst)
	if err != nil || string(got) != content {
		t.Errorf("SaveTextFile wrote %q (%v), want %q", got, err, content)
	}
	// Cancelled dialog (empty path) must be a no-op without error.
	ta.front.setSavePath("")
	if err := ta.SaveTextFile("x.csv", content); err != nil {
		t.Errorf("cancelled save returned %v", err)
	}
}
