//go:build e2e

package main

import (
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"

	fx "kafkalet/e2e/fixtures"
	"kafkalet/internal/broker"
	"kafkalet/internal/profile"
)

var reQuorumLeader = regexp.MustCompile(`LeaderId:\s*(\d+)`)

func TestE2E_Cluster_InfoMatchesBroker(t *testing.T) {
	ta := newTestApp(t)
	c := ta.addBroker(t, "plain", plainOpts())

	info, err := ta.GetClusterInfo(c.profileID, c.brokerID)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("cluster info: %+v", info)
	if len(info.Brokers) != 3 {
		t.Errorf("brokers = %d, want 3", len(info.Brokers))
	}
	wantPorts := map[int32]int32{1: 19092, 2: 19093, 3: 19094}
	for _, b := range info.Brokers {
		if wantPorts[b.NodeID] != b.Port || b.Host != "localhost" {
			t.Errorf("broker %d advertised as %s:%d", b.NodeID, b.Host, b.Port)
		}
	}
	if info.ClusterID != "MkU3OEVBNTcwNTJENDM2Qk" {
		t.Errorf("cluster id %q", info.ClusterID)
	}

	// KRaft: the "controller" a client sees in Metadata is NOT the active
	// controller (brokers report a random live broker). Compare with the quorum.
	out := dockerExec(t, fx.ContainerKafka1, "/opt/kafka/bin/kafka-metadata-quorum.sh",
		"--bootstrap-server", fx.InternalListener, "describe", "--status")
	m := reQuorumLeader.FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("cannot parse quorum status:\n%s", out)
	}
	seen := map[int32]bool{}
	for i := 0; i < 6; i++ {
		ta.metaCache.InvalidateBroker(c.brokerID)
		ta.pool.EvictBroker(c.brokerID)
		ci, err := ta.GetClusterInfo(c.profileID, c.brokerID)
		if err != nil {
			t.Fatal(err)
		}
		seen[ci.ControllerID] = true
	}
	t.Logf("active KRaft controller (quorum leader) = %s; app reported controller ids %v", m[1], keys(seen))
	if len(seen) > 1 || !seen[atoi32(m[1])] {
		t.Errorf("'Controller' shown by the app (%v) is not the active KRaft controller %s", keys(seen), m[1])
	}

	stats, err := ta.GetClusterStats(c.profileID, c.brokerID)
	if err != nil {
		t.Fatal(err)
	}
	cliT := cliTopics(t, fx.ContainerKafka1)
	desc := kafkaCLI(t, fx.ContainerKafka1, "kafka-topics.sh", "--describe", "--exclude-internal")
	parts := len(rePart.FindAllString(desc, -1))
	t.Logf("app stats %+v; CLI topics=%d partitions=%d", stats, len(cliT), parts)
	if stats.BrokerCount != 3 || stats.TopicCount != len(cliT) || stats.TotalPartitions != parts ||
		stats.UnderReplicatedPartitions != 0 || stats.OfflinePartitions != 0 {
		t.Errorf("stats %+v disagree with broker (topics=%d partitions=%d urp=0 offline=0)", stats, len(cliT), parts)
	}

	// Per-partition leader / replicas / ISR.
	for _, topic := range []string{fx.TopicJSON, fx.TopicString, fx.TopicLoad} {
		md, err := ta.GetTopicMetadata(c.profileID, c.brokerID, topic)
		if err != nil {
			t.Fatal(err)
		}
		ct := cliDescribeTopic(t, fx.ContainerKafka1, topic)
		if len(md.Partitions) != ct.Partitions {
			t.Errorf("%s: app %d partitions, CLI %d", topic, len(md.Partitions), ct.Partitions)
			continue
		}
		for i, p := range md.Partitions {
			cp := ct.Parts[i]
			if p.Partition != cp.Partition || p.Leader != cp.Leader || !sameSet(p.Replicas, cp.Replicas) || !sameSet(p.ISR, cp.ISR) {
				t.Errorf("%s p%d: app leader=%d replicas=%v isr=%v; CLI leader=%d replicas=%v isr=%v",
					topic, p.Partition, p.Leader, p.Replicas, p.ISR, cp.Leader, cp.Replicas, cp.ISR)
			}
		}
	}
}

// Stop broker 3 while a 60k-message observer is running, check the health
// view, the stream, and reconnects; then bring it back.
func TestE2E_Cluster_BrokerDown(t *testing.T) {
	ta := newTestApp(t)
	c := ta.addBroker(t, "plain", plainOpts())

	if _, err := ta.GetClusterStats(c.profileID, c.brokerID); err != nil { // warm the 15s cache
		t.Fatal(err)
	}

	sid, err := ta.StartObserver(c.profileID, c.brokerID, fx.TopicLoad, "earliest")
	if err != nil {
		t.Fatal(err)
	}
	defer ta.StopSession(sid)
	ta.events.waitStream(sid, 5000, 30*time.Second)
	before := len(ta.events.streamMsgs(sid))

	t.Cleanup(func() { restartBroker(t, fx.ContainerKafka3) })
	stopAt := time.Now()
	if out, err := exec.Command("docker", "stop", fx.ContainerKafka3).CombinedOutput(); err != nil {
		t.Fatalf("docker stop: %v %s", err, out)
	}
	t.Logf("stopped broker 3 after %d/%d messages (stop took %s)", before, fx.CountLoad, time.Since(stopAt).Round(time.Millisecond))

	// Stream continuity across the failover.
	msgs := ta.events.waitStream(sid, fx.CountLoad, 120*time.Second)
	uniq := map[string]bool{}
	for _, m := range msgs {
		uniq[fmt.Sprintf("%d/%d", m.Partition, m.Offset)] = true
	}
	t.Logf("observer after broker stop: %d events, %d unique (partition,offset), %d duplicates, complete after %s",
		len(msgs), len(uniq), len(msgs)-len(uniq), time.Since(stopAt).Round(time.Second))
	if len(uniq) != fx.CountLoad {
		t.Errorf("observer lost messages across broker failover: %d/%d unique", len(uniq), fx.CountLoad)
	}

	// Health view: first answer comes from the 15s cache.
	stale, _ := ta.GetClusterStats(c.profileID, c.brokerID)
	t.Logf("stats immediately (cached): %+v", stale)
	// The stopped broker leaves the metadata only once the controller fences it
	// (broker.session.timeout.ms = 9s), so poll; the 15s cache is bypassed each time.
	var stats broker.ClusterStats
	fenceStart := time.Now()
	for {
		ta.metaCache.InvalidateBroker(c.brokerID) // equivalent to the 15s TTL expiring
		stats, err = ta.GetClusterStats(c.profileID, c.brokerID)
		if err != nil {
			t.Fatalf("GetClusterStats with one broker down: %v", err)
		}
		if stats.BrokerCount == 2 || time.Since(fenceStart) > 20*time.Second {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Logf("broker count %d after %s", stats.BrokerCount, time.Since(fenceStart).Round(100*time.Millisecond))
	urpCLI := countPartitionLines(kafkaCLI(t, fx.ContainerKafka1, "kafka-topics.sh", "--describe", "--under-replicated-partitions", "--exclude-internal"))
	offCLI := countPartitionLines(kafkaCLI(t, fx.ContainerKafka1, "kafka-topics.sh", "--describe", "--unavailable-partitions", "--exclude-internal"))
	t.Logf("stats with broker 3 down: %+v; CLI under-replicated=%d unavailable=%d", stats, urpCLI, offCLI)
	if stats.BrokerCount != 2 {
		t.Errorf("broker count = %d, want 2", stats.BrokerCount)
	}
	// An offline RF=1 partition keeps its ISR under KRaft, so the CLI lists it as
	// unavailable but not as under-replicated; the two sets don't overlap here.
	if stats.UnderReplicatedPartitions != urpCLI {
		t.Errorf("app URP = %d, CLI under-replicated = %d", stats.UnderReplicatedPartitions, urpCLI)
	}
	if stats.OfflinePartitions != offCLI {
		t.Errorf("app offline = %d, CLI unavailable = %d", stats.OfflinePartitions, offCLI)
	}
	if stats.TotalPartitions != stale.TotalPartitions {
		t.Errorf("total partitions with a broker down = %d, want %d (offline partitions must still be counted)", stats.TotalPartitions, stale.TotalPartitions)
	}
	// Topic detail must show the offline partitions too, with leader -1.
	for _, topic := range []string{fx.TopicBinary, fx.TopicSparse, fx.TopicTimestamps} {
		md, err := ta.GetTopicMetadata(c.profileID, c.brokerID, topic)
		if err != nil {
			t.Errorf("GetTopicMetadata(%s): %v", topic, err)
			continue
		}
		for _, p := range md.Partitions {
			if p.Leader < 0 {
				t.Logf("%s/%d offline in topic detail (error %q)", topic, p.Partition, p.Error)
			}
		}
	}
	info, err := ta.GetClusterInfo(c.profileID, c.brokerID)
	if err == nil {
		t.Logf("cluster info with broker down (may be cached for 60s): %d brokers", len(info.Brokers))
	}

	// Connections: dead broker alone = clear error; dead broker first in the list = still works.
	err, el := withinErr(t, 30*time.Second, "TestConnectionDirect(dead)", func() error {
		return ta.TestConnectionDirect([]string{fx.PlainBootstrap3}, profile.TLSConfig{}, profile.SASLConfig{}, "")
	})
	if err == nil {
		t.Errorf("connection to the stopped broker succeeded")
	} else {
		errMsg(t, "broker-down/only-dead-seed", err)
	}
	t.Logf("dead-seed test took %s", el.Round(time.Millisecond))
	c2 := ta.addBroker(t, "dead-first", brokerOpts{addrs: []string{fx.PlainBootstrap3, fx.PlainBootstrap1}})
	if topics, err := ta.ListTopics(c2.profileID, c2.brokerID); err != nil || len(topics) == 0 {
		t.Errorf("seed list with a dead broker first: %v", err)
	}

	// Recovery.
	restartBroker(t, fx.ContainerKafka3)
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		ta.metaCache.InvalidateBroker(c.brokerID)
		s, err := ta.GetClusterStats(c.profileID, c.brokerID)
		if err == nil && s.BrokerCount == 3 && s.UnderReplicatedPartitions == 0 && s.OfflinePartitions == 0 {
			t.Logf("recovered: %+v", s)
			return
		}
		time.Sleep(2 * time.Second)
	}
	t.Errorf("cluster stats did not return to healthy within 90s of restart")
}

// A broker dies while messages are actively being produced and observed.
// Every acknowledged message must reach the observer, and we measure the stall.
func TestE2E_Cluster_MidStreamBrokerLoss(t *testing.T) {
	ta := newTestApp(t)
	c := ta.addBroker(t, "plain", plainOpts())
	topic := createScratchTopic(t, ta, c, "e2e.failover", 6, 3)

	sid, err := ta.StartObserver(c.profileID, c.brokerID, topic, "latest")
	if err != nil {
		t.Fatal(err)
	}
	defer ta.StopSession(sid)
	time.Sleep(3 * time.Second) // observer assigned at "latest"

	prod, err := kgo.NewClient(kgo.SeedBrokers(fx.PlainBootstraps...), kgo.DefaultProduceTopic(topic))
	if err != nil {
		t.Fatal(err)
	}
	defer prod.Close()
	var acked, failed atomic.Int64
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; ctx.Err() == nil; i++ {
			prod.Produce(ctx, &kgo.Record{Key: []byte(fmt.Sprintf("f-%d", i)), Value: []byte("x")}, func(_ *kgo.Record, err error) {
				if err != nil {
					failed.Add(1)
				} else {
					acked.Add(1)
				}
			})
			time.Sleep(2 * time.Millisecond)
		}
		_ = prod.Flush(context.Background())
	}()

	t.Cleanup(func() { restartBroker(t, fx.ContainerKafka2) })
	time.Sleep(6 * time.Second)
	stopAt := time.Now()
	_ = exec.Command("docker", "kill", "--signal", "SIGKILL", fx.ContainerKafka2).Run() // hard crash, no controlled shutdown
	t.Logf("killed broker 2 at %d acked messages", acked.Load())

	// Track the arrival gap around the failure.
	var maxGap time.Duration
	last, lastN := time.Now(), 0
	for time.Since(stopAt) < 15*time.Second {
		n := len(ta.events.streamMsgs(sid))
		if n != lastN {
			if g := time.Since(last); g > maxGap {
				maxGap = g
			}
			last, lastN = time.Now(), n
		}
		time.Sleep(20 * time.Millisecond)
	}
	<-done
	want := int(acked.Load())
	msgs := ta.events.waitStream(sid, want, 90*time.Second)
	uniq := map[string]bool{}
	for _, m := range msgs {
		uniq[fmt.Sprintf("%d/%d", m.Partition, m.Offset)] = true
	}
	t.Logf("produced acked=%d failed=%d; observer received %d (%d unique); longest stall %s",
		want, failed.Load(), len(msgs), len(uniq), maxGap.Round(time.Millisecond))
	if len(uniq) < want {
		t.Errorf("observer is missing %d acknowledged messages after a broker crash", want-len(uniq))
	}
}

func restartBroker(t *testing.T, container string) {
	_ = exec.Command("docker", "start", container).Run()
	deadline := time.Now().Add(120 * time.Second)
	for time.Now().Before(deadline) {
		out, _ := exec.Command("docker", "inspect", "-f", "{{.State.Health.Status}}", container).Output()
		if strings.TrimSpace(string(out)) == "healthy" {
			return
		}
		time.Sleep(2 * time.Second)
	}
	t.Logf("WARNING: %s not healthy after restart", container)
}

func countPartitionLines(out string) int { return len(rePart.FindAllString(out, -1)) }

func sameSet(a, b []int32) bool {
	if len(a) != len(b) {
		return false
	}
	x := append([]int32(nil), a...)
	y := append([]int32(nil), b...)
	sort.Slice(x, func(i, j int) bool { return x[i] < x[j] })
	sort.Slice(y, func(i, j int) bool { return y[i] < y[j] })
	for i := range x {
		if x[i] != y[i] {
			return false
		}
	}
	return true
}

func keys(m map[int32]bool) []int32 {
	var out []int32
	for k := range m {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func atoi32(s string) int32 {
	var n int32
	fmt.Sscan(s, &n)
	return n
}
