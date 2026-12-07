//go:build e2e

// Harness for the kafkalet backend e2e suite.
//
// These files are compiled INTO the root `main` package with `go test -overlay`
// (see e2e/scripts/run-backend-tests.sh), so every test calls the real,
// Wails-bound App methods. The App is wired exactly like App.startup() does,
// except that:
//   - stream/search events go to an in-memory eventLog instead of the webview;
//   - the Wails runtime context carries a fake frontend whose native save/open
//     dialogs return paths chosen by the test;
//   - the GitHub update check is not started.
//
// Methods that call runtime.EventsEmit directly (SwitchProfile, ImportSettings,
// SwitchBrokerCredential, StartRateWatcher) cannot run outside a real Wails app
// — Wails' frontend.Events interface references an internal type — so they are
// exercised in the UI phase instead.
package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/wailsapp/wails/v2/pkg/menu"
	"github.com/wailsapp/wails/v2/pkg/options"
	wruntime "github.com/wailsapp/wails/v2/pkg/runtime"

	fx "kafkalet/e2e/fixtures"
	"kafkalet/internal/broker"
	"kafkalet/internal/plugin"
	"kafkalet/internal/profile"
	"kafkalet/internal/schema"
	"kafkalet/internal/search"
	"kafkalet/internal/stream"
)

// ── process setup ────────────────────────────────────────────────────────────

var (
	// keychainAccounts records every secret key the suite may have created so
	// TestMain can delete them from the real keychain afterwards.
	keychainMu       sync.Mutex
	keychainAccounts = map[[3]string]bool{} // {profileID, brokerID, credID}
)

func TestMain(m *testing.M) {
	if os.Getenv("KAFKALET_E2E") != "1" {
		fmt.Println("skipping: run via e2e/scripts/run-backend-tests.sh")
		os.Exit(0)
	}
	// Safety: the runner points HOME at a throw-away directory. Refuse to run
	// otherwise, so the suite can never read or write a real kafkalet config.
	want := os.Getenv("KAFKALET_E2E_HOME")
	if home, _ := os.UserHomeDir(); want == "" || home != want {
		fmt.Fprintf(os.Stderr, "refusing to run: HOME (%s) is not the e2e sandbox (%s)\n", home, want)
		os.Exit(2)
	}
	code := m.Run()
	cleanupKeychain()
	os.Exit(code)
}

func trackSecrets(profileID, brokerID, credID string) {
	keychainMu.Lock()
	keychainAccounts[[3]string{profileID, brokerID, credID}] = true
	keychainMu.Unlock()
}

// cleanupKeychain removes every secret this run may have stored, using the
// app's own delete functions (keychain or file store, whichever is active).
func cleanupKeychain() {
	keychainMu.Lock()
	defer keychainMu.Unlock()
	for k := range keychainAccounts {
		p, b, c := k[0], k[1], k[2]
		_ = profile.DeletePassword(p, b)
		_ = profile.DeleteTruststorePassword(p, b)
		_ = profile.DeleteSchemaRegistryPassword(p, b)
		_ = profile.DeleteSchemaRegistryTruststorePassword(p, b)
		if c != "" {
			_ = profile.DeleteNamedCredentialPassword(p, b, c)
		}
	}
}

// ── fake Wails frontend (only the native dialogs are used) ──────────────────

type fakeFrontend struct {
	mu       sync.Mutex
	savePath string
	openPath string
}

func (f *fakeFrontend) setSavePath(p string) { f.mu.Lock(); f.savePath = p; f.mu.Unlock() }
func (f *fakeFrontend) setOpenPath(p string) { f.mu.Lock(); f.openPath = p; f.mu.Unlock() }

func (f *fakeFrontend) SaveFileDialog(wruntime.SaveDialogOptions) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.savePath, nil
}
func (f *fakeFrontend) OpenFileDialog(wruntime.OpenDialogOptions) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.openPath, nil
}

// The rest of frontend.Frontend — never called by the methods under test.
func (f *fakeFrontend) Run(context.Context) error                                   { return nil }
func (f *fakeFrontend) RunMainLoop()                                                 {}
func (f *fakeFrontend) ExecJS(string)                                                {}
func (f *fakeFrontend) Hide()                                                        {}
func (f *fakeFrontend) Show()                                                        {}
func (f *fakeFrontend) Quit()                                                        {}
func (f *fakeFrontend) OpenMultipleFilesDialog(wruntime.OpenDialogOptions) ([]string, error) {
	return nil, nil
}
func (f *fakeFrontend) OpenDirectoryDialog(wruntime.OpenDialogOptions) (string, error) { return "", nil }
func (f *fakeFrontend) MessageDialog(wruntime.MessageDialogOptions) (string, error)    { return "", nil }
func (f *fakeFrontend) WindowSetTitle(string)                                          {}
func (f *fakeFrontend) WindowShow()                                                    {}
func (f *fakeFrontend) WindowHide()                                                    {}
func (f *fakeFrontend) WindowCenter()                                                  {}
func (f *fakeFrontend) WindowToggleMaximise()                                          {}
func (f *fakeFrontend) WindowMaximise()                                                {}
func (f *fakeFrontend) WindowUnmaximise()                                              {}
func (f *fakeFrontend) WindowMinimise()                                                {}
func (f *fakeFrontend) WindowUnminimise()                                              {}
func (f *fakeFrontend) WindowSetAlwaysOnTop(bool)                                      {}
func (f *fakeFrontend) WindowSetPosition(int, int)                                     {}
func (f *fakeFrontend) WindowGetPosition() (int, int)                                  { return 0, 0 }
func (f *fakeFrontend) WindowSetSize(int, int)                                         {}
func (f *fakeFrontend) WindowGetSize() (int, int)                                      { return 0, 0 }
func (f *fakeFrontend) WindowSetMinSize(int, int)                                      {}
func (f *fakeFrontend) WindowSetMaxSize(int, int)                                      {}
func (f *fakeFrontend) WindowFullscreen()                                              {}
func (f *fakeFrontend) WindowUnfullscreen()                                            {}
func (f *fakeFrontend) WindowSetBackgroundColour(*options.RGBA)                        {}
func (f *fakeFrontend) WindowReload()                                                  {}
func (f *fakeFrontend) WindowReloadApp()                                               {}
func (f *fakeFrontend) WindowSetSystemDefaultTheme()                                   {}
func (f *fakeFrontend) WindowSetLightTheme()                                           {}
func (f *fakeFrontend) WindowSetDarkTheme()                                            {}
func (f *fakeFrontend) WindowIsMaximised() bool                                        { return false }
func (f *fakeFrontend) WindowIsMinimised() bool                                        { return false }
func (f *fakeFrontend) WindowIsNormal() bool                                           { return true }
func (f *fakeFrontend) WindowIsFullscreen() bool                                       { return false }
func (f *fakeFrontend) WindowClose()                                                   {}
func (f *fakeFrontend) WindowPrint()                                                   {}
func (f *fakeFrontend) ScreenGetAll() ([]wruntime.Screen, error)                       { return nil, nil }
func (f *fakeFrontend) MenuSetApplicationMenu(*menu.Menu)                              {}
func (f *fakeFrontend) MenuUpdateApplicationMenu()                                     {}
func (f *fakeFrontend) Notify(string, ...interface{})                                  {}
func (f *fakeFrontend) BrowserOpenURL(string)                                          {}
func (f *fakeFrontend) ClipboardGetText() (string, error)                              { return "", nil }
func (f *fakeFrontend) ClipboardSetText(string) error                                  { return nil }
func (f *fakeFrontend) InitializeNotifications() error                                 { return nil }
func (f *fakeFrontend) CleanupNotifications()                                          {}
func (f *fakeFrontend) IsNotificationAvailable() bool                                  { return false }
func (f *fakeFrontend) RequestNotificationAuthorization() (bool, error)                { return false, nil }
func (f *fakeFrontend) CheckNotificationAuthorization() (bool, error)                  { return false, nil }
func (f *fakeFrontend) OnNotificationResponse(func(wruntime.NotificationResult))       {}
func (f *fakeFrontend) SendNotification(wruntime.NotificationOptions) error            { return nil }
func (f *fakeFrontend) SendNotificationWithActions(wruntime.NotificationOptions) error { return nil }
func (f *fakeFrontend) RegisterNotificationCategory(wruntime.NotificationCategory) error {
	return nil
}
func (f *fakeFrontend) RemoveNotificationCategory(string) error { return nil }
func (f *fakeFrontend) RemoveAllPendingNotifications() error    { return nil }
func (f *fakeFrontend) RemovePendingNotification(string) error  { return nil }
func (f *fakeFrontend) RemoveAllDeliveredNotifications() error  { return nil }
func (f *fakeFrontend) RemoveDeliveredNotification(string) error {
	return nil
}
func (f *fakeFrontend) RemoveNotification(string) error { return nil }

// ── event capture ────────────────────────────────────────────────────────────

type eventLog struct {
	mu     sync.Mutex
	events map[string][]any
}

func newEventLog() *eventLog { return &eventLog{events: map[string][]any{}} }

func (l *eventLog) emit(name string, data any) {
	l.mu.Lock()
	l.events[name] = append(l.events[name], data)
	l.mu.Unlock()
}

func (l *eventLog) get(name string) []any {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]any(nil), l.events[name]...)
}

func (l *eventLog) names() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]string, 0, len(l.events))
	for k := range l.events {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (l *eventLog) streamMsgs(sessionID string) []stream.KafkaMessage {
	raw := l.get("stream:" + sessionID)
	out := make([]stream.KafkaMessage, 0, len(raw))
	for _, r := range raw {
		out = append(out, r.(stream.KafkaMessage))
	}
	return out
}

// waitStream polls until at least n messages arrived or the timeout elapses.
func (l *eventLog) waitStream(sessionID string, n int, timeout time.Duration) []stream.KafkaMessage {
	deadline := time.Now().Add(timeout)
	for {
		msgs := l.streamMsgs(sessionID)
		if len(msgs) >= n || time.Now().After(deadline) {
			return msgs
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// waitSearchDone waits for a progress event with Done=true.
func (l *eventLog) waitSearchDone(sessionID string, timeout time.Duration) (search.SearchProgress, []search.SearchMatch, bool) {
	deadline := time.Now().Add(timeout)
	for {
		var last search.SearchProgress
		done := false
		for _, p := range l.get("search:progress:" + sessionID) {
			last = p.(search.SearchProgress)
			if last.Done {
				done = true
			}
		}
		if done || time.Now().After(deadline) {
			var matches []search.SearchMatch
			for _, m := range l.get("search:match:" + sessionID) {
				matches = append(matches, m.(search.SearchMatch))
			}
			return last, matches, done
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// ── App construction ─────────────────────────────────────────────────────────

type testApp struct {
	*App
	events *eventLog
	front  *fakeFrontend
}

// newTestApp wires an App the same way App.startup does (minus the update check).
func newTestApp(t *testing.T) *testApp {
	t.Helper()
	front := &fakeFrontend{}
	ctx := context.WithValue(context.Background(), "frontend", front) //nolint:staticcheck // Wails looks up this exact string key
	ev := newEventLog()

	a := NewApp("e2e")
	a.ctx = ctx
	store, err := profile.NewStore()
	if err != nil {
		t.Fatalf("profile store: %v", err)
	}
	a.profileStore = store
	a.pluginStore = plugin.NewStore()
	a.streamMgr = stream.NewManager(ctx, ev.emit)
	a.searchMgr = search.NewManager(ctx, ev.emit)
	a.pool = broker.NewPool(broker.PoolTTL, func(b profile.Broker, pw string) (*kgo.Client, error) {
		return broker.NewClient(b, pw)
	})
	a.metaCache = broker.NewMetaCache()
	a.registries = make(map[string]*schema.Registry)
	a.rateWatchers = make(map[string]context.CancelFunc)
	a.migrateCredentials()

	t.Cleanup(func() {
		a.streamMgr.StopAll()
		a.searchMgr.StopAll()
		a.stopAllRateWatchers()
		a.pool.Close()
	})
	return &testApp{App: a, events: ev, front: front}
}

type conn struct{ profileID, brokerID, credID string }

type brokerOpts struct {
	addrs      []string
	tls        profile.TLSConfig
	mech       string
	user, pass string
	srURL      string
	srUser     string
	srPass     string
}

// addBroker mirrors the UI's "New profile → Add broker → initial credential" flow
// (BrokerFormDialog.tsx): AddBroker with the TLS payload as the form sends it,
// then SetTruststorePassword / SetSchemaRegistryPassword / AddBrokerCredential /
// SetNamedCredentialPassword.
func (ta *testApp) addBroker(t *testing.T, name string, o brokerOpts) conn {
	t.Helper()
	p, err := ta.CreateProfile("e2e " + name)
	if err != nil {
		t.Fatalf("CreateProfile: %v", err)
	}
	b, err := ta.AddBroker(p.ID, profile.Broker{
		Name:      name,
		Addresses: o.addrs,
		TLS:       o.tls,
		SchemaRegistry: profile.SchemaRegistryConfig{
			URL: o.srURL, Username: o.srUser,
		},
	})
	if err != nil {
		t.Fatalf("AddBroker: %v", err)
	}
	c := conn{profileID: p.ID, brokerID: b.ID}
	trackSecrets(p.ID, b.ID, "")
	if o.tls.TruststorePath != "" {
		if err := ta.SetTruststorePassword(p.ID, b.ID, o.tls.TruststorePassword); err != nil {
			t.Fatalf("SetTruststorePassword: %v", err)
		}
	}
	if o.srPass != "" {
		if err := ta.SetSchemaRegistryPassword(p.ID, b.ID, o.srPass); err != nil {
			t.Fatalf("SetSchemaRegistryPassword: %v", err)
		}
	}
	if o.mech != "" {
		cred, err := ta.AddBrokerCredential(p.ID, b.ID, profile.NamedCredential{
			Name: "default", SASL: profile.SASLConfig{Mechanism: o.mech, Username: o.user},
		})
		if err != nil {
			t.Fatalf("AddBrokerCredential: %v", err)
		}
		c.credID = cred.ID
		trackSecrets(p.ID, b.ID, cred.ID)
		if err := ta.SetNamedCredentialPassword(p.ID, b.ID, cred.ID, o.pass); err != nil {
			t.Fatalf("SetNamedCredentialPassword: %v", err)
		}
	}
	return c
}

func plainOpts() brokerOpts { return brokerOpts{addrs: fx.PlainBootstraps} }

func plainSROpts() brokerOpts {
	return brokerOpts{addrs: fx.PlainBootstraps, srURL: fx.SchemaRegistryURL}
}

// ── timing helpers ───────────────────────────────────────────────────────────

// within runs f and fails the test if it does not return in d (a hang).
func within[T any](t *testing.T, d time.Duration, what string, f func() (T, error)) (T, error, time.Duration) {
	t.Helper()
	type res struct {
		v   T
		err error
	}
	ch := make(chan res, 1)
	start := time.Now()
	go func() {
		v, err := f()
		ch <- res{v, err}
	}()
	select {
	case r := <-ch:
		return r.v, r.err, time.Since(start)
	case <-time.After(d):
		var zero T
		t.Errorf("HANG: %s did not return within %s", what, d)
		return zero, fmt.Errorf("timeout after %s", d), d
	}
}

func withinErr(t *testing.T, d time.Duration, what string, f func() error) (error, time.Duration) {
	t.Helper()
	_, err, el := within(t, d, what, func() (struct{}, error) { return struct{}{}, f() })
	return err, el
}

// ── ground truth: Kafka CLI tools inside the broker containers ───────────────

func dockerExec(t *testing.T, container string, args ...string) string {
	t.Helper()
	full := append([]string{"exec", container}, args...)
	out, err := exec.Command("docker", full...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %s: %v\n%s", strings.Join(full, " "), err, out)
	}
	return string(out)
}

func kafkaCLI(t *testing.T, container, tool string, args ...string) string {
	t.Helper()
	full := append([]string{"/opt/kafka/bin/" + tool, "--bootstrap-server", fx.InternalListener}, args...)
	return dockerExec(t, container, full...)
}

func cliTopics(t *testing.T, container string) []string {
	out := kafkaCLI(t, container, "kafka-topics.sh", "--list", "--exclude-internal")
	var topics []string
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			topics = append(topics, l)
		}
	}
	sort.Strings(topics)
	return topics
}

type cliPartition struct {
	Partition int32
	Leader    int32
	Replicas  []int32
	ISR       []int32
}

type cliTopic struct {
	Partitions int
	RF         int
	Parts      []cliPartition
}

var (
	reTopicHdr = regexp.MustCompile(`PartitionCount:\s*(\d+)\s+ReplicationFactor:\s*(\d+)`)
	rePart     = regexp.MustCompile(`Partition:\s*(\d+)\s+Leader:\s*(-?\d+|none)\s+Replicas:\s*([\d,]*)\s+Isr:\s*([\d,]*)`)
)

func ints(s string) []int32 {
	var out []int32
	for _, f := range strings.Split(s, ",") {
		if f == "" {
			continue
		}
		n, _ := strconv.Atoi(f)
		out = append(out, int32(n))
	}
	return out
}

func cliDescribeTopic(t *testing.T, container, topic string) cliTopic {
	out := kafkaCLI(t, container, "kafka-topics.sh", "--describe", "--topic", topic)
	var ct cliTopic
	if m := reTopicHdr.FindStringSubmatch(out); m != nil {
		ct.Partitions, _ = strconv.Atoi(m[1])
		ct.RF, _ = strconv.Atoi(m[2])
	}
	for _, m := range rePart.FindAllStringSubmatch(out, -1) {
		p, _ := strconv.Atoi(m[1])
		leader := int32(-1)
		if m[2] != "none" {
			l, _ := strconv.Atoi(m[2])
			leader = int32(l)
		}
		ct.Parts = append(ct.Parts, cliPartition{Partition: int32(p), Leader: leader, Replicas: ints(m[3]), ISR: ints(m[4])})
	}
	sort.Slice(ct.Parts, func(i, j int) bool { return ct.Parts[i].Partition < ct.Parts[j].Partition })
	return ct
}

// cliTopicDynamicConfigs returns the topic-level (dynamic) configs.
func cliTopicDynamicConfigs(t *testing.T, container, topic string) map[string]string {
	out := kafkaCLI(t, container, "kafka-configs.sh", "--describe", "--entity-type", "topics", "--entity-name", topic)
	cfg := map[string]string{}
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "Dynamic configs") {
			continue
		}
		kv := strings.SplitN(strings.Fields(l)[0], "=", 2)
		if len(kv) == 2 {
			cfg[kv[0]] = kv[1]
		}
	}
	return cfg
}

// cliEndOffsets returns partition -> log end offset (time -1) or start (-2).
func cliOffsets(t *testing.T, container, topic string, time string) map[int32]int64 {
	out := kafkaCLI(t, container, "kafka-get-offsets.sh", "--topic", topic, "--time", time)
	res := map[int32]int64{}
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		f := strings.Split(strings.TrimSpace(l), ":")
		if len(f) != 3 {
			continue
		}
		p, _ := strconv.Atoi(f[1])
		o, _ := strconv.ParseInt(f[2], 10, 64)
		res[int32(p)] = o
	}
	return res
}

func sum(m map[int32]int64) int64 {
	var s int64
	for _, v := range m {
		s += v
	}
	return s
}

func cliGroups(t *testing.T, container string) []string {
	out := kafkaCLI(t, container, "kafka-consumer-groups.sh", "--list")
	var gs []string
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			gs = append(gs, l)
		}
	}
	sort.Strings(gs)
	return gs
}

type cliGroupRow struct {
	Topic       string
	Partition   int32
	Current     int64 // -1 when the CLI prints "-" (nothing committed)
	LogEnd      int64
	Lag         int64 // -1 when "-"
	ConsumerID  string
}

// cliDescribeGroup parses `kafka-consumer-groups.sh --describe --group g`.
// Returns rows and the raw output (which contains state hints such as
// "has no active members" or "does not exist").
func cliDescribeGroup(t *testing.T, container, group string) ([]cliGroupRow, string) {
	full := []string{"exec", container, "/opt/kafka/bin/kafka-consumer-groups.sh", "--bootstrap-server", fx.InternalListener, "--describe", "--group", group}
	outB, _ := exec.Command("docker", full...).CombinedOutput()
	out := string(outB)
	var rows []cliGroupRow
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 7 || f[0] != group {
			continue
		}
		p, _ := strconv.Atoi(f[2])
		parse := func(s string) int64 {
			if s == "-" {
				return -1
			}
			n, _ := strconv.ParseInt(s, 10, 64)
			return n
		}
		rows = append(rows, cliGroupRow{Topic: f[1], Partition: int32(p), Current: parse(f[3]), LogEnd: parse(f[4]), Lag: parse(f[5]), ConsumerID: f[6]})
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Topic != rows[j].Topic {
			return rows[i].Topic < rows[j].Topic
		}
		return rows[i].Partition < rows[j].Partition
	})
	return rows, out
}

// consumerOffsetsEnd is the sum of log-end offsets of __consumer_offsets: it only
// grows when someone commits offsets or a group changes state.
func consumerOffsetsEnd(t *testing.T) int64 {
	return sum(cliOffsets(t, fx.ContainerKafka1, "__consumer_offsets", "-1"))
}

// ── ground truth: an independent franz-go reader (not kafkalet's code) ──────

func readTopic(t *testing.T, seeds []string, topic string, want int, timeout time.Duration, opts ...kgo.Opt) []*kgo.Record {
	t.Helper()
	c, err := kgo.NewClient(append([]kgo.Opt{
		kgo.SeedBrokers(seeds...),
		kgo.ConsumeTopics(topic),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()),
	}, opts...)...)
	if err != nil {
		t.Fatalf("reader: %v", err)
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	var recs []*kgo.Record
	for len(recs) < want {
		f := c.PollFetches(ctx)
		if ctx.Err() != nil {
			break
		}
		f.EachRecord(func(r *kgo.Record) { recs = append(recs, r) })
	}
	return recs
}

// ── misc ─────────────────────────────────────────────────────────────────────

func uniqueName(prefix string) string {
	return fmt.Sprintf("%s.%d", prefix, time.Now().UnixNano()%1_000_000_000)
}

// errMsg logs an error message exactly as the frontend would show it, so the
// report can judge whether it is understandable.
func errMsg(t *testing.T, label string, err error) {
	t.Helper()
	t.Logf("ERRMSG[%s]: %v", label, err)
}

func resultsTmp(t *testing.T) string {
	dir := filepath.Join(os.Getenv("KAFKALET_E2E_RESULTS"), "tmp")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func configDir(t *testing.T) string {
	base, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(base, "kafkalet")
}
