// Command seed (re)creates the deterministic e2e data set on the local docker
// clusters. It talks to Kafka with franz-go directly — NOT through kafkalet's own
// code — so the data it writes is an independent ground truth for the tests.
//
//	go run ./e2e/seed -clusters plain,scram,tls
package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/linkedin/goavro/v2"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/sasl/scram"

	fx "kafkalet/e2e/fixtures"
)

func main() {
	clusters := flag.String("clusters", "plain,scram,tls", "comma-separated clusters to seed")
	flag.Parse()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	for _, c := range strings.Split(*clusters, ",") {
		start := time.Now()
		var err error
		switch strings.TrimSpace(c) {
		case "plain":
			err = seedPlain(ctx)
		case "scram":
			err = seedScram(ctx)
		case "tls":
			err = seedTLS(ctx)
		case "":
			continue
		default:
			err = fmt.Errorf("unknown cluster %q", c)
		}
		if err != nil {
			log.Fatalf("seed %s: %v", c, err)
		}
		log.Printf("seeded %s in %s", c, time.Since(start).Round(time.Millisecond))
	}
}

// ── clients ──────────────────────────────────────────────────────────────────

func plainClient(extra ...kgo.Opt) (*kgo.Client, error) {
	return kgo.NewClient(append([]kgo.Opt{kgo.SeedBrokers(fx.PlainBootstraps...)}, extra...)...)
}

func scramClient(extra ...kgo.Opt) (*kgo.Client, error) {
	return kgo.NewClient(append([]kgo.Opt{
		kgo.SeedBrokers(fx.ScramBootstrap),
		kgo.SASL(scram.Auth{User: fx.ScramAdminUser, Pass: fx.ScramAdminPass}.AsSha512Mechanism()),
	}, extra...)...)
}

func mtlsClient(extra ...kgo.Opt) (*kgo.Client, error) {
	caPEM, err := os.ReadFile(fx.Cert("ca.pem"))
	if err != nil {
		return nil, fmt.Errorf("read CA (run e2e/certs/gen-certs.sh): %w", err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(caPEM)
	cert, err := tls.LoadX509KeyPair(fx.Cert("client.pem"), fx.Cert("client.key"))
	if err != nil {
		return nil, err
	}
	return kgo.NewClient(append([]kgo.Opt{
		kgo.SeedBrokers(fx.MTLSBootstrap),
		kgo.DialTLSConfig(&tls.Config{RootCAs: pool, Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}),
	}, extra...)...)
}

// ── topics ───────────────────────────────────────────────────────────────────

// recreateTopics deletes (if present) and creates every spec, waiting until the
// broker reports the deletion complete so the new topic starts empty.
func recreateTopics(ctx context.Context, adm *kadm.Client, specs []fx.TopicSpec) error {
	names := make([]string, 0, len(specs))
	for _, s := range specs {
		names = append(names, s.Name)
	}
	existing, err := adm.ListTopics(ctx)
	if err != nil {
		return fmt.Errorf("list topics: %w", err)
	}
	var toDelete []string
	for _, n := range names {
		if existing.Has(n) {
			toDelete = append(toDelete, n)
		}
	}
	if len(toDelete) > 0 {
		if _, err := adm.DeleteTopics(ctx, toDelete...); err != nil {
			return fmt.Errorf("delete topics: %w", err)
		}
		for deadline := time.Now().Add(60 * time.Second); ; {
			td, err := adm.ListTopics(ctx, toDelete...)
			if err == nil {
				gone := true
				for _, n := range toDelete {
					if d, ok := td[n]; ok && d.Err == nil {
						gone = false
					}
				}
				if gone {
					break
				}
			}
			if time.Now().After(deadline) {
				return fmt.Errorf("topics %v not deleted in time", toDelete)
			}
			time.Sleep(500 * time.Millisecond)
		}
	}
	for _, s := range specs {
		for attempt := 0; ; attempt++ {
			resp, err := adm.CreateTopic(ctx, s.Partitions, s.RF, s.Configs, s.Name)
			if err == nil && resp.Err == nil {
				break
			}
			if attempt > 20 {
				return fmt.Errorf("create %s: %v / %v", s.Name, err, resp.Err)
			}
			time.Sleep(500 * time.Millisecond) // deletion of the old topic may still be finishing
		}
	}
	return nil
}

// ── producing ────────────────────────────────────────────────────────────────

func toRecord(topic string, m fx.Msg) *kgo.Record {
	r := &kgo.Record{Topic: topic, Key: m.Key, Value: m.Value, Timestamp: m.Timestamp}
	if m.Partition >= 0 {
		r.Partition = m.Partition
	}
	for _, h := range m.Headers {
		r.Headers = append(r.Headers, kgo.RecordHeader{Key: h.Key, Value: h.Value})
	}
	return r
}

// producers returns a default-partitioner client and a manual-partitioner client.
type producers struct{ auto, manual *kgo.Client }

func (p producers) close() { p.auto.Close(); p.manual.Close() }

func (p producers) produce(ctx context.Context, topic string, msgs []fx.Msg) error {
	var auto, manual []*kgo.Record
	for _, m := range msgs {
		r := toRecord(topic, m)
		if m.Partition >= 0 {
			manual = append(manual, r)
		} else {
			auto = append(auto, r)
		}
	}
	for _, job := range []struct {
		c     *kgo.Client
		batch []*kgo.Record
	}{{p.auto, auto}, {p.manual, manual}} {
		c, batch := job.c, job.batch
		for i := 0; i < len(batch); i += 5000 {
			end := min(i+5000, len(batch))
			if err := c.ProduceSync(ctx, batch[i:end]...).FirstErr(); err != nil {
				return fmt.Errorf("produce %s: %w", topic, err)
			}
		}
	}
	return nil
}

func newProducers(mk func(...kgo.Opt) (*kgo.Client, error)) (producers, error) {
	auto, err := mk(kgo.ProducerLinger(5 * time.Millisecond))
	if err != nil {
		return producers{}, err
	}
	manual, err := mk(kgo.RecordPartitioner(kgo.ManualPartitioner()))
	if err != nil {
		auto.Close()
		return producers{}, err
	}
	return producers{auto: auto, manual: manual}, nil
}

func gen(n int, f func(int) fx.Msg) []fx.Msg {
	out := make([]fx.Msg, n)
	for i := range out {
		out[i] = f(i)
	}
	return out
}

// ── schema registry ──────────────────────────────────────────────────────────

func registerSchema(ctx context.Context, subject, schema string) (int32, error) {
	body, _ := json.Marshal(map[string]string{"schema": schema})
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost,
		fx.SchemaRegistryURL+"/subjects/"+subject+"/versions", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/vnd.schemaregistry.v1+json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("register %s: HTTP %d %s", subject, resp.StatusCode, raw)
	}
	var out struct {
		ID int32 `json:"id"`
	}
	return out.ID, json.Unmarshal(raw, &out)
}

func wire(id int32, payload []byte) []byte {
	b := make([]byte, 5, 5+len(payload))
	binary.BigEndian.PutUint32(b[1:], uint32(id))
	return append(b, payload...)
}

func avroMsgs(ctx context.Context) ([]fx.Msg, error) {
	valID, err := registerSchema(ctx, fx.TopicAvro+"-value", fx.AvroValueSchema)
	if err != nil {
		return nil, err
	}
	keyID, err := registerSchema(ctx, fx.TopicAvro+"-key", fx.AvroKeySchema)
	if err != nil {
		return nil, err
	}
	valCodec, err := goavro.NewCodec(fx.AvroValueSchema)
	if err != nil {
		return nil, err
	}
	keyCodec, err := goavro.NewCodec(fx.AvroKeySchema)
	if err != nil {
		return nil, err
	}
	msgs := make([]fx.Msg, 0, fx.CountAvro+1)
	for i := 0; i < fx.CountAvro; i++ {
		v, err := valCodec.BinaryFromNative(nil, fx.AvroNative(i))
		if err != nil {
			return nil, fmt.Errorf("encode value %d: %w", i, err)
		}
		k, err := keyCodec.BinaryFromNative(nil, fx.AvroKey(i))
		if err != nil {
			return nil, err
		}
		msgs = append(msgs, fx.Msg{Key: wire(keyID, k), Value: wire(valID, v), Partition: -1,
			Headers: []fx.Header{{Key: "schema-id", Value: []byte(fmt.Sprint(valID))}}})
	}
	// Wire-format record that references a schema id the registry does not have.
	msgs = append(msgs, fx.Msg{Key: []byte("bad-schema"), Value: wire(999_999, []byte{0x02, 0x04}), Partition: 0})
	log.Printf("avro: value schema id %d, key schema id %d", valID, keyID)
	return msgs, nil
}

// ── clusters ─────────────────────────────────────────────────────────────────

func seedPlain(ctx context.Context) error {
	admClient, err := plainClient()
	if err != nil {
		return err
	}
	defer admClient.Close()
	adm := kadm.NewClient(admClient)

	// Remove the lagging group first so re-seeding starts clean.
	_, _ = adm.DeleteGroups(ctx, fx.GroupLagging)

	if err := recreateTopics(ctx, adm, fx.PlainTopics); err != nil {
		return err
	}
	p, err := newProducers(plainClient)
	if err != nil {
		return err
	}
	defer p.close()

	avro, err := avroMsgs(ctx)
	if err != nil {
		return err
	}
	sets := []struct {
		topic string
		msgs  []fx.Msg
	}{
		{fx.TopicJSON, gen(fx.CountJSON, fx.JSONMsg)},
		{fx.TopicString, gen(fx.CountString, fx.StringMsg)},
		{fx.TopicBinary, gen(fx.CountBinary, fx.BinaryMsg)},
		{fx.TopicAvro, avro},
		{fx.TopicCompacted, fx.CompactedMsgs()},
		{fx.TopicSparse, gen(fx.CountSparse, fx.SparseMsg)},
		{fx.TopicTimestamps, gen(fx.CountTimestamps, fx.TimestampMsg)},
		{fx.TopicLoad, gen(fx.CountLoad, fx.LoadMsg)},
	}
	for _, s := range sets {
		t0 := time.Now()
		if err := p.produce(ctx, s.topic, s.msgs); err != nil {
			return err
		}
		log.Printf("produced %6d -> %s (%s)", len(s.msgs), s.topic, time.Since(t0).Round(time.Millisecond))
	}

	return commitLaggingGroup(ctx, adm)
}

// commitLaggingGroup commits offsets for GroupLagging on TopicJSON such that the
// total lag is exactly fx.LaggingLag, spread over all partitions.
func commitLaggingGroup(ctx context.Context, adm *kadm.Client) error {
	ends, err := adm.ListEndOffsets(ctx, fx.TopicJSON)
	if err != nil {
		return err
	}
	var parts []kadm.ListedOffset
	ends.Each(func(l kadm.ListedOffset) { parts = append(parts, l) })
	sort.Slice(parts, func(i, j int) bool { return parts[i].Partition < parts[j].Partition })

	remaining := int64(fx.LaggingLag)
	offsets := make(kadm.Offsets)
	for i, l := range parts {
		lag := l.Offset / 2
		if i == len(parts)-1 {
			lag = remaining
		}
		lag = min(lag, remaining, l.Offset)
		remaining -= lag
		offsets.AddOffset(fx.TopicJSON, l.Partition, l.Offset-lag, -1)
	}
	if remaining != 0 {
		return fmt.Errorf("could not distribute lag, %d left", remaining)
	}
	resp, err := adm.CommitOffsets(ctx, fx.GroupLagging, offsets)
	if err != nil {
		return err
	}
	if err := resp.Error(); err != nil {
		return err
	}
	log.Printf("group %s committed with total lag %d", fx.GroupLagging, fx.LaggingLag)
	return nil
}

func seedScram(ctx context.Context) error {
	c, err := scramClient()
	if err != nil {
		return err
	}
	defer c.Close()
	adm := kadm.NewClient(c)
	if err := recreateTopics(ctx, adm, []fx.TopicSpec{{Name: fx.TopicSecure, Partitions: 3, RF: 1}}); err != nil {
		return err
	}
	p, err := newProducers(scramClient)
	if err != nil {
		return err
	}
	defer p.close()
	if err := p.produce(ctx, fx.TopicSecure, gen(fx.CountSecure, fx.SecureMsg)); err != nil {
		return err
	}
	// reader: READ + DESCRIBE on the topic only. No group ACL, no cluster ACL.
	acl := kadm.NewACLs().
		Allow("User:" + fx.ScramReaderUser).AllowHosts("*").
		Topics(fx.TopicSecure).
		Operations(kadm.OpRead, kadm.OpDescribe).
		ResourcePatternType(kadm.ACLPatternLiteral)
	res, err := adm.CreateACLs(ctx, acl)
	if err != nil {
		return fmt.Errorf("create acls: %w", err)
	}
	for _, r := range res {
		if r.Err != nil {
			return fmt.Errorf("create acl: %w", r.Err)
		}
	}
	log.Printf("scram: %d msgs -> %s, ACLs for %s", fx.CountSecure, fx.TopicSecure, fx.ScramReaderUser)
	return nil
}

func seedTLS(ctx context.Context) error {
	c, err := mtlsClient()
	if err != nil {
		return err
	}
	defer c.Close()
	adm := kadm.NewClient(c)
	if err := recreateTopics(ctx, adm, []fx.TopicSpec{{Name: fx.TopicTLS, Partitions: 1, RF: 1}}); err != nil {
		return err
	}
	p, err := newProducers(mtlsClient)
	if err != nil {
		return err
	}
	defer p.close()
	if err := p.produce(ctx, fx.TopicTLS, gen(fx.CountTLS, fx.TLSMsg)); err != nil {
		return err
	}
	log.Printf("tls: %d msgs -> %s", fx.CountTLS, fx.TopicTLS)
	return nil
}
