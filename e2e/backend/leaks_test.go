//go:build e2e

package main

import (
	"runtime"
	"testing"
	"time"

	fx "kafkalet/e2e/fixtures"
	"kafkalet/internal/search"
)

// Opening and closing many tabs must not leak goroutines / Kafka clients.
func TestE2E_Leaks_SessionsReleaseResources(t *testing.T) {
	ta := newTestApp(t)
	c := ta.addBroker(t, "plain", plainOpts())
	// Warm up pooled clients and lazy globals.
	if _, err := ta.ListTopics(c.profileID, c.brokerID); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	base := runtime.NumGoroutine()

	for round := 0; round < 3; round++ {
		var obs, cons, srch []string
		for i := 0; i < 10; i++ {
			sid, err := ta.StartObserver(c.profileID, c.brokerID, fx.TopicLoad, "earliest")
			if err != nil {
				t.Fatal(err)
			}
			obs = append(obs, sid)
		}
		for i := 0; i < 3; i++ {
			sid, err := ta.StartConsumer(c.profileID, c.brokerID, fx.TopicString, uniqueName("e2e.leak"), "earliest")
			if err != nil {
				t.Fatal(err)
			}
			cons = append(cons, sid)
		}
		for i := 0; i < 3; i++ {
			sid, err := ta.StartSearch(c.profileID, c.brokerID, search.SearchRequest{Topic: fx.TopicLoad, ValuePattern: "nomatch-xyz"})
			if err != nil {
				t.Fatal(err)
			}
			srch = append(srch, sid)
		}
		time.Sleep(3 * time.Second)
		peak := runtime.NumGoroutine()
		for _, s := range append(obs, cons...) {
			_ = ta.StopSession(s)
		}
		for _, s := range srch {
			_ = ta.StopSearch(s)
		}
		time.Sleep(5 * time.Second)
		t.Logf("round %d: goroutines base=%d peak=%d after-stop=%d", round, base, peak, runtime.NumGoroutine())
	}
	if after := runtime.NumGoroutine(); after > base+10 {
		t.Errorf("goroutines did not return to baseline after stopping all sessions: base=%d after=%d", base, after)
	}
}
