# kafkalet — end-to-end test report

Branch `e2e-testing`, tested 2026-12-07 on macOS (Darwin 27.2, arm64), Docker Desktop,
Go 1.27.4 (system) / 1.25.5 (Wails builds), Node 22, Wails v2.13.0, Apache Kafka 3.9.1 (KRaft),
Confluent Schema Registry 7.7.1. Everything ran against local Docker clusters created in
`e2e/docker-compose.yml`, bound to 127.0.0.1. No remote or production broker was contacted.
The only outbound call was the app's own update check to `api.github.com` at startup.

## Verdict: **Yes, with caveats**

- **Safe for daily use as a read-mostly viewer.** That covers browsing topics, observing and
  decoding messages (including Avro), seeking by time, and checking consumer-group lag.
- **Observer mode is safe.** The most important property holds: observer mode never created
  a consumer group and never wrote to `__consumer_offsets`, in the backend suite and through
  the UI. Consumer mode commits only when the user clicks Commit.
- **Connects reliably.** Plain, SCRAM, TLS (CA, JKS and PKCS12 truststores) and mTLS all
  connect, give clear errors and never hang.
- **Survives failures.** A broker killed mid-stream lost no messages.
- **Fast enough.** Performance is fine for normal clusters.

**Fixed on this branch since the first report** (separate commits, see
[App source changes](#app-source-changes)). Each fix is verified by its e2e test against the
broker:

1. **Changing topic configs.** Broker rejections are now reported (B2).
2. **Editing a broker's connection.** Admin calls now go to the new cluster (B3).
3. **Truststore passwords.** They stay in the keychain only. Plaintext passwords from older
   versions are migrated out of `profiles.json` on start (B4).
4. **Health checks.** Offline partitions are counted and shown (B5).
5. **Producing to compacted/Debezium topics.** Empty key = null key, and a tombstone checkbox
   produces a null value (B12).

**Still open; don't rely on these yet:**

- **Search.** It never says it has finished, ignores the result limit and cannot see Avro
  content (B8–B10).
- **Silent stream failures.** An observer on a dead broker, a consumer without a group ACL,
  or a broker outage gives no error in the UI (B11).
- **Binary values with a Schema Registry configured.** Values starting with `0x00` are
  replaced by an error string (B13).
- **Secrets left behind.** Deleting a profile or broker leaves secrets in the keychain (B7).

## How the app is structured

- `main.go` starts a Wails v2 app and binds one `App` struct (`app.go`, about 70 thin RPC
  methods). The frontend calls these over Wails IPC; the backend pushes events back.
- `internal/profile`: `profiles.json` store (profiles → brokers → named credentials). Secrets
  go to the OS keychain (go-keyring), with a silent fallback to an AES file `secrets.enc`.
- `internal/broker`: franz-go client factory (SASL/TLS), a client pool (2-min idle TTL), a
  `MetaCache` (topics 30s, cluster info 60s, stats 15s), kadm admin operations, a one-shot
  producer and a rate watcher.
- `internal/stream`:
  - observer = direct partition consumption with no group;
  - consumer = group with auto-commit disabled, committing only on explicit Commit.
  - Every record is emitted as a Wails event `stream:<id>`.
- `internal/search`: bounded topic scan (`search:match`/`search:progress` events).
- `internal/schema`: Confluent SR client with an LRU cache and goavro decoding.
- `internal/tlsutil`: converts JKS/PKCS12 to PEM via `keytool`/`openssl`.
- Frontend: React + zustand, feature-sliced. The message list is virtualized with a
  10,000-message buffer and RAF batching; it subscribes only to the active session. CSV/JSON
  export is done in TypeScript and saved through a native dialog (`SaveTextFile`).

## Reproduce

```bash
e2e/scripts/up.sh && e2e/scripts/seed.sh                 # 6 containers healthy in ~19 s, seed ~4 s
e2e/scripts/run-backend-tests.sh                          # backend suite (sandbox HOME, real keychain, cleaned after)
KEYCHAIN=none e2e/scripts/run-backend-tests.sh -run 'TestE2E_Credentials|TestE2E_SecretFileStore'
node e2e/ui/export-check.mjs && python3 -I e2e/ui/verify-export.py
e2e/scripts/ui-dev.sh &   (cd e2e/ui && npm i && npx playwright test app.spec.ts)   # UI
go run ./e2e/perf/manytopics -n 520 && KAFKALET_E2E_PERF=1 e2e/scripts/run-backend-tests.sh -run TestE2E_Perf
(cd e2e/ui && KAFKALET_UI_PERF=1 npx playwright test perf.spec.ts); python3 -I e2e/perf/coldstart.py 5
go run ./e2e/perf/manytopics -delete; e2e/scripts/ui-cleanup.sh; e2e/scripts/down.sh
```

### Layout

| Path | Contents |
|---|---|
| `docker-compose.yml`, `config/` | `plain` (3 KRaft brokers + SR), `scram` (SASL_PLAINTEXT SCRAM-SHA-512 + ACLs), `tls` (SSL :39092, mTLS :39093) |
| `certs/gen-certs.sh` | CA, rogue CA, broker/client/rogue-client certs, PKCS12 + JKS truststores (`certs/out/`, git-ignored) |
| `fixtures/`, `seed/` | Deterministic topics/messages (JSON, string, binary/non-UTF-8, Avro + bad schema id, 60k load, compacted, sparse, hourly timestamps), group `e2e.lagging` with lag 100, SCRAM ACLs |
| `backend/*_test.go` | Integration tests, build tag `e2e`, overlaid into package `main` with `go test -overlay`. They call the real bound `App` methods; ground truth comes from `kafka-*.sh` in the containers and an independent franz-go reader. |
| `ui/` | Playwright 1.48.2 against the `wails dev` URL (`app.spec.ts`, `perf.spec.ts`); export check (`export-check.mjs` runs the app's own `exportMessages.ts`, verified with Python's `csv`) |
| `perf/` | Cold start/idle memory of the built `.app` (`coldstart.py`, `winprobe.swift`), `manytopics` |
| `results/` | All logs and JSON results. `screenshots/`: UI screenshots |

## Test results

Totals (counts include subtests):

- **Backend, first run** (before fixes): 57 pass, 21 fail, 1 skipped (`results/backend-tests.log`).
- **Backend, after the B2/B3/B4/B5/B12 fixes:** 62 pass, 17 fail, 3 skipped
  (`results/backend-tests-after-fixes.log`). The skips are the perf tests and the
  `KEYCHAIN=none` test. No test regressed; every remaining failure is an open bug.
- **Export:** pass.
- **No-keychain run:** 2 fail, both expected bugs.
- **UI** (re-run after the fixes, incl. a new tombstone check): 11 pass, 1 skipped.
- **Perf:** 5 pass.

Every failure is an app bug listed below. None is a test flake. Rows marked **FIXED** failed
in the first run and pass after the fix.

| Feature | Result | Notes |
|---|---|---|
| **Build & static** | | |
| `wails build` with Go 1.27.4 | BLOCKED (env) | Wails CLI v2.13 package loader: `internal error: package "fmt" without types`. Workaround: `GOTOOLCHAIN=go1.25.5` |
| `wails build` at HEAD (macOS/Linux) | FAIL → fixed | B1. The app does not compile; fixed in a separate commit `c3d5222` |
| Build size / time | PASS | `kafkalet.app` 15 MB (binary 14.9 MB; README says ~15 MB). 210 s cold (incl. npm install), 7–14 s warm. No Go warnings; npm deprecation warnings only |
| `go test ./...` | PASS (vacuous) | The repo has **no tests**. 0% coverage |
| `npm run lint` | FAIL | No ESLint config in the repo (`results/frontend-lint.log`) |
| `tsc --noEmit` | PASS | |
| `gofmt -l` | 11 files | Cosmetic |
| **Connect** | | |
| Plain (3 seeds, single seed) | PASS | |
| SCRAM-SHA-512 right credentials | PASS | |
| SCRAM wrong password / unknown user / SCRAM-256 / no auth against SASL port | PASS | Clear errors in about 330 ms. Prefix is misleading (B20) |
| TLS: CA file, PKCS12 truststore, JKS truststore, insecure-skip | PASS | |
| TLS: wrong CA, system roots, missing CA file, wrong truststore password, TLS against plaintext port | PASS | Clear errors, bounded time |
| mTLS: ok / no client cert / cert from rogue CA | PASS | |
| Unreachable: refused / DNS / blackhole | PASS | Blackhole bounded at 10 s; nothing hangs |
| Unreachable: ListTopics, GetClusterInfo/Stats, ListAllConsumerGroups, Produce | PASS | ≤15 s each |
| Unreachable: StartObserver | FAIL | B11. Returns a session, then silence forever |
| Saved profiles reconnect (fresh App, same config) | PASS | |
| **Cluster** | | |
| Cluster info and stats vs CLI | FAIL (minor) | Topics and partitions match. "Controller" is a random broker, not the KRaft quorum leader (B19) |
| One broker stopped: stats vs CLI | **FIXED** (B5) | Was: offline 0 vs CLI 2, total 30 vs 32. Now offline 2, URP 26, total 32 (all = CLI). Topic detail shows the offline partitions with leader -1 |
| One broker stopped: observer on 60k topic | PASS | 60,000/60,000 unique, 0 duplicates |
| Broker SIGKILLed mid-stream (backend) | PASS | 9,138/9,138 acked messages observed; longest stall 7.4 s |
| Broker count after a stop | PASS | Drops to 2 once the controller fences the broker (8.6 s; `broker.session.timeout.ms` = 9 s). Not an app bug |
| **Topics** | | |
| List vs `kafka-topics.sh` (incl. 60k message count) | PASS | |
| Create 5p/RF2 → CLI | PASS | |
| Alter configs (valid) → `kafka-configs.sh` | PASS | |
| Alter configs (invalid value / unknown key) | **FIXED** (B2) | Was: success, nothing changed. Now e.g. `INVALID_CONFIG: … Unknown topic config name: no.such.config` |
| Create errors (duplicate, RF > brokers, bad name), delete missing | PASS | Clear messages |
| Delete → CLI | PASS | |
| Topic created outside the app shows after refresh | PASS | Within the KRaft propagation delay |
| Edit broker address → subsequent calls | **FIXED** (B3) | Was: still talked to the old cluster. Now the new one |
| Topic config `ReadOnly`/`IsDefault` | NOTE | B21 |
| **Produce** | | |
| Exact key/value/headers/partition bytes (UTF-8, emoji, JSON) | PASS | Verified with an independent reader |
| Empty key → null key | **FIXED** (B12) | Was: zero-length key, 24/24 in partition 3. Now null; spread over all 6 partitions |
| Tombstone (null value) | **FIXED** (B12) | `NullValue` / "Tombstone" checkbox produces a null value (backend + UI, verified with the console consumer). An empty value without it stays a 0-byte value |
| Errors: missing topic, partition out of range | PASS | `UNKNOWN_TOPIC_OR_PARTITION` in about 1 s |
| **Observer / consumer** | | |
| **Observer creates no group and commits nothing** | **PASS** | Group list unchanged, `__consumer_offsets` end offset unchanged (backend + UI) |
| Observer works without any group ACL (SCRAM reader) | PASS | |
| Consumer mode without group ACL | FAIL | B11. Silent: no messages, no error event |
| Consumer commits only on Commit | PASS | Nothing committed after 6 s. Commit = log-end offsets; restart doesn't redeliver; leaves the group promptly |
| Consumer stopped without Commit | PASS | No offsets written |
| Seek to timestamp: middle, between messages, before first, after last, multi-partition | PASS | |
| Regex / substring filter (UI) | PASS | 67/200 "purchase" |
| **Decoding** | | |
| Binary / non-UTF-8 without SR | PASS | Base64, losslessly recoverable |
| Binary with SR configured | FAIL | B13. 10/50 values starting with `0x00` replaced by an error string |
| Avro via SR (100 records + unknown schema id) | PASS | Union rendered as `{"string":…}`, timestamp-millis as a number; bad id gives a readable error |
| Tombstone vs empty value, null vs empty key | FAIL (low) | B18. Indistinguishable |
| **Search** | | |
| Regex key, substring value, key+value, 60k regex, sparse partitions | FAIL | B8. Correct matches, but **Done is never reported** |
| Timestamp window | PASS | |
| MaxResults = 5 | FAIL | B9. 19,952 results |
| Avro value content | FAIL | B10. 0/100 |
| Invalid regex | PASS | Clear error |
| **Export** | | |
| JSON (5 datasets incl. Avro, binary, CSV-hostile text) | PASS | Round-trips exactly |
| CSV (RFC 4180 parse with Python `csv`) | PASS | Rows and columns exact; quotes, commas, newlines, unicode fine |
| `SaveTextFile` byte-exact; cancelled dialog is a no-op | PASS | |
| CSV formula injection | FINDING | B16. `=HYPERLINK(…)` written unescaped |
| Decoded key in CSV | FINDING | B17 |
| **Consumer groups** | | |
| Lag vs `kafka-consumer-groups.sh` (total 100, per partition), state | PASS | Backend + UI |
| Members (clientId, host, topics) | PASS | |
| Reset inactive group: earliest / latest / timestamp / after-last | PASS | Other topics untouched; invalid value gives a clear error |
| Reset active group | PASS (rejected) | The broker refuses, but the message is `UNKNOWN_MEMBER_ID…` (B20) |
| Delete inactive / active group | PASS | Active gives `NON_EMPTY_GROUP` |
| Non-existent group detail | NOTE | Returns `State: Dead`, no error |
| **Credentials** | | |
| SASL + SR passwords in the keychain only | PASS | Checked with `security find-generic-password` |
| Truststore passwords | **FIXED** (B4) | Was: plaintext in `profiles.json` and in a no-secrets export. Now keychain only |
| Legacy plaintext truststore passwords in `profiles.json` | PASS (new) | Moved to the keychain on load and removed from the file; the migrated TLS broker still connects |
| `ExportSettings(includeSecrets=true)` | PASS (by design) | Plaintext, file mode 0600 |
| DeleteProfile / DeleteBroker remove secrets | FAIL | B7. Named-credential and truststore secrets left in the keychain |
| Keychain unavailable → `secrets.enc` | FAIL | B6. Decrypted using only world-readable machine data |
| Secrets in logs (all test logs + config dirs grepped for unique markers) | PASS | 0 hits |
| **Resources** | | |
| Goroutines after stopping 10 observers, 3 consumers, 3 searches (×3 rounds) | PASS | 6 → 188 → 6 |
| **UI (Playwright via `wails dev`)** — screenshots in `screenshots/` | | |
| Add profile + plain broker, Test Connection | PASS | 01–02 |
| Unreachable broker shows an error | PASS | 03, `broker unreachable: … connection refused` |
| Second profile with a SCRAM broker; switch profiles (popover + ⌘K) | PASS | 04–05. Brokers scoped per profile |
| Browse topics = CLI list; filter | PASS | 06–07 |
| Create topic (4p/RF2 → CLI) | PASS + FINDING | 08/08b. B14: list stale after create/delete |
| Produce key/value/header/unicode → console consumer | PASS | 09 |
| Produce tombstone from the dialog → console consumer shows null | PASS | 09b (after the B12 fix) |
| Observe from beginning (200), filter (67/200), no group / no commits | PASS | 10–11 |
| Export | SKIPPED | Native macOS save sheet can't be driven from the browser. Menu verified (11b); content verified by `export-check.mjs` |
| Consumer-group lag (100, per partition = CLI), members | PASS | 12 |
| Delete topic → CLI | PASS | 13/13b |

## Bugs

Severity: **Critical** = unusable / data loss. **High** = wrong result an operator would act on.
**Medium** = feature broken, with a workaround. **Low** = cosmetic or UX.
Repro tests are in `e2e/backend/` (prefix `TestE2E_`).

| # | Sev | Summary | Repro | Expected | Actual | Suspected location |
|---|---|---|---|---|---|---|
| B1 | Critical (fixed) | Build broken on macOS/Linux | `wails build` | Builds | `cmd.SysProcAttr.HideWindow undefined` (Windows-only field, added in af46cb9) | `internal/tlsutil/tls_jks.go` `hideConsoleWindow`. **Fixed in `c3d5222`** (moved into `hide_windows.go` / `hide_other.go`) |
| B2 | High — **fixed `bf2c6aa`** | Topic config change reports success when the broker rejects it | `Topics_CreateAlterDelete`: `AlterTopicConfig(retention.ms="abc")` or an unknown key | Error shown | `nil`; config unchanged (`kafka-configs.sh`) | `internal/broker/meta.go` `AlterTopicConfig`: `_, alterErr := resp.On(topic, nil)` ignores the per-resource `Err` |
| B3 | High — **fixed `17aa5b6`** | Editing a broker keeps using the old connection | `Topics_UpdateBrokerTakesEffect`: point the broker at another cluster, refresh | New cluster | Admin calls (topics, groups, delete!) still go to the old cluster. UI polling keeps the pooled client alive indefinitely. Streams use the new config, so the app is split-brain | `app.go` `UpdateBroker` only calls `evictRegistry`. Needs `a.pool.Evict(brokerID)` + `a.metaCache.InvalidateBroker`. Same for `SetNamedCredentialPassword`/`SwitchBrokerCredential` |
| B4 | High — **fixed `17aa5b6`** | Truststore passwords stored in plaintext | `Credentials_NoPlaintextSecrets`; grep `profiles.json` | Keychain only (README: "never written to disk") | Broker and SR truststore passwords in `profiles.json` and in `ExportSettings(includeSecrets=false)` | `profile.TLSConfig.TruststorePassword` has JSON tag `truststorePassword`. `BrokerFormDialog.tsx` sends it; `AddBroker`/`UpdateBroker`/`ExportSettings` in `app.go` don't clear it. Use `json:"-"` or strip before save |
| B5 | High — **fixed `21d30d1`** | Offline partitions invisible | `Cluster_BrokerDown`: stop a broker hosting RF1 partitions | Offline = 2 | Offline = 0, and those partitions disappear from totals (30 vs 32) | `internal/broker/meta.go` `GetClusterStats`/`GetTopicMetadata`: `if p.Err != nil { continue }` skips exactly the `LEADER_NOT_AVAILABLE` partitions. Count them as offline |
| B6 | Medium | File-store fallback is not real protection | `KEYCHAIN=none … -run TestE2E_SecretFileStore` | Secrets protected, or a visible warning | `secrets.enc` decrypted by another process using only world-readable machine data. Fallback is silent (one WARN log line) | `internal/profile/secret_store.go` `deriveKey`/`machineID`. Tell the user and/or require a passphrase |
| B7 | Medium | Deleting a profile/broker leaves secrets in the keychain | `Credentials_NoPlaintextSecrets` (orphans), `Credentials_DeleteBrokerCleansKeychain` | All secrets removed | Named-credential, truststore and SR-truststore entries remain | `app.go` `DeleteProfile` (only `DeletePassword` + `DeleteSchemaRegistryPassword`), `DeleteBroker` (no named credentials) |
| B8 | Medium | Search never finishes | `TestE2E_Search` (7 of 8 cases) | `Done` after reaching end offsets | Spinner forever. A partition is marked done only when a record with offset ≥ end arrives; empty partitions and partitions whose last offset is end−1 never are | `internal/search/search.go` scan loop: compare against `end-1` and pre-mark empty partitions |
| B9 | Medium | MaxResults ignored | Search `payload` with MaxResults 5 on 60k | 5 | 19,952 | `search.go`: limit checked only after a whole fetch batch |
| B10 | Medium | Search can't find Avro content | Search `customer-0` on `e2e.avro` with SR | 100 | 0 | `search.go` matches raw bytes (base64 for non-UTF-8) and never decodes |
| B11 | Medium | Stream failures are silent | `Connect_UnreachableNeverHangs/StartObserver`; consumer without group ACL; UI broker kill | Error event / toast | Session returned, no messages, no error. Errors go only to `slog`. During a broker outage the UI shows nothing for 8 s | `internal/stream/observer.go`, `consumer.go` `pollLoop`: emit `fetch.Errors()` as an error event |
| B12 | Medium — **fixed `f853f06`** | Can't produce null keys or tombstones | `Produce_EmptyKeyIsNull`, `Produce_Tombstone` | Empty key → null (round-robin); empty value or a checkbox → tombstone | `Key: []byte("")` gives all keyless records one partition; never a tombstone. Bad for compacted/Debezium topics | `internal/broker/producer.go` `ProduceMessage`; `ProduceDialog.tsx` (add "null key" / "tombstone" toggles) |
| B13 | Medium | With SR configured, non-Avro binary is destroyed | `Decode_BinaryNonUTF8/with-registry` | Fall back to raw bytes when the schema id is unknown | 10/50 values become `[avro decode error…]`; original bytes unrecoverable. Keys: hex with SR, base64 without, no encoding flag | `internal/stream/manager.go` `buildDecode` |
| B14 | Medium | Topic list stale after create/delete | UI `create topic` / `delete topic` | List updates | In every full UI run the new topic was missing, or the deleted one still listed (stats bar says "Topics: 9" while 10 are listed) until a manual refresh / 30 s TTL. The list is re-fetched immediately after the admin call, before the answering broker has applied the KRaft metadata change, and is then cached | `app.go` `CreateTopic`/`DeleteTopic` + `TopicsTab.tsx` `handleTopicCreated`/`Deleted`: retry until the topic is (not) present, or patch the list locally |
| B15 | Medium | Messages silently dropped beyond 10,000 | Observe the 60k topic | README: "50 000+ messages" | UI shows `(10,000)` with no hint that 50,000 were dropped; export only covers the buffer | `frontend/src/entities/session/model/store.ts` `MAX_MESSAGES = 10_000` |
| B16 | Low | CSV formula injection | `verify-export.py` | Cells starting with `= + - @` escaped | Written verbatim (`=HYPERLINK(…)` executes in Excel/Sheets) | `frontend/src/shared/lib/exportMessages.ts` |
| B17 | Low | Decoded key not exported to CSV | `verify-export.py` | | Only the raw key | `exportMessages.ts` |
| B18 | Low | Null vs empty indistinguishable | `Decode_TombstoneVsEmpty` | Flag | `""` for both key and value | `internal/stream` `KafkaMessage` |
| B19 | Low | "Controller" wrong under KRaft | `Cluster_InfoMatchesBroker` | Quorum leader | Whatever broker answered metadata | `internal/broker/meta.go` cluster info (use `DescribeQuorum`) |
| B20 | Low | Misleading error text | Connect / Groups tests (`ERRMSG[…]` lines) | | Auth failures prefixed `broker unreachable:`. Produce to a dead broker: `context deadline exceeded`. Reset on an active group: `UNKNOWN_MEMBER_ID` (should say "group has active members") | `app.go` error wrapping; `ResetConsumerGroup` |
| B21 | Low | Topic config flags | `Topics_CreateAlterDelete` | | `ReadOnly` hard-coded false; `IsDefault` only for `DEFAULT_CONFIG` source | `internal/broker/meta.go` `GetTopicConfig` |
| B22 | Low | Topic list not virtualized | UI perf, 529 topics | | 69.5k DOM nodes, +70 MB JS heap; fine at 500, will degrade at thousands | `widgets/broker-dashboard/ui/TopicsTab.tsx` |
| B23 | Low | Truststore handling leaks | Code + `$TMPDIR` | | A temp PEM dir is created on every TLS client build and never removed (6 left after the suite). The truststore password is on the `keytool`/`openssl` argv, visible in `ps` | `internal/tlsutil/tls_jks.go`, `internal/broker/factory.go` `buildTLS` |
| B24 | Low | Repo hygiene | Phase 1 | | 0 tests, broken lint script, 11 un-gofmt'd files, no CI build on macOS/Linux (which is how B1 shipped) | — |

## Performance

Built app = `build/bin/kafkalet.app`. Backend = bound `App` methods in-process. UI = the
`wails dev` URL in headless Chromium with the real Go backend. Production renders in WKWebView,
so UI numbers are indicative.

| Metric | Result |
|---|---|
| Cold start → first window (built app, 5 runs × 2 scenarios) | Median **0.35–0.44 s** (range 0.29–2.3 s; 1 of 10 runs had no window detected within 30 s) |
| Idle memory after 15 s (built app) | Go process **31 MB** footprint / 82 MB RSS, plus WebKit processes **~77 MB** footprint → **~110 MB total** |
| List 529 topics (backend) | Uncached **16 ms** median (10–25 ms), cached < 1 µs; cluster stats 9 ms |
| List 529 topics (UI) | Click broker → all rows rendered **0.41 s**; filter keystroke → result **40 ms**; refresh **0.2 s** |
| Stream 60k (backend, incl. JSON encoding per event) | All 60,000 in **118 ms** (~510k msg/s, 20 MB JSON); RSS 21 → 63 MB peak |
| Stream 60k (UI) | First row **3.1 s** after Start (event flood over IPC); count settles at the 10,000 cap after **3.7 s**. Go RSS 64 → 125 MB peak → 111 MB. JS heap 64 MB after |
| UI responsiveness while ingesting 60k | Click → popover open **0.6 s**. Max frame gap 33 ms, 0 long tasks. Scrolling the 10k list: max frame gap 17 ms |
| Broker SIGKILL mid-stream, backend (producer at full speed) | No loss (9,138/9,138), max stall **7.4 s** |
| Broker SIGKILL mid-stream, UI (200 msg/s, acks=all; killed at 10 s, restarted at 30 s) | No loss (8,000 = log end), max UI stall **8.1 s**, **no toast or indicator shown** (B11) |
| Goroutines across 16 sessions × 3 rounds | 6 → 188 → 6, no leak |

Not measured on the built binary: memory while streaming 60k inside the native WKWebView
window. Driving the native window needs macOS Accessibility/Automation permission, which I
did not request. The Go-side numbers above are from the same code; the renderer numbers are
from Chromium.

## Backend review (Phase 6)

Verified by tests:

- **No unintended writes.** Observer mode never joins a group or commits. Consumer mode has
  auto-commit disabled and commits only through `Commit`. The only writes (`ResetConsumerGroup`,
  `AlterTopicConfig`, create/delete topic/group, produce) are explicit user actions.
- **No hangs.** Every bound call against an unreachable cluster returns within ≤15 s;
  blackholed connections time out at 10 s.
- **No goroutine leaks.** Goroutines return to baseline after stopping observers, consumers
  and searches.

From reading the code (not all exercised):

- **Lifecycle**
  - `shutdown()` (`app.go:93`) stops searches and rate watchers and closes the pool, but
    never calls `streamMgr.StopAll()`. Consumers in a group don't leave cleanly on quit; the
    broker waits for the session timeout.
  - `stream.Manager.Stop` (`internal/stream/manager.go:196`) deletes the session but never
    prunes `brokerSessions`, so that map grows for the life of the app.
- **Context and errors**
  - Stream poll loops log fetch errors and keep going, which causes B11.
  - Per-resource errors from kadm responses are ignored in `AlterTopicConfig` (B2) and
    partition errors in stats (B5). Other admin calls check them.
- **Consumer commit semantics.** `Commit` commits everything fetched and marked by the
  backend, not what the UI shows. The UI caps at 10k, and background tabs don't subscribe,
  so "Committed (N msgs)" can commit far more than N and more than the user saw. This is a
  footgun on production groups.
- **Throughput design**
  - One Wails event per message with no batching. The backend is fast (510k msg/s); the cost
    lands on IPC and the renderer (3 s to first row for 60k).
  - `ProduceMessage` builds a fresh client (idempotent producer, full handshake) per message.
    That's fine for manual produce but slow; it could use the pool.
  - `ListAllConsumerGroups` does one `FetchOffsets` per group (N+1).
- **Caching and polling**
  - The pool and MetaCache are not invalidated when connection settings or credentials
    change (B3).
  - The UI polls stats every 15–30 s, so pooled clients never reach the 2-min idle TTL.
- **Defaults.** `InsecureSkipVerify` is opt-in, good. The update check calls `api.github.com`
  on every start, with no opt-out. There is no per-profile read-only mode.
- **Secrets.** See B4, B6, B7 and B23.

## Missing features for a Kafka / Debezium operator

Effort assumes someone familiar with the codebase. All features follow the existing pattern:

- a Go package under `internal/`;
- thin `App` methods in `app.go` (regenerating `frontend/wailsjs`);
- config in `internal/profile/model.go`;
- a feature slice in `frontend/src/features/*` plus a dashboard tab in
  `frontend/src/widgets/broker-dashboard/ui/`.

| Feature | Effort | Files that would change |
|---|---|---|
| **Kafka Connect: config per broker** (Connect URLs, basic auth/TLS, password in keychain) | 0.5–1 d | `internal/profile/model.go` (`ConnectClusters []ConnectConfig`), `keychain.go`, `BrokerFormDialog.tsx`/`ConnectionFields.tsx` |
| **Connect: list connectors + status** (`GET /connectors?expand=status&expand=info`, worker ids, task traces) | 1.5–2 d | new `internal/connect/client.go`, `app.go` (`ListConnectors`, `GetConnectorStatus`), new `widgets/broker-dashboard/ui/ConnectTab.tsx`, `entities/connector/` |
| **Connect: restart connector / task** (`POST …/restart?includeTasks&onlyFailed`, `…/tasks/{id}/restart`) | 0.5 d | `internal/connect`, `app.go`, `features/connector-actions/` |
| **Connect: pause / resume / stop** (`PUT …/pause`, `…/resume`, `…/stop` on 3.5+) | 0.5 d | same as above |
| **Connect: view / edit config** (`GET/PUT …/config`, `PUT /connector-plugins/{class}/config/validate` before save, redact `*.password`) | 2 d | `internal/connect`, `app.go`, `features/connector-config/ConnectorConfigDialog.tsx` (JSON editor + validation errors) |
| Connect: offsets view/reset (Debezium source offsets, KIP-875 `GET/PATCH/DELETE …/offsets`, 3.6+) | 1 d | `internal/connect`, `app.go`, `ConnectTab.tsx` |
| **ACLs: list / filter** (`kadm.DescribeACLs`) | 1–1.5 d | new `internal/broker/acl.go`, `app.go`, new `widgets/broker-dashboard/ui/AclsTab.tsx` |
| **ACLs: create / delete** (`CreateACLs`/`DeleteACLs`, with confirm and preview of matched bindings) | 1.5 d | `internal/broker/acl.go`, `app.go`, `features/acl-edit/` |
| Read-only / "production" profile flag that disables every write action | 1 d | `profile/model.go`, guard in each write method in `app.go`, UI badges/disabled buttons |
| Create topic with configs (cleanup.policy, retention, min.insync) | 0.5 d | `internal/broker/meta.go` `CreateTopicRequest`, `CreateTopicDialog.tsx` |
| Group offset reset per partition / to offset / shift-by / dry-run preview | 1.5 d | `internal/broker/meta.go` `ResetConsumerGroup`, `ConsumerGroupsTab.tsx` |
| Export a whole topic / range to file from Go (beyond the 10k buffer, B15) | 1–1.5 d | new `internal/export`, `app.go`, `StreamPane.tsx` |
| Schema Registry browser (subjects, versions, compatibility) | 2 d | `internal/schema` (list/get), `app.go`, new `SchemasTab.tsx` |
| Protobuf / JSON-Schema SR decoding (Debezium often uses JSON or Avro, others Protobuf) | 2–3 d | `internal/schema`, `internal/stream/manager.go` `buildDecode` |
| Partition reassignment / preferred-leader election | 2 d | `internal/broker/meta.go` (`AlterPartitionAssignments`, `ElectLeaders`), `TopicInfoDialog.tsx` |
| Broker / topic dynamic config view and edit (cluster-wide) | 1 d | `internal/broker/meta.go`, `ClusterInfoDialog.tsx` |

## App source changes

Each fix is its own commit and touches only app source, so it can be cherry-picked onto
`main` without the `e2e/` directory.

- **`c3d5222` fix(tlsutil): restore macOS/Linux build by moving HideWindow into a Windows-only
  file (B1).** Removes `hideConsoleWindow` from `internal/tlsutil/tls_jks.go`. Adds
  `internal/tlsutil/hide_windows.go` (`//go:build windows`) and `hide_other.go`
  (`//go:build !windows`, no-op). Behaviour on Windows is unchanged.
- **`bf2c6aa` fix(broker): report broker errors from AlterTopicConfig (B2).**
  `internal/broker/meta.go`.
- **`21d30d1` fix(broker): count offline partitions instead of skipping them (B5).**
  - `meta.go`: `GetClusterStats` and `GetTopicMetadata` count/keep partitions with errors.
    `PartitionMetadata` gains `error`; leader is -1 when offline.
  - `TopicInfoDialog.tsx` shows "offline".
  - `wailsjs` models updated.
- **`f853f06` fix(produce): send empty key as null, add tombstone (B12).**
  - `producer.go`: nil key for an empty key; new `ProduceRequest.NullValue`.
  - `ProduceDialog.tsx`: "Tombstone (null value)" checkbox; the value field is not required
    when it is set.
  - `wailsjs` models updated.
- **`17aa5b6` fix(profile,app): keep truststore passwords out of profiles.json; drop stale
  clients on broker edits (B4, B3).** One commit, because both change `UpdateBroker`.
  - `internal/profile/store.go`: scrubs TLS/SR truststore passwords on every save and
    migrates plaintext ones written by older versions into the keychain on load.
  - `app.go` `AddBroker`/`UpdateBroker`: store an inline password in the keychain.
  - `app.go` `ExportSettings`/`ImportSettings`: no-secrets exports clear the nested
    passwords; import accepts old exports.
  - New `connectionSettingsChanged`: evicts pooled clients, the metadata cache and the SR
    client, and restarts a running rate watcher. Called from `UpdateBroker` and from every
    secret setter.
  - Behaviour note: stream sessions already running keep the connection they were started
    with.

Everything else is under `e2e/`.

## Blocked / skipped, and why

- **Go 1.27 + Wails CLI v2.13.** The Wails CLI can't load packages with Go 1.27, so every
  Wails build/dev used `GOTOOLCHAIN=go1.25.5`.
- **npm.** Your `~/.npmrc` points at a private registry. The first build failed with E401
  until the token was refreshed. The Playwright lockfile is git-ignored because it records
  that registry's URLs.
- **UI export.** It opens a native save sheet that Playwright can't drive. The content is
  verified with the app's own export code instead (`export-check.mjs` + `verify-export.py`).
- **Native-window streaming memory.** Measuring it needs Accessibility permission (see
  Performance).
- **Event-emitting methods untestable in the backend harness.** `SwitchProfile`,
  `ImportSettings`, `SwitchBrokerCredential` and `StartRateWatcher` call
  `runtime.EventsEmit`, which can't be faked outside Wails. Profile switching is covered by
  the UI suite.

## Cleanup

- `e2e/scripts/down.sh` removes only the `kafkalet-e2e` compose project and its volumes.
- Keychain entries created by the backend suite are deleted in `TestMain`. Those from the UI
  runs are deleted by `e2e/scripts/ui-cleanup.sh`. After the last run
  `security find-generic-password -s kafkalet` finds nothing.
- The 520 perf topics have been deleted.
- `e2e/results/tmp/` holds the sandbox HOMEs and is git-ignored.
