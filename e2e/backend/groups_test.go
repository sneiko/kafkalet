//go:build e2e

package main

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"

	fx "kafkalet/e2e/fixtures"
	"kafkalet/internal/broker"
)

// commitDirect commits offsets for a group with an independent admin client.
func commitDirect(t *testing.T, group, topic string, offsets map[int32]int64) {
	t.Helper()
	c, err := kgo.NewClient(kgo.SeedBrokers(fx.PlainBootstraps...))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	o := make(kadm.Offsets)
	for p, off := range offsets {
		o.AddOffset(topic, p, off, -1)
	}
	resp, err := kadm.NewClient(c).CommitOffsets(context.Background(), group, o)
	if err == nil {
		err = resp.Error()
	}
	if err != nil {
		t.Fatalf("commit %s: %v", group, err)
	}
}

// startMember runs an independent group consumer (auto-commit on) until stop is called.
func startMember(t *testing.T, group, topic, clientID string) (stop func()) {
	t.Helper()
	c, err := kgo.NewClient(
		kgo.SeedBrokers(fx.PlainBootstraps...),
		kgo.ConsumerGroup(group), kgo.ConsumeTopics(topic), kgo.ClientID(clientID),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()),
		kgo.AutoCommitInterval(time.Second),
	)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			c.PollFetches(ctx)
		}
	}()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		rows, _ := cliDescribeGroup(t, fx.ContainerKafka1, group)
		if len(rows) > 0 && rows[0].ConsumerID != "-" {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	time.Sleep(2 * time.Second) // let one auto-commit happen
	return func() {
		cancel()
		<-done
		c.Close()
	}
}

func TestE2E_Groups_LagMatchesCLI(t *testing.T) {
	ta := newTestApp(t)
	c := ta.addBroker(t, "plain", plainOpts())

	all, err := ta.ListAllConsumerGroups(c.profileID, c.brokerID)
	if err != nil {
		t.Fatal(err)
	}
	var lagging *broker.GroupSummary
	for i := range all {
		if all[i].GroupID == fx.GroupLagging {
			lagging = &all[i]
		}
	}
	rows, raw := cliDescribeGroup(t, fx.ContainerKafka1, fx.GroupLagging)
	var cliLag int64
	for _, r := range rows {
		cliLag += r.Lag
	}
	if lagging == nil {
		t.Fatalf("%s not listed; CLI:\n%s", fx.GroupLagging, raw)
	}
	t.Logf("app: %+v ; CLI total lag %d", *lagging, cliLag)
	if lagging.TotalLag != cliLag || cliLag != fx.LaggingLag {
		t.Errorf("total lag app=%d CLI=%d want %d", lagging.TotalLag, cliLag, fx.LaggingLag)
	}
	if lagging.State != "Empty" {
		t.Errorf("state = %q, want Empty", lagging.State)
	}

	detail, err := ta.GetConsumerGroupDetail(c.profileID, c.brokerID, fx.GroupLagging)
	if err != nil {
		t.Fatal(err)
	}
	if len(detail.Topics) != 1 || len(detail.Topics[0].Partitions) != len(rows) {
		t.Fatalf("detail %+v vs %d CLI rows", detail, len(rows))
	}
	for i, p := range detail.Topics[0].Partitions {
		r := rows[i]
		if p.Partition != r.Partition || p.CommitOffset != r.Current || p.LogEndOffset != r.LogEnd || p.Lag != r.Lag {
			t.Errorf("p%d app commit=%d leo=%d lag=%d; CLI %d/%d/%d", p.Partition, p.CommitOffset, p.LogEndOffset, p.Lag, r.Current, r.LogEnd, r.Lag)
		}
	}

	perTopic, err := ta.ListConsumerGroups(c.profileID, c.brokerID, fx.TopicJSON)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, g := range perTopic {
		if g.GroupID == fx.GroupLagging {
			found = true
			if g.TotalLag != cliLag {
				t.Errorf("per-topic lag %d, CLI %d", g.TotalLag, cliLag)
			}
		}
	}
	if !found {
		t.Errorf("per-topic group list misses %s", fx.GroupLagging)
	}

	// Lag must move when new messages arrive (no stale caching). Scratch topic so
	// the fixture topics keep their exact message counts.
	topic := createScratchTopic(t, ta, c, "e2e.lagmove", 1, 1)
	group := uniqueName("e2e.lagmove")
	commitDirect(t, group, topic, map[int32]int64{0: 0})
	defer ta.DeleteConsumerGroup(c.profileID, c.brokerID, group)
	for i := 1; i <= 3; i++ {
		if err := ta.ProduceMessage(c.profileID, c.brokerID, brokerProduce(topic, "k", "{}", 0)); err != nil {
			t.Fatal(err)
		}
		all, _ = ta.ListAllConsumerGroups(c.profileID, c.brokerID)
		for _, g := range all {
			if g.GroupID == group && g.TotalLag != int64(i) {
				t.Errorf("lag after producing %d messages = %d", i, g.TotalLag)
			}
		}
	}
}

func TestE2E_Groups_Members(t *testing.T) {
	ta := newTestApp(t)
	c := ta.addBroker(t, "plain", plainOpts())
	group := uniqueName("e2e.members")
	stop := startMember(t, group, fx.TopicString, "e2e-member-client")
	defer stop()

	members, err := ta.DescribeConsumerGroupMembers(c.profileID, c.brokerID, group)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("members: %+v", members)
	if len(members) != 1 || members[0].ClientID != "e2e-member-client" || len(members[0].Topics) != 1 || members[0].Topics[0] != fx.TopicString {
		t.Errorf("unexpected members %+v", members)
	}
	all, _ := ta.ListAllConsumerGroups(c.profileID, c.brokerID)
	for _, g := range all {
		if g.GroupID == group && g.State != "Stable" {
			t.Errorf("active group state %q", g.State)
		}
	}
}

func TestE2E_Groups_ResetInactive(t *testing.T) {
	ta := newTestApp(t)
	c := ta.addBroker(t, "plain", plainOpts())
	group := uniqueName("e2e.reset")
	commitDirect(t, group, fx.TopicTimestamps, map[int32]int64{0: 20})
	commitDirect(t, group, fx.TopicString, map[int32]int64{0: 7, 1: 7, 2: 7}) // another topic, must stay untouched
	defer ta.DeleteConsumerGroup(c.profileID, c.brokerID, group)

	current := func(topic string, p int32) int64 {
		rows, _ := cliDescribeGroup(t, fx.ContainerKafka1, group)
		for _, r := range rows {
			if r.Topic == topic && r.Partition == p {
				return r.Current
			}
		}
		return -99
	}
	steps := []struct {
		offset string
		want   int64
	}{
		{"earliest", 0},
		{"latest", fx.CountTimestamps},
		{itoa(fx.TimestampBase.Add(5 * time.Hour).UnixMilli()), 5},
		{itoa(fx.TimestampBase.Add(5*time.Hour + time.Minute).UnixMilli()), 6},
		{itoa(fx.TimestampBase.Add(1000 * time.Hour).UnixMilli()), fx.CountTimestamps},
	}
	for _, s := range steps {
		err := ta.ResetConsumerGroup(c.profileID, c.brokerID, fx.TopicTimestamps, group, s.offset)
		if err != nil {
			t.Errorf("reset to %s: %v", s.offset, err)
			continue
		}
		if got := current(fx.TopicTimestamps, 0); got != s.want {
			t.Errorf("reset to %s: CLI current offset %d, want %d", s.offset, got, s.want)
		}
	}
	for p := int32(0); p < 3; p++ {
		if got := current(fx.TopicString, p); got != 7 {
			t.Errorf("reset of %s changed %s p%d to %d", fx.TopicTimestamps, fx.TopicString, p, got)
		}
	}
	if err := ta.ResetConsumerGroup(c.profileID, c.brokerID, fx.TopicTimestamps, group, "yesterday"); err == nil {
		t.Errorf("invalid reset value accepted")
	} else {
		errMsg(t, "reset/invalid-value", err)
	}

	// Multi-partition topic, all partitions.
	commitDirect(t, group, fx.TopicJSON, map[int32]int64{0: 5, 1: 5, 2: 5, 3: 5, 4: 5, 5: 5})
	if err := ta.ResetConsumerGroup(c.profileID, c.brokerID, fx.TopicJSON, group, "latest"); err != nil {
		t.Fatal(err)
	}
	ends := cliOffsets(t, fx.ContainerKafka1, fx.TopicJSON, "-1")
	for p, e := range ends {
		if got := current(fx.TopicJSON, p); got != e {
			t.Errorf("%s p%d = %d after reset latest, want %d", fx.TopicJSON, p, got, e)
		}
	}
}

// kafka-consumer-groups.sh refuses to reset an active group. What does the app do?
func TestE2E_Groups_ResetActive(t *testing.T) {
	ta := newTestApp(t)
	c := ta.addBroker(t, "plain", plainOpts())
	group := uniqueName("e2e.active")
	stop := startMember(t, group, fx.TopicTimestamps, "e2e-active")
	defer stop()

	before, _ := cliDescribeGroup(t, fx.ContainerKafka1, group)
	err := ta.ResetConsumerGroup(c.profileID, c.brokerID, fx.TopicTimestamps, group, "earliest")
	after, _ := cliDescribeGroup(t, fx.ContainerKafka1, group)
	t.Logf("active group before=%+v after=%+v", before, after)
	if err == nil {
		t.Errorf("ResetConsumerGroup on an ACTIVE group reported success")
	} else {
		errMsg(t, "reset/active-group", err)
		if !strings.Contains(strings.ToLower(err.Error()), "active") && !strings.Contains(strings.ToLower(err.Error()), "member") {
			t.Errorf("error does not tell the user the group is active / must be stopped first: %v", err)
		}
	}

	err = ta.DeleteConsumerGroup(c.profileID, c.brokerID, group)
	if err == nil {
		t.Errorf("deleting an active group succeeded")
	} else {
		errMsg(t, "delete/active-group", err)
	}
}

func TestE2E_Groups_Delete(t *testing.T) {
	ta := newTestApp(t)
	c := ta.addBroker(t, "plain", plainOpts())
	group := uniqueName("e2e.delete")
	commitDirect(t, group, fx.TopicJSON, map[int32]int64{0: 1})
	if err := ta.DeleteConsumerGroup(c.profileID, c.brokerID, group); err != nil {
		t.Fatalf("delete inactive group: %v", err)
	}
	for _, g := range cliGroups(t, fx.ContainerKafka1) {
		if g == group {
			t.Errorf("group still listed by CLI after delete")
		}
	}
	err := ta.DeleteConsumerGroup(c.profileID, c.brokerID, "e2e.never-existed")
	if err == nil {
		t.Logf("deleting a non-existent group returns no error")
	} else {
		errMsg(t, "delete/missing-group", err)
	}
	d, err := ta.GetConsumerGroupDetail(c.profileID, c.brokerID, "e2e.never-existed")
	t.Logf("detail of a non-existent group: %+v err=%v", d, err)
	if err == nil && d.State != "Dead" {
		t.Errorf("non-existent group reported as %q without error", d.State)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
