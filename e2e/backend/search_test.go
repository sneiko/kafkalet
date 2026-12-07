//go:build e2e

package main

import (
	"testing"
	"time"

	fx "kafkalet/e2e/fixtures"
	"kafkalet/internal/search"
)

func TestE2E_Search(t *testing.T) {
	ta := newTestApp(t)
	plain := ta.addBroker(t, "plain", plainOpts())
	withSR := ta.addBroker(t, "plain-sr", plainSROpts())

	purchases := 0
	for i := 0; i < fx.CountJSON; i++ {
		if i%3 == 1 {
			purchases++
		}
	}
	cases := []struct {
		name      string
		c         conn
		req       search.SearchRequest
		wantCount int // -1 = just must finish
	}{
		{"regex-key", plain, search.SearchRequest{Topic: fx.TopicJSON, KeyPattern: `^user-01[0-9]$`, UseRegex: true}, 10},
		{"substring-value-case-insensitive", plain, search.SearchRequest{Topic: fx.TopicJSON, ValuePattern: `"EVENT":"PURCHASE"`}, purchases},
		{"key-and-value", plain, search.SearchRequest{Topic: fx.TopicJSON, KeyPattern: "user-00", ValuePattern: "purchase"}, 3},
		{"max-results", plain, search.SearchRequest{Topic: fx.TopicLoad, ValuePattern: "payload", MaxResults: 5}, 5},
		{"load-60k-regex", plain, search.SearchRequest{Topic: fx.TopicLoad, ValuePattern: `"seq":5999[0-9],`, UseRegex: true}, 10},
		{"timestamp-window", plain, search.SearchRequest{Topic: fx.TopicTimestamps, ValuePattern: "hour",
			TimestampFrom: ms(fx.TimestampBase.Add(3 * time.Hour)), TimestampTo: ms(fx.TimestampBase.Add(6 * time.Hour))}, 3},
		{"sparse-topic-empty-partitions", plain, search.SearchRequest{Topic: fx.TopicSparse, ValuePattern: "needle"}, fx.CountSparse},
		{"avro-decoded-value", withSR, search.SearchRequest{Topic: fx.TopicAvro, ValuePattern: "customer-0"}, fx.CountAvro},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Now()
			sid, err := ta.StartSearch(tc.c.profileID, tc.c.brokerID, tc.req)
			if err != nil {
				t.Fatalf("StartSearch: %v", err)
			}
			defer ta.StopSearch(sid)
			prog, matches, done := ta.events.waitSearchDone(sid, 20*time.Second)
			t.Logf("done=%v scanned=%d est=%d matched=%d in %s", done, prog.Scanned, prog.TotalEst, len(matches), time.Since(start).Round(time.Millisecond))
			if !done {
				t.Errorf("search never reported Done within 20s (progress %+v, %d matches so far)", prog, len(matches))
			}
			if tc.wantCount >= 0 && len(matches) != tc.wantCount {
				t.Errorf("matches = %d, want %d", len(matches), tc.wantCount)
			}
		})
	}

	_, err := ta.StartSearch(plain.profileID, plain.brokerID, search.SearchRequest{Topic: fx.TopicJSON, KeyPattern: "([", UseRegex: true})
	if err == nil {
		t.Errorf("invalid regex accepted")
	} else {
		errMsg(t, "search/invalid-regex", err)
	}
}

func ms(t time.Time) *int64 { v := t.UnixMilli(); return &v }
