//go:build e2e

package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	fx "kafkalet/e2e/fixtures"
	"kafkalet/internal/stream"
)

// Backend performance. Opt-in (KAFKALET_E2E_PERF=1) because it needs the 500+
// topics from `go run ./e2e/perf/manytopics` and takes a while.
func perfOnly(t *testing.T) {
	if os.Getenv("KAFKALET_E2E_PERF") != "1" {
		t.Skip("set KAFKALET_E2E_PERF=1 (and create topics with e2e/perf/manytopics)")
	}
}

func rssMB() float64 {
	out, _ := exec.Command("ps", "-o", "rss=", "-p", strconv.Itoa(os.Getpid())).Output()
	kb, _ := strconv.Atoi(strings.TrimSpace(string(out)))
	return float64(kb) / 1024
}

func heapMB() float64 {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return float64(m.HeapInuse) / (1 << 20)
}

func TestE2E_Perf_ListManyTopics(t *testing.T) {
	perfOnly(t)
	ta := newTestApp(t)
	c := ta.addBroker(t, "plain", plainOpts())
	var durs []time.Duration
	n := 0
	for i := 0; i < 7; i++ {
		ta.InvalidateTopicsCache(c.brokerID)
		start := time.Now()
		topics, err := ta.ListTopics(c.profileID, c.brokerID)
		if err != nil {
			t.Fatal(err)
		}
		durs = append(durs, time.Since(start))
		n = len(topics)
	}
	sort.Slice(durs, func(i, j int) bool { return durs[i] < durs[j] })
	start := time.Now()
	_, _ = ta.ListTopics(c.profileID, c.brokerID)
	cached := time.Since(start)
	ta.metaCache.InvalidateBroker(c.brokerID)
	start = time.Now()
	stats, err := ta.GetClusterStats(c.profileID, c.brokerID)
	statsDur := time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("PERF list-topics n=%d uncached median=%s min=%s max=%s cached=%s; cluster-stats %s (%+v)",
		n, durs[len(durs)/2], durs[0], durs[len(durs)-1], cached, statsDur, stats)
	if n < 500 {
		t.Errorf("only %d topics: run `go run ./e2e/perf/manytopics -n 520` first", n)
	}
}

// Streams the 60k-message topic through an emitter that does what Wails does
// per event (JSON-encode the payload) but keeps nothing, and samples memory.
func TestE2E_Perf_Stream60k(t *testing.T) {
	perfOnly(t)
	ta := newTestApp(t)
	var count, bytes atomic.Int64
	ta.streamMgr = stream.NewManager(ta.ctx, func(name string, data any) {
		if !strings.HasPrefix(name, "stream:") {
			return
		}
		b, _ := json.Marshal(data)
		bytes.Add(int64(len(b)))
		count.Add(1)
	})
	c := ta.addBroker(t, "plain", plainOpts())

	runtime.GC()
	baseRSS, baseHeap := rssMB(), heapMB()
	var peakRSS, peakHeap float64
	var mu sync.Mutex
	stop := make(chan struct{})
	go func() {
		tk := time.NewTicker(50 * time.Millisecond)
		defer tk.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tk.C:
				r, h := rssMB(), heapMB()
				mu.Lock()
				peakRSS, peakHeap = max(peakRSS, r), max(peakHeap, h)
				mu.Unlock()
			}
		}
	}()

	start := time.Now()
	sid, err := ta.StartObserver(c.profileID, c.brokerID, fx.TopicLoad, "earliest")
	if err != nil {
		t.Fatal(err)
	}
	var first time.Duration
	deadline := time.Now().Add(2 * time.Minute)
	for count.Load() < fx.CountLoad && time.Now().Before(deadline) {
		if first == 0 && count.Load() > 0 {
			first = time.Since(start)
		}
		time.Sleep(5 * time.Millisecond)
	}
	total := time.Since(start)
	_ = ta.StopSession(sid)
	close(stop)
	mu.Lock()
	defer mu.Unlock()
	rate := float64(count.Load()) / total.Seconds()
	t.Logf("PERF stream-60k received=%d first-msg=%s all=%s rate=%.0f msg/s json=%.1f MB; RSS base=%.0f peak=%.0f MB; heap base=%.0f peak=%.0f MB",
		count.Load(), first.Round(time.Millisecond), total.Round(time.Millisecond), rate,
		float64(bytes.Load())/(1<<20), baseRSS, peakRSS, baseHeap, peakHeap)
	if count.Load() != fx.CountLoad {
		t.Errorf("received %d/%d", count.Load(), fx.CountLoad)
	}
}
