// manytopics creates or deletes N small topics (e2e.perf.NNNN) on the local
// plain cluster, for the "list 500+ topics" measurements.
//
//	go run ./e2e/perf/manytopics -n 520          # create
//	go run ./e2e/perf/manytopics -delete         # delete all e2e.perf.*
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"

	fx "kafkalet/e2e/fixtures"
)

const prefix = "e2e.perf."

func main() {
	n := flag.Int("n", 520, "topics to create")
	del := flag.Bool("delete", false, "delete all e2e.perf.* topics")
	flag.Parse()

	cl, err := kgo.NewClient(kgo.SeedBrokers(fx.PlainBootstraps...))
	if err != nil {
		log.Fatal(err)
	}
	defer cl.Close()
	adm := kadm.NewClient(cl)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	if *del {
		td, err := adm.ListTopics(ctx)
		if err != nil {
			log.Fatal(err)
		}
		var names []string
		for _, t := range td.Names() {
			if strings.HasPrefix(t, prefix) {
				names = append(names, t)
			}
		}
		for i := 0; i < len(names); i += 100 {
			end := min(i+100, len(names))
			if _, err := adm.DeleteTopics(ctx, names[i:end]...); err != nil {
				log.Fatal(err)
			}
		}
		fmt.Printf("deleted %d topics\n", len(names))
		return
	}

	start := time.Now()
	var names []string
	for i := 0; i < *n; i++ {
		names = append(names, fmt.Sprintf("%s%04d", prefix, i))
	}
	created := 0
	for i := 0; i < len(names); i += 100 {
		end := min(i+100, len(names))
		resp, err := adm.CreateTopics(ctx, 1, 1, nil, names[i:end]...)
		if err != nil {
			log.Fatal(err)
		}
		for _, r := range resp.Sorted() {
			if r.Err == nil || strings.Contains(r.Err.Error(), "TOPIC_ALREADY_EXISTS") {
				created++
			} else {
				log.Printf("%s: %v", r.Topic, r.Err)
			}
		}
	}
	fmt.Printf("%d/%d topics present in %s\n", created, *n, time.Since(start).Round(time.Millisecond))
}
