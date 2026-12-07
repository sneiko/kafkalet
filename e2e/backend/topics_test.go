//go:build e2e

package main

import (
	"slices"
	"testing"
	"time"

	fx "kafkalet/e2e/fixtures"
	"kafkalet/internal/broker"
)

func TestE2E_Topics_ListMatchesBroker(t *testing.T) {
	ta := newTestApp(t)
	c := ta.addBroker(t, "plain", plainOpts())
	topics, err := ta.ListTopics(c.profileID, c.brokerID)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tp := range topics {
		names = append(names, tp.Name)
		if tp.Name == fx.TopicLoad && tp.Partitions != 12 {
			t.Errorf("%s partitions = %d", tp.Name, tp.Partitions)
		}
	}
	cli := cliTopics(t, fx.ContainerKafka1)
	if !slices.Equal(names, cli) {
		t.Errorf("app topics %v\nCLI topics %v", names, cli)
	}
	if slices.Contains(names, "__consumer_offsets") {
		t.Logf("internal topics are listed")
	}

	// Message counts.
	cnt, err := ta.GetTopicMessageCount(c.profileID, c.brokerID, fx.TopicLoad, true)
	if err != nil || cnt.Total != fx.CountLoad {
		t.Errorf("message count %s = %d (%v), want %d", fx.TopicLoad, cnt.Total, err, fx.CountLoad)
	}
}

func TestE2E_Topics_CreateAlterDelete(t *testing.T) {
	ta := newTestApp(t)
	c := ta.addBroker(t, "plain", plainOpts())
	name := uniqueName("e2e.admin")

	if err := ta.CreateTopic(c.profileID, c.brokerID, broker.CreateTopicRequest{Name: name, Partitions: 5, ReplicationFactor: 2}); err != nil {
		t.Fatalf("CreateTopic: %v", err)
	}
	ct := cliDescribeTopic(t, fx.ContainerKafka1, name)
	if ct.Partitions != 5 || ct.RF != 2 {
		t.Errorf("CLI sees %d partitions RF %d, want 5/2", ct.Partitions, ct.RF)
	}
	// The cache was invalidated on create, so the new topic is listed immediately.
	topics, _ := ta.ListTopics(c.profileID, c.brokerID)
	if !hasTopic(topics, name) {
		t.Errorf("new topic missing from ListTopics right after CreateTopic")
	}

	// Creation-time configs: CreateTopicRequest has no Configs field, so the
	// only way is create-then-alter. Alter several keys one by one.
	set := map[string]string{"retention.ms": "3600000", "cleanup.policy": "compact", "max.message.bytes": "2097152", "min.insync.replicas": "2"}
	for k, v := range set {
		if err := ta.AlterTopicConfig(c.profileID, c.brokerID, name, k, v); err != nil {
			t.Fatalf("AlterTopicConfig %s=%s: %v", k, v, err)
		}
	}
	dyn := cliTopicDynamicConfigs(t, fx.ContainerKafka1, name)
	for k, v := range set {
		if dyn[k] != v {
			t.Errorf("after altering keys one by one, CLI %s=%q want %q (all dynamic: %v)", k, dyn[k], v, dyn)
		}
	}

	// GetTopicConfig must agree with the broker and flag defaults correctly.
	entries, err := ta.GetTopicConfig(c.profileID, c.brokerID, name)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]broker.TopicConfigEntry{}
	for _, e := range entries {
		byName[e.Name] = e
	}
	for k, v := range set {
		if byName[k].Value != v || byName[k].IsDefault {
			t.Errorf("GetTopicConfig %s = %+v, want %s non-default", k, byName[k], v)
		}
	}
	if e := byName["segment.bytes"]; !e.IsDefault {
		t.Logf("segment.bytes (inherited) shown as non-default: %+v", e)
	}
	// Broker-level static overrides (offsets/transactions settings exist only on the broker, so use one that applies to topics):
	if e, ok := byName["min.insync.replicas"]; ok && e.ReadOnly {
		t.Logf("min.insync.replicas read-only flag set")
	}
	readOnly := 0
	for _, e := range entries {
		if e.ReadOnly {
			readOnly++
		}
	}
	if readOnly == 0 {
		t.Logf("NOTE: no entry is ever marked read-only (meta.go hard-codes ReadOnly=false)")
	}

	// Validation / error messages.
	bad := map[string]func() error{
		"alter-invalid-value": func() error { return ta.AlterTopicConfig(c.profileID, c.brokerID, name, "retention.ms", "not-a-number") },
		"alter-unknown-key":   func() error { return ta.AlterTopicConfig(c.profileID, c.brokerID, name, "no.such.config", "1") },
		"create-duplicate": func() error {
			return ta.CreateTopic(c.profileID, c.brokerID, broker.CreateTopicRequest{Name: name, Partitions: 1, ReplicationFactor: 1})
		},
		"create-rf-too-high": func() error {
			return ta.CreateTopic(c.profileID, c.brokerID, broker.CreateTopicRequest{Name: uniqueName("e2e.rf"), Partitions: 1, ReplicationFactor: 5})
		},
		"create-invalid-name": func() error {
			return ta.CreateTopic(c.profileID, c.brokerID, broker.CreateTopicRequest{Name: "bad name!", Partitions: 1, ReplicationFactor: 1})
		},
		"delete-missing": func() error { return ta.DeleteTopic(c.profileID, c.brokerID, "e2e.no-such-topic") },
	}
	for label, f := range bad {
		err, _ := withinErr(t, 20*time.Second, label, f)
		if err == nil {
			t.Errorf("%s: expected an error", label)
		} else {
			errMsg(t, "topics/"+label, err)
		}
	}
	// The failed alter must not have wiped the existing settings.
	dyn = cliTopicDynamicConfigs(t, fx.ContainerKafka1, name)
	if dyn["retention.ms"] != "3600000" {
		t.Errorf("failed alter changed retention.ms to %q", dyn["retention.ms"])
	}

	if err := ta.DeleteTopic(c.profileID, c.brokerID, name); err != nil {
		t.Fatalf("DeleteTopic: %v", err)
	}
	deadline := time.Now().Add(15 * time.Second)
	for slices.Contains(cliTopics(t, fx.ContainerKafka1), name) && time.Now().Before(deadline) {
		time.Sleep(500 * time.Millisecond)
	}
	if slices.Contains(cliTopics(t, fx.ContainerKafka1), name) {
		t.Errorf("topic still present 15s after DeleteTopic")
	}
	topics, _ = ta.ListTopics(c.profileID, c.brokerID)
	if hasTopic(topics, name) {
		t.Errorf("deleted topic still in ListTopics")
	}
}

// Topics created outside the app stay invisible until the 30s cache expires
// or the user presses Refresh (which calls InvalidateTopicsCache).
func TestE2E_Topics_ExternalCreateCache(t *testing.T) {
	ta := newTestApp(t)
	c := ta.addBroker(t, "plain", plainOpts())
	if _, err := ta.ListTopics(c.profileID, c.brokerID); err != nil {
		t.Fatal(err)
	}
	name := uniqueName("e2e.external")
	kafkaCLI(t, fx.ContainerKafka1, "kafka-topics.sh", "--create", "--topic", name, "--partitions", "1", "--replication-factor", "1")
	t.Cleanup(func() { kafkaCLI(t, fx.ContainerKafka1, "kafka-topics.sh", "--delete", "--topic", name) })
	topics, _ := ta.ListTopics(c.profileID, c.brokerID)
	t.Logf("externally created topic visible without refresh: %v", hasTopic(topics, name))
	// Allow for KRaft metadata propagation to the broker that answers.
	deadline := time.Now().Add(10 * time.Second)
	for {
		ta.InvalidateTopicsCache(c.brokerID) // what the Refresh button does
		topics, _ = ta.ListTopics(c.profileID, c.brokerID)
		if hasTopic(topics, name) || time.Now().After(deadline) {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if !hasTopic(topics, name) {
		t.Errorf("externally created topic still missing 10s after creation, even with InvalidateTopicsCache")
	}
}

// Editing a saved broker (e.g. pointing it at another cluster) must take effect.
// UpdateBroker only evicts the schema-registry client, not the pooled Kafka client.
func TestE2E_Topics_UpdateBrokerTakesEffect(t *testing.T) {
	ta := newTestApp(t)
	c := ta.addBroker(t, "switch", plainOpts())
	before, err := ta.ListTopics(c.profileID, c.brokerID)
	if err != nil || !hasTopic(before, fx.TopicJSON) {
		t.Fatalf("plain cluster: %v", err)
	}
	// Re-point the same saved broker at the TLS cluster (only e2e.tls lives there).
	b, _ := ta.findBroker(c.profileID, c.brokerID)
	nb := *b
	nb.Addresses = []string{fx.MTLSBootstrap}
	nb.TLS = mtls("client.pem", "client.key")
	if err := ta.UpdateBroker(c.profileID, nb); err != nil {
		t.Fatal(err)
	}
	ta.InvalidateTopicsCache(c.brokerID) // what the Refresh button does
	after, err := ta.ListTopics(c.profileID, c.brokerID)
	if err != nil {
		t.Fatalf("ListTopics after edit: %v", err)
	}
	if hasTopic(after, fx.TopicJSON) || !hasTopic(after, fx.TopicTLS) {
		t.Errorf("after editing the broker's address/TLS and refreshing, the app still talks to the OLD cluster (sees %s=%v, %s=%v)",
			fx.TopicJSON, hasTopic(after, fx.TopicJSON), fx.TopicTLS, hasTopic(after, fx.TopicTLS))
	}
}

func hasTopic(ts []broker.Topic, name string) bool {
	for _, t := range ts {
		if t.Name == name {
			return true
		}
	}
	return false
}
