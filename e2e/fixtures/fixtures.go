// Package fixtures holds the deterministic topology and message content of the
// e2e clusters. The seeder writes exactly this data; the tests assert against it.
package fixtures

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// Endpoints (see e2e/docker-compose.yml). All bound to 127.0.0.1.
const (
	PlainBootstrap1   = "localhost:19092"
	PlainBootstrap2   = "localhost:19093"
	PlainBootstrap3   = "localhost:19094"
	SchemaRegistryURL = "http://localhost:18081"
	ScramBootstrap    = "localhost:29092"
	TLSBootstrap      = "localhost:39092" // server-auth TLS only
	MTLSBootstrap     = "localhost:39093" // client cert required

	ScramAdminUser   = "admin"
	ScramAdminPass   = "admin-secret"
	ScramReaderUser  = "reader"
	ScramReaderPass  = "reader-secret"
	TruststorePass   = "changeit"
	ContainerKafka1  = "kafkalet-e2e-kafka1"
	ContainerKafka2  = "kafkalet-e2e-kafka2"
	ContainerKafka3  = "kafkalet-e2e-kafka3"
	ContainerScram   = "kafkalet-e2e-kafka-scram"
	ContainerTLS     = "kafkalet-e2e-kafka-tls"
	InternalListener = "localhost:29092" // PLAINTEXT listener inside each container
)

// PlainBootstraps is the full seed list of the 3-broker cluster.
var PlainBootstraps = []string{PlainBootstrap1, PlainBootstrap2, PlainBootstrap3}

// Topic names on the plain cluster.
const (
	TopicJSON       = "e2e.json"       // 6p RF3, 200 JSON msgs, keys + headers
	TopicString     = "e2e.string"     // 3p RF2, 100 text msgs, some null keys, CSV-hostile chars
	TopicBinary     = "e2e.binary"     // 1p RF1, 50 non-UTF8 msgs, binary keys + headers
	TopicAvro       = "e2e.avro"       // 3p RF3, 100 Avro msgs (Confluent wire format) + 1 bad schema id
	TopicLoad       = "e2e.load"       // 12p RF3, 60 000 msgs
	TopicCompacted  = "e2e.compacted"  // 1p RF3 cleanup.policy=compact, includes a tombstone
	TopicSparse     = "e2e.sparse"     // 4p RF1, data only in partition 0
	TopicTimestamps = "e2e.timestamps" // 1p RF3, 24 msgs one hour apart from TimestampBase

	TopicSecure = "e2e.secure" // scram cluster, 3p, 20 msgs; reader may READ/DESCRIBE it only
	TopicTLS    = "e2e.tls"    // tls cluster, 1p, 10 msgs

	GroupLagging = "e2e.lagging" // inactive group on TopicJSON committed at half of every partition
)

// Message counts.
const (
	CountJSON       = 200
	CountString     = 100
	CountBinary     = 50
	CountAvro       = 100 // valid records; one extra record with an unknown schema id follows
	CountLoad       = 60_000
	CountSparse     = 10
	CountTimestamps = 24
	CountSecure     = 20
	CountTLS        = 10
	LaggingLag      = CountJSON / 2
)

// TimestampBase is the CreateTime of message 0 in TopicTimestamps; message i is +i hours.
var TimestampBase = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// TopicSpec describes a topic the seeder creates.
type TopicSpec struct {
	Name       string
	Partitions int32
	RF         int16
	Configs    map[string]*string
}

func strp(s string) *string { return &s }

// PlainTopics are created on the 3-broker cluster.
var PlainTopics = []TopicSpec{
	{Name: TopicJSON, Partitions: 6, RF: 3},
	{Name: TopicString, Partitions: 3, RF: 2},
	{Name: TopicBinary, Partitions: 1, RF: 1},
	{Name: TopicAvro, Partitions: 3, RF: 3},
	{Name: TopicLoad, Partitions: 12, RF: 3},
	{Name: TopicCompacted, Partitions: 1, RF: 3, Configs: map[string]*string{"cleanup.policy": strp("compact")}},
	{Name: TopicSparse, Partitions: 4, RF: 1},
	// Its records carry 2026-01-01 CreateTimes: without infinite retention the
	// broker deletes them immediately (log start offset jumps to the end).
	{Name: TopicTimestamps, Partitions: 1, RF: 3, Configs: map[string]*string{"retention.ms": strp("-1")}},
}

// Header is a record header used by the fixtures.
type Header struct {
	Key   string
	Value []byte
}

// Msg is one fixture record. A nil Key/Value means a Kafka null.
type Msg struct {
	Key       []byte
	Value     []byte
	Headers   []Header
	Partition int32 // -1 = default partitioner
	Timestamp time.Time
}

// JSONMsg returns message i of TopicJSON.
func JSONMsg(i int) Msg {
	return Msg{
		Key:   []byte(fmt.Sprintf("user-%03d", i)),
		Value: []byte(fmt.Sprintf(`{"id":%d,"user":"user-%03d","event":"%s","amount":%d.%02d,"nested":{"ok":%t}}`, i, i, []string{"login", "purchase", "logout"}[i%3], i*3, i%100, i%2 == 0)),
		Headers: []Header{
			{Key: "trace-id", Value: []byte(fmt.Sprintf("trace-%03d", i))},
			{Key: "source", Value: []byte("seed")},
			{Key: "content-type", Value: []byte("application/json")},
		},
		Partition: -1,
	}
}

// StringMsg returns message i of TopicString. Every third key is null; values
// contain characters that break naive CSV/JSON exporters.
func StringMsg(i int) Msg {
	var key []byte
	if i%3 != 0 {
		key = []byte(fmt.Sprintf("key-%03d", i))
	}
	var v string
	switch i % 5 {
	case 0:
		v = fmt.Sprintf("plain text message %d", i)
	case 1:
		v = fmt.Sprintf("comma, \"quoted\" and\nnewline %d", i)
	case 2:
		v = fmt.Sprintf("unicode ✓ 日本語 émoji 🚀 %d", i)
	case 3:
		v = fmt.Sprintf("=HYPERLINK(\"http://example.invalid\",\"csv-injection-%d\")", i)
	case 4:
		v = fmt.Sprintf("tab\tseparated\tvalue %d", i)
	}
	return Msg{Key: key, Value: []byte(v), Partition: -1}
}

// BinaryMsg returns message i of TopicBinary. Values are invalid UTF-8; every
// fifth value starts with 0x00 (looks like the Confluent magic byte but is NOT Avro).
func BinaryMsg(i int) Msg {
	v := []byte{0xff, 0xfe, 0x00, byte(i), 0x80, 0xc3, 0x28, 0xa0, 0xa1}
	if i%5 == 0 {
		v = append([]byte{0x00, 0x00, 0x00, 0x7f, 0xff}, v...)
	}
	return Msg{
		Key:       []byte{0xde, 0xad, 0xbe, 0xef, byte(i)},
		Value:     v,
		Headers:   []Header{{Key: "bin", Value: []byte{0x01, 0xff, byte(i)}}},
		Partition: 0,
	}
}

// AvroValueSchema is registered under subject "e2e.avro-value".
const AvroValueSchema = `{
  "type": "record", "name": "Order", "namespace": "e2e",
  "fields": [
    {"name": "id", "type": "long"},
    {"name": "customer", "type": "string"},
    {"name": "amount", "type": "double"},
    {"name": "tags", "type": {"type": "array", "items": "string"}},
    {"name": "note", "type": ["null", "string"], "default": null},
    {"name": "created", "type": {"type": "long", "logicalType": "timestamp-millis"}}
  ]
}`

// AvroKeySchema is registered under subject "e2e.avro-key".
const AvroKeySchema = `"string"`

// AvroNative returns the native (goavro) form of Avro record i.
func AvroNative(i int) map[string]any {
	var note any
	if i%2 == 0 {
		note = map[string]any{"string": fmt.Sprintf("note %d", i)}
	}
	return map[string]any{
		"id":       int64(i),
		"customer": fmt.Sprintf("customer-%03d", i),
		"amount":   float64(i) + 0.5,
		"tags":     []any{"e2e", fmt.Sprintf("t%d", i%4)},
		"note":     note,
		"created":  TimestampBase.Add(time.Duration(i) * time.Minute),
	}
}

// AvroKey returns the plain key string of Avro record i (encoded with AvroKeySchema).
func AvroKey(i int) string { return fmt.Sprintf("order-%03d", i) }

// LoadMsg returns message i of TopicLoad (~200 byte JSON).
func LoadMsg(i int) Msg {
	return Msg{
		Key:       []byte(fmt.Sprintf("k-%05d", i)),
		Value:     []byte(fmt.Sprintf(`{"seq":%d,"payload":"%s"}`, i, strings.Repeat("x", 170))),
		Partition: -1,
	}
}

// CompactedMsgs are written in order to TopicCompacted. "a" ends as a tombstone.
func CompactedMsgs() []Msg {
	return []Msg{
		{Key: []byte("a"), Value: []byte("a-v1"), Partition: 0},
		{Key: []byte("b"), Value: []byte("b-v1"), Partition: 0},
		{Key: []byte("a"), Value: nil, Partition: 0}, // tombstone
		{Key: []byte("c"), Value: []byte(""), Partition: 0},
	}
}

// SparseMsg returns message i of TopicSparse (all in partition 0).
func SparseMsg(i int) Msg {
	return Msg{Key: []byte(fmt.Sprintf("s-%d", i)), Value: []byte(fmt.Sprintf("needle-%d", i)), Partition: 0}
}

// TimestampMsg returns message i of TopicTimestamps.
func TimestampMsg(i int) Msg {
	return Msg{
		Key:       []byte(fmt.Sprintf("ts-%02d", i)),
		Value:     []byte(fmt.Sprintf("hour %02d", i)),
		Partition: 0,
		Timestamp: TimestampBase.Add(time.Duration(i) * time.Hour),
	}
}

// SecureMsg / TLSMsg are the small topics on the auth clusters.
func SecureMsg(i int) Msg {
	return Msg{Key: []byte(fmt.Sprintf("sec-%02d", i)), Value: []byte(fmt.Sprintf("secret payload %d", i)), Partition: -1}
}

func TLSMsg(i int) Msg {
	return Msg{Key: []byte(fmt.Sprintf("tls-%02d", i)), Value: []byte(fmt.Sprintf("tls payload %d", i)), Partition: 0}
}

// CertsDir is the absolute path of the generated certificate material.
func CertsDir() string {
	if d := os.Getenv("KAFKALET_E2E_CERTS"); d != "" {
		return d
	}
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "certs", "out")
}

// Cert returns the absolute path of a generated certificate file.
func Cert(name string) string { return filepath.Join(CertsDir(), name) }
