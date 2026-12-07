//go:build e2e

package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"

	fx "kafkalet/e2e/fixtures"
	"kafkalet/internal/broker"
	"kafkalet/internal/stream"
)

func brokerProduce(topic, key, value string, partition int32, headers ...broker.ProduceHeader) broker.ProduceRequest {
	return broker.ProduceRequest{Topic: topic, Key: key, Value: value, Partition: partition, Headers: headers}
}

// createScratchTopic creates a topic through the app and removes it at the end.
func createScratchTopic(t *testing.T, ta *testApp, c conn, prefix string, partitions int32, rf int16) string {
	t.Helper()
	name := uniqueName(prefix)
	if err := ta.CreateTopic(c.profileID, c.brokerID, broker.CreateTopicRequest{Name: name, Partitions: partitions, ReplicationFactor: rf}); err != nil {
		t.Fatalf("CreateTopic %s: %v", name, err)
	}
	t.Cleanup(func() { _ = ta.DeleteTopic(c.profileID, c.brokerID, name) })
	// Give metadata a moment to propagate to all brokers.
	time.Sleep(500 * time.Millisecond)
	return name
}

// ── Produce ──────────────────────────────────────────────────────────────────

func TestE2E_Produce_ExactBytes(t *testing.T) {
	ta := newTestApp(t)
	c := ta.addBroker(t, "plain", plainOpts())
	topic := createScratchTopic(t, ta, c, "e2e.produce", 3, 3)

	reqs := []broker.ProduceRequest{
		brokerProduce(topic, "k-p2", `{"hello":"world"}`, 2,
			broker.ProduceHeader{Key: "h1", Value: "v1"}, broker.ProduceHeader{Key: "h2", Value: ""}, broker.ProduceHeader{Key: "h1", Value: "dup"}),
		brokerProduce(topic, "k-p0", "unicode ✓ 日本語 🚀", 0),
		brokerProduce(topic, "k-auto", "auto partition", -1),
	}
	for _, r := range reqs {
		err, el := withinErr(t, 20*time.Second, "ProduceMessage", func() error { return ta.ProduceMessage(c.profileID, c.brokerID, r) })
		if err != nil {
			t.Fatalf("ProduceMessage(%s): %v", r.Key, err)
		}
		t.Logf("produce %s took %s", r.Key, el.Round(time.Millisecond))
	}

	recs := readTopic(t, fx.PlainBootstraps, topic, len(reqs), 20*time.Second)
	if len(recs) != len(reqs) {
		t.Fatalf("read back %d records, want %d", len(recs), len(reqs))
	}
	byKey := map[string]*kgo.Record{}
	for _, r := range recs {
		byKey[string(r.Key)] = r
	}
	for _, want := range reqs {
		got := byKey[want.Key]
		if got == nil {
			t.Errorf("record %q missing", want.Key)
			continue
		}
		if string(got.Value) != want.Value {
			t.Errorf("%s value = %q, want %q", want.Key, got.Value, want.Value)
		}
		if want.Partition >= 0 && got.Partition != want.Partition {
			t.Errorf("%s partition = %d, want %d", want.Key, got.Partition, want.Partition)
		}
		if len(got.Headers) != len(want.Headers) {
			t.Errorf("%s headers = %d, want %d", want.Key, len(got.Headers), len(want.Headers))
			continue
		}
		for i, h := range want.Headers {
			if got.Headers[i].Key != h.Key || string(got.Headers[i].Value) != h.Value {
				t.Errorf("%s header[%d] = %s=%q, want %s=%q", want.Key, i, got.Headers[i].Key, got.Headers[i].Value, h.Key, h.Value)
			}
		}
	}
}

// Leaving "Key" empty in the produce dialog should send a Kafka null key, which
// lets the producer spread records over partitions and is what every other tool
// does. An empty-but-non-null key is hashed: every "keyless" message lands in
// the same partition.
func TestE2E_Produce_EmptyKeyIsNull(t *testing.T) {
	ta := newTestApp(t)
	c := ta.addBroker(t, "plain", plainOpts())
	topic := createScratchTopic(t, ta, c, "e2e.nullkey", 6, 1)

	const n = 24
	for i := 0; i < n; i++ {
		if err := ta.ProduceMessage(c.profileID, c.brokerID, brokerProduce(topic, "", fmt.Sprintf("v%d", i), -1)); err != nil {
			t.Fatalf("produce: %v", err)
		}
	}
	recs := readTopic(t, fx.PlainBootstraps, topic, n, 20*time.Second)
	parts := map[int32]int{}
	nullKeys := 0
	for _, r := range recs {
		parts[r.Partition]++
		if r.Key == nil {
			nullKeys++
		}
	}
	t.Logf("%d records, null keys=%d, partitions used=%v", len(recs), nullKeys, parts)
	if nullKeys != len(recs) {
		t.Errorf("empty key in the produce dialog is sent as a zero-length key, not null (%d/%d non-null)", len(recs)-nullKeys, len(recs))
	}
	if len(parts) == 1 {
		t.Errorf("all %d keyless messages went to a single partition %v: empty key is hashed", n, parts)
	}
}

// Compacted / Debezium topics need tombstones (null value). NullValue must
// produce one; an empty value without it must stay a distinct 0-byte value.
func TestE2E_Produce_Tombstone(t *testing.T) {
	ta := newTestApp(t)
	c := ta.addBroker(t, "plain", plainOpts())
	topic := createScratchTopic(t, ta, c, "e2e.tombstone", 1, 1)
	tomb := brokerProduce(topic, "k", "ignored", 0)
	tomb.NullValue = true
	if err := ta.ProduceMessage(c.profileID, c.brokerID, tomb); err != nil {
		t.Fatal(err)
	}
	if err := ta.ProduceMessage(c.profileID, c.brokerID, brokerProduce(topic, "k", "", 0)); err != nil {
		t.Fatal(err)
	}
	recs := readTopic(t, fx.PlainBootstraps, topic, 2, 15*time.Second)
	if len(recs) != 2 {
		t.Fatalf("got %d records", len(recs))
	}
	if recs[0].Value != nil {
		t.Errorf("NullValue produced a %d-byte value, not a null tombstone", len(recs[0].Value))
	}
	if recs[1].Value == nil || len(recs[1].Value) != 0 {
		t.Errorf("empty value without NullValue = %v, want a 0-byte non-null value", recs[1].Value)
	}
}

func TestE2E_Produce_Errors(t *testing.T) {
	ta := newTestApp(t)
	c := ta.addBroker(t, "plain", plainOpts())
	cases := map[string]broker.ProduceRequest{
		"missing-topic":        brokerProduce("e2e.does-not-exist", "k", "v", -1),
		"partition-out-of-range": brokerProduce(fx.TopicSparse, "k", "v", 99),
	}
	for name, req := range cases {
		t.Run(name, func(t *testing.T) {
			err, el := withinErr(t, 30*time.Second, "ProduceMessage", func() error { return ta.ProduceMessage(c.profileID, c.brokerID, req) })
			t.Logf("returned after %s", el.Round(time.Millisecond))
			if err == nil {
				t.Fatalf("expected error")
			}
			errMsg(t, "produce/"+name, err)
		})
	}
	// The topic must not have been auto-created by the attempt.
	if slices.Contains(cliTopics(t, fx.ContainerKafka1), "e2e.does-not-exist") {
		t.Errorf("producing to a missing topic created it")
	}
}

// ── Observer mode: the core safety property ──────────────────────────────────

func checkJSONMessages(t *testing.T, msgs []stream.KafkaMessage) {
	t.Helper()
	seen := map[string]bool{}
	for _, m := range msgs {
		pk := fmt.Sprintf("%d/%d", m.Partition, m.Offset)
		if seen[pk] {
			t.Errorf("duplicate message %s", pk)
		}
		seen[pk] = true
		var i int
		if _, err := fmt.Sscanf(m.Key, "user-%03d", &i); err != nil {
			t.Errorf("unexpected key %q", m.Key)
			continue
		}
		want := fx.JSONMsg(i)
		if m.Value != string(want.Value) {
			t.Errorf("value for %s = %q, want %q", m.Key, m.Value, want.Value)
		}
		if len(m.Headers) != len(want.Headers) {
			t.Errorf("headers for %s = %v", m.Key, m.Headers)
			continue
		}
		for j, h := range want.Headers {
			if m.Headers[j].Key != h.Key || m.Headers[j].Value != string(h.Value) {
				t.Errorf("header %d for %s = %+v, want %s=%s", j, m.Key, m.Headers[j], h.Key, h.Value)
			}
		}
	}
}

func TestE2E_Observer_NoGroupNoCommits(t *testing.T) {
	ta := newTestApp(t)
	c := ta.addBroker(t, "plain", plainOpts())

	groupsBefore := cliGroups(t, fx.ContainerKafka1)
	offsetsBefore := consumerOffsetsEnd(t)

	// Several observers, every start mode, plus pause/resume and seek.
	sid1, err := ta.StartObserver(c.profileID, c.brokerID, fx.TopicJSON, "earliest")
	if err != nil {
		t.Fatal(err)
	}
	sid2, err := ta.StartObserver(c.profileID, c.brokerID, fx.TopicLoad, "latest")
	if err != nil {
		t.Fatal(err)
	}
	sid3, err := ta.StartObserverAtTimestamp(c.profileID, c.brokerID, fx.TopicTimestamps, fx.TimestampBase.Add(5*time.Hour).UnixMilli())
	if err != nil {
		t.Fatal(err)
	}

	msgs := ta.events.waitStream(sid1, fx.CountJSON, 30*time.Second)
	if len(msgs) != fx.CountJSON {
		t.Errorf("observer earliest on %s: got %d messages, want %d", fx.TopicJSON, len(msgs), fx.CountJSON)
	}
	checkJSONMessages(t, msgs)
	_ = ta.PauseSession(sid1)
	time.Sleep(time.Second)
	_ = ta.ResumeSession(sid1)
	time.Sleep(3 * time.Second) // give a group-joining client plenty of time to show up

	// Check while the sessions are still running.
	groupsDuring := cliGroups(t, fx.ContainerKafka1)
	for _, sid := range []string{sid1, sid2, sid3} {
		_ = ta.StopSession(sid)
	}
	time.Sleep(2 * time.Second)
	groupsAfter := cliGroups(t, fx.ContainerKafka1)
	offsetsAfter := consumerOffsetsEnd(t)

	t.Logf("groups before=%v during=%v after=%v; __consumer_offsets end %d -> %d", groupsBefore, groupsDuring, groupsAfter, offsetsBefore, offsetsAfter)
	if !slices.Equal(groupsBefore, groupsDuring) || !slices.Equal(groupsBefore, groupsAfter) {
		t.Errorf("observer mode changed the consumer-group list: before=%v during=%v after=%v", groupsBefore, groupsDuring, groupsAfter)
	}
	if offsetsAfter != offsetsBefore {
		t.Errorf("__consumer_offsets grew from %d to %d while only observers ran: something committed", offsetsBefore, offsetsAfter)
	}

	// Persist the stream payloads as the frontend receives them, for the export check.
	dumpStream(t, "stream-"+fx.TopicJSON+".json", msgs)
}

// The SCRAM `reader` user has READ/DESCRIBE on one topic and NO group ACLs.
// Observer mode must work for it; consumer mode cannot (and must say why).
func TestE2E_Observer_WorksWithoutGroupACL(t *testing.T) {
	ta := newTestApp(t)
	c := ta.addBroker(t, "scram-reader", brokerOpts{addrs: []string{fx.ScramBootstrap},
		mech: "SCRAM-SHA-512", user: fx.ScramReaderUser, pass: fx.ScramReaderPass})

	sid, err := ta.StartObserver(c.profileID, c.brokerID, fx.TopicSecure, "earliest")
	if err != nil {
		t.Fatal(err)
	}
	msgs := ta.events.waitStream(sid, fx.CountSecure, 20*time.Second)
	_ = ta.StopSession(sid)
	if len(msgs) != fx.CountSecure {
		t.Errorf("reader observer got %d/%d messages", len(msgs), fx.CountSecure)
	}

	csid, err := ta.StartConsumer(c.profileID, c.brokerID, fx.TopicSecure, "e2e.reader-group", "earliest")
	if err != nil {
		errMsg(t, "consumer-without-group-acl", err)
		return
	}
	defer ta.StopSession(csid)
	time.Sleep(10 * time.Second)
	got := ta.events.streamMsgs(csid)
	var other []string
	for _, n := range ta.events.names() {
		if strings.Contains(n, csid) && !strings.HasPrefix(n, "stream:") {
			other = append(other, n)
		}
	}
	t.Logf("consumer without group ACL: %d messages, non-message events %v", len(got), other)
	if len(got) == 0 && len(other) == 0 {
		t.Errorf("consumer mode without GROUP ACL fails silently: StartConsumer returned a session, no messages and no error event (GROUP_AUTHORIZATION_FAILED only goes to the log)")
	}
}

// ── Consumer mode: commits happen only on explicit Commit ───────────────────

func TestE2E_Consumer_CommitOnlyWhenAsked(t *testing.T) {
	ta := newTestApp(t)
	c := ta.addBroker(t, "plain", plainOpts())
	group := uniqueName("e2e.consumer")

	sid, err := ta.StartConsumer(c.profileID, c.brokerID, fx.TopicString, group, "earliest")
	if err != nil {
		t.Fatal(err)
	}
	msgs := ta.events.waitStream(sid, fx.CountString, 40*time.Second)
	if len(msgs) != fx.CountString {
		t.Fatalf("consumer got %d/%d messages", len(msgs), fx.CountString)
	}
	time.Sleep(6 * time.Second) // well past franz-go's default 5s auto-commit interval

	rows, raw := cliDescribeGroup(t, fx.ContainerKafka1, group)
	for _, r := range rows {
		if r.Current != -1 {
			t.Errorf("offset committed before Commit was pressed: %+v", r)
		}
	}
	if len(rows) == 0 {
		t.Logf("group describe before commit:\n%s", raw)
	}

	if err := ta.CommitSession(sid); err != nil {
		t.Fatalf("CommitSession: %v", err)
	}
	ends := cliOffsets(t, fx.ContainerKafka1, fx.TopicString, "-1")
	rows, raw = cliDescribeGroup(t, fx.ContainerKafka1, group)
	if len(rows) != len(ends) {
		t.Fatalf("after commit CLI shows %d partitions, want %d:\n%s", len(rows), len(ends), raw)
	}
	for _, r := range rows {
		if r.Current != ends[r.Partition] {
			t.Errorf("partition %d committed %d, want end offset %d", r.Partition, r.Current, ends[r.Partition])
		}
	}

	// Stopping must leave the group promptly (no 45s session-timeout wait).
	_ = ta.StopSession(sid)
	deadline := time.Now().Add(10 * time.Second)
	for {
		_, raw = cliDescribeGroup(t, fx.ContainerKafka1, group)
		if strings.Contains(raw, "has no active members") || time.Now().After(deadline) {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if !strings.Contains(raw, "has no active members") {
		t.Errorf("group still has members 10s after StopSession:\n%s", raw)
	}

	// Resume from committed offsets: a new session must see nothing old.
	sid2, err := ta.StartConsumer(c.profileID, c.brokerID, fx.TopicString, group, "earliest")
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(8 * time.Second)
	if n := len(ta.events.streamMsgs(sid2)); n != 0 {
		t.Errorf("restarted consumer re-delivered %d already-committed messages", n)
	}
	_ = ta.StopSession(sid2)
	_ = ta.DeleteConsumerGroup(c.profileID, c.brokerID, group)
}

func TestE2E_Consumer_StopWithoutCommit(t *testing.T) {
	ta := newTestApp(t)
	c := ta.addBroker(t, "plain", plainOpts())
	group := uniqueName("e2e.nocommit")
	sid, err := ta.StartConsumer(c.profileID, c.brokerID, fx.TopicJSON, group, "earliest")
	if err != nil {
		t.Fatal(err)
	}
	if n := len(ta.events.waitStream(sid, fx.CountJSON, 40*time.Second)); n != fx.CountJSON {
		t.Errorf("got %d messages", n)
	}
	_ = ta.StopSession(sid)
	time.Sleep(3 * time.Second)
	rows, raw := cliDescribeGroup(t, fx.ContainerKafka1, group)
	for _, r := range rows {
		if r.Current != -1 {
			t.Errorf("stop without commit left committed offset %+v", r)
		}
	}
	t.Logf("group after stop-without-commit:\n%s", raw)
	_ = ta.DeleteConsumerGroup(c.profileID, c.brokerID, group)
}

// ── Seek to timestamp ────────────────────────────────────────────────────────

func TestE2E_Observer_SeekToTimestamp(t *testing.T) {
	ta := newTestApp(t)
	c := ta.addBroker(t, "plain", plainOpts())
	cases := []struct {
		name      string
		ts        time.Time
		wantFirst int // index of first message, -1 = none
		wantCount int
	}{
		{"middle", fx.TimestampBase.Add(10 * time.Hour), 10, 14},
		{"between-messages", fx.TimestampBase.Add(10*time.Hour + 30*time.Minute), 11, 13},
		{"before-first", fx.TimestampBase.Add(-24 * time.Hour), 0, 24},
		{"after-last", fx.TimestampBase.Add(48 * time.Hour), -1, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sid, err := ta.StartObserverAtTimestamp(c.profileID, c.brokerID, fx.TopicTimestamps, tc.ts.UnixMilli())
			if err != nil {
				if tc.wantCount == 0 {
					errMsg(t, "seek/"+tc.name, err)
					t.Logf("seek past the end returns an error instead of an empty live stream")
					return
				}
				t.Fatal(err)
			}
			defer ta.StopSession(sid)
			msgs := ta.events.waitStream(sid, max(tc.wantCount, 1), 10*time.Second)
			if len(msgs) != tc.wantCount {
				t.Errorf("got %d messages, want %d", len(msgs), tc.wantCount)
			}
			if tc.wantFirst >= 0 && len(msgs) > 0 {
				want := fx.TimestampMsg(tc.wantFirst)
				if msgs[0].Key != string(want.Key) || !msgs[0].Timestamp.Equal(want.Timestamp) {
					t.Errorf("first = %s @%s, want %s @%s", msgs[0].Key, msgs[0].Timestamp, want.Key, want.Timestamp)
				}
			}
		})
	}
	// Multi-partition topic: everything newer than an hour ago = all 200.
	sid, err := ta.StartObserverAtTimestamp(c.profileID, c.brokerID, fx.TopicJSON, time.Now().Add(-6*time.Hour).UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	defer ta.StopSession(sid)
	if n := len(ta.events.waitStream(sid, fx.CountJSON, 20*time.Second)); n != fx.CountJSON {
		t.Errorf("seek on 6-partition topic: %d/%d", n, fx.CountJSON)
	}
}

// ── Decoding ─────────────────────────────────────────────────────────────────

func observeAll(t *testing.T, ta *testApp, c conn, topic string, n int) []stream.KafkaMessage {
	t.Helper()
	sid, err := ta.StartObserver(c.profileID, c.brokerID, topic, "earliest")
	if err != nil {
		t.Fatal(err)
	}
	msgs := ta.events.waitStream(sid, n, 30*time.Second)
	time.Sleep(500 * time.Millisecond)
	msgs = ta.events.streamMsgs(sid)
	_ = ta.StopSession(sid)
	return msgs
}

func TestE2E_Decode_BinaryNonUTF8(t *testing.T) {
	ta := newTestApp(t)
	for _, withSR := range []bool{false, true} {
		name := map[bool]string{false: "no-registry", true: "with-registry"}[withSR]
		t.Run(name, func(t *testing.T) {
			opts := plainOpts()
			if withSR {
				opts = plainSROpts()
			}
			c := ta.addBroker(t, "bin-"+name, opts)
			msgs := observeAll(t, ta, c, fx.TopicBinary, fx.CountBinary)
			if len(msgs) != fx.CountBinary {
				t.Fatalf("got %d/%d", len(msgs), fx.CountBinary)
			}
			dumpStream(t, fmt.Sprintf("stream-%s-%s.json", fx.TopicBinary, name), msgs)
			lost := 0
			for _, m := range msgs {
				want := fx.BinaryMsg(int(m.Offset))
				// The UI has no encoding flag; the only recoverable representations are base64 or hex.
				if !recoverable(m.Value, want.Value) {
					lost++
					if lost <= 3 {
						t.Logf("offset %d value shown as %q: original bytes %x not recoverable", m.Offset, m.Value, want.Value)
					}
				}
				if !recoverable(m.Key, want.Key) {
					t.Errorf("offset %d key %q not recoverable from %x", m.Offset, m.Key, want.Key)
				}
				if len(m.Headers) != 1 || !recoverable(m.Headers[0].Value, want.Headers[0].Value) {
					t.Errorf("offset %d header %+v not recoverable", m.Offset, m.Headers)
				}
			}
			if lost > 0 {
				t.Errorf("%d/%d binary values are displayed in a form the original bytes cannot be recovered from", lost, len(msgs))
			}
			t.Logf("sample: key=%q value=%q", msgs[1].Key, msgs[1].Value)
		})
	}
}

// recoverable reports whether shown is base64 / hex / raw of orig.
func recoverable(shown string, orig []byte) bool {
	if shown == string(orig) {
		return true
	}
	if b, err := base64.StdEncoding.DecodeString(shown); err == nil && bytes.Equal(b, orig) {
		return true
	}
	if strings.EqualFold(strings.ReplaceAll(shown, " ", ""), fmt.Sprintf("%x", orig)) {
		return true
	}
	return false
}

func TestE2E_Decode_Avro(t *testing.T) {
	ta := newTestApp(t)
	c := ta.addBroker(t, "avro", plainSROpts())
	msgs := observeAll(t, ta, c, fx.TopicAvro, fx.CountAvro+1)
	if len(msgs) != fx.CountAvro+1 {
		t.Fatalf("got %d/%d", len(msgs), fx.CountAvro+1)
	}
	dumpStream(t, "stream-"+fx.TopicAvro+".json", msgs)
	ok := 0
	for _, m := range msgs {
		if m.Key == "bad-schema" {
			t.Logf("unknown schema id is shown as: %q", m.Value)
			if !strings.Contains(m.Value, "999999") {
				t.Errorf("bad-schema record: error text does not name the schema id: %q", m.Value)
			}
			continue
		}
		var got map[string]any
		if err := json.Unmarshal([]byte(m.Value), &got); err != nil {
			t.Errorf("offset %d/%d not decoded to JSON: %q", m.Partition, m.Offset, m.Value)
			continue
		}
		id := int(got["id"].(float64))
		want := fx.AvroNative(id)
		if got["customer"] != want["customer"] || got["amount"] != want["amount"] {
			t.Errorf("record %d decoded wrong: %v", id, got)
			continue
		}
		wantKey := fmt.Sprintf("%q", fx.AvroKey(id))
		if m.Key != wantKey {
			t.Errorf("record %d key = %q, want decoded %s", id, m.Key, wantKey)
		}
		ok++
		if id == 2 {
			t.Logf("decoded avro sample (note union + timestamp-millis rendering): %s", m.Value)
		}
	}
	if ok != fx.CountAvro {
		t.Errorf("decoded %d/%d avro records", ok, fx.CountAvro)
	}

	// Without a registry configured the raw Confluent bytes are shown.
	c2 := ta.addBroker(t, "avro-no-sr", plainOpts())
	raw := observeAll(t, ta, c2, fx.TopicAvro, fx.CountAvro+1)
	if len(raw) > 0 {
		t.Logf("avro without registry, first value shown as %q", raw[0].Value)
	}
}

func TestE2E_Decode_TombstoneVsEmpty(t *testing.T) {
	ta := newTestApp(t)
	c := ta.addBroker(t, "plain", plainOpts())
	msgs := observeAll(t, ta, c, fx.TopicCompacted, len(fx.CompactedMsgs()))
	if len(msgs) < 3 {
		t.Fatalf("got %d", len(msgs))
	}
	var tomb, empty *stream.KafkaMessage
	for i := range msgs {
		switch msgs[i].Key {
		case "a":
			if msgs[i].Value == "" {
				tomb = &msgs[i]
			}
		case "c":
			empty = &msgs[i]
		}
	}
	if tomb != nil && empty != nil {
		tj, _ := json.Marshal(tomb.Value)
		ej, _ := json.Marshal(empty.Value)
		if string(tj) == string(ej) {
			t.Errorf("a tombstone (null value) and an empty value are indistinguishable in the stream payload (%s vs %s)", tj, ej)
		}
	}
}

func dumpStream(t *testing.T, name string, msgs []stream.KafkaMessage) {
	t.Helper()
	b, err := json.MarshalIndent(msgs, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(resultsTmp(t), name), b, 0o644); err != nil {
		t.Fatal(err)
	}
}
