# Stage 4 — Parser and resolver measurements

## Authority

One resolver owns one pair of paths, selection snapshot, reader budget, and payload LRU.
Verify the caller's physical RecordID, seal, original owner and stored span before
admission. Only the model's reconciled token estimate can vary. The key is the physical
ordinal within that resolver. The full-observation counter partitions flights
and cache authority. The single generation writer discards old row choices on
version change, failed observations and poisoning. A full hit carries the unique
candidate ordinal within that immutable generation. There is no second full index.

A compact hit still opens the file, checks path and descriptor identity, reads the
selected frame, checks its digest and provisional EOF delimiter, and compares
the payload with the validated copy. A full hit still checks the compact record,
observed full generation, wire digest of the selected span, both resources at
the end, lifecycle and hint epoch. It can reuse the generation's established
unique selection and the complete typed field decode. Byte changes invalidate
that proof. JSON payload bytes keep the established outer-whitespace trimming.
All returned slices are caller-owned, including those of joined callers.

Growth authenticates the complete old prefix before processing the pending tail
and suffix. Growth can turn one candidate into two. Match failures, unsupported
fallbacks, operational errors, cancelled work and invalid representations do
not create positive entries. An observation failure drops payloads. A transient
metadata or prefix read failure (for example, `syscall.EIO`) fails closed with
`ErrFullSnapshotStale` joined with the underlying error, sets `recheck`, preserves
trusted observation history, and allows fresh prefix authentication on retry on
both growth and same-size recheck paths. Pure cancellation preserves retry
without poisoning. Observable replacement, shrink, digest mismatch, `io.EOF`,
`io.ErrUnexpectedEOF`, disappearance (`os.ErrNotExist`), or incompatible rewrite
still permanently revoke this resolver's authority and require a fresh resolver.
A reset changes the authority epoch. Hints never establish a match. Same-stat
mutations outside reread ranges and writes after validation remain observation
limitations.

Retire the resolver when its owning session ends. Resolver retirement clears
the LRU synchronously. Snapshot cancellation and full hints revoke selection
authority immediately. Invalidated payloads may occupy their bounded space
until the next lookup, stats sample or retirement. In-flight publication checks
owner life, live subscribers, cancellation and epoch. Consumers also check
retirement before returning bytes.

## Bounds and cancellation

Limits.CacheEntries and Limits.CacheBytes apply independently. Zero selects
64 entries and 2 MiB, a negative value disables retention, and positive values
are capped at 1,024 entries and 16 MiB. These provisional choices fit a small
working set and allow oversize bypass without relaxing record or index limits.
The LRU owns exactly sized payload copies. PayloadStats counts retained lengths,
hits, supported misses and evictions. Allow about 192 extra bytes per live entry
for keys, map slots, links and descriptors (12 KiB at 64 entries). This is a
planning estimate. Map high-water capacity, allocator rounding, the generation
table, active frames, typed projections and caller copies are separate.

The snapshot lock only coordinates admission, retirement, publication and LRU
metadata. Caller-controlled `Context` methods are never invoked while holding
the snapshot lock: `join` checks caller cancellation before locking (and re-checks
internal retirement state under the lock), and `lockWithInterest` inspects
subscriber contexts outside the lock before publication (closing admission on
final commit in `runRequest` and re-checking internal retirement, cancellation,
and epoch after re-locking). Synchronous context callbacks that depend on their
own resolver's progress (for example, waiting on `Resolve` for the same
in-flight sealed request inside `Context.Err()`) remain unsupported. Identical
physical selections in one hint epoch can share work until
the final observation barrier. Late arrivals wait for a new observation.
At most min(Reads, 8) workers run per resolver (default two), with up to 256
attached callers per group. Other callers wait without spawning another worker
or opening files. A full writer serializes index publication. The worker owns
its file handles and cancellation context. Detaching one caller leaves peers
alive. The last cancelling reader cancels and drains the worker, retaining
simultaneous stale and filesystem errors. Retired owners cancel active work.
A blocked system call or an individual encoding/json decode can delay a
checkpoint. There is no hard wall-clock interrupt or process-wide memory cap.

## Synthetic evidence boundary

Tests model a shared prefix, a gap, repeated completed pairs after a rewind,
duplicate nonmonotonic step indices, and sessions with equal metadata but
different payloads. The controlled Stage 3 fork shared 415 candidate identities.
22 compact and 23 full payloads differed despite equal counts and sizes.
Resend retained both completed histories, leaving 419 records with a gap at 415
and two 416/417 pairs. Twelve positional metadata agreements do not prove a
shared identifier. The tool argument projections differ, and even a full log
can omit terminal output. All history stays in physical order. No visible
conversation is inferred. The production resolver keeps the exact compact
fallback with ErrMatchingUnsupported. Only test code installs a matcher.

## Implementation scope

Strict JSON framing, decoded duplicate names, scalar Unicode, depth checks
and cancellation checkpoints remain in force. UTF-8 validation operates in
rune-aligned chunks. Common exact keys reuse literals, and escaped keys still
use the JSON decoder. The full identity projection reads only validated header
spans. Tool-call object members are checked in wire order and decoded directly
into consumer types, preserving nested application duplicates. After 256
complete records, bounded size estimates reduce slice growth. Incremental
builds reuse the verified metadata charge and reserve a small suffix while
copying the previous index. Digest verification still reads the entire prefix.

## Paired isolated measurements

Linux amd64, go1.27.5 toolchain, GOMAXPROCS=4, five fresh processes per
fixture and mode for each binary, baseline compiled before edits. The same
external test overlay and prebuilt synthetic inputs ran in both binaries.
Generation, fixture copying and the driver are outside the timed processes.
The OS page cache was not flushed. Results are indicative developer-machine
observations. Nearest-rank p95 of five startup samples is the maximum.

The compact fixtures contain 1,000 records with 800 content bytes each
(small), 49,995 with 16 bytes each (large), and 16 with 2,048 bytes each
(wide). The first two represent approximately 200,000 estimated tokens.
The first nine select truncated content. Companion rows contain one tool call
and 128 bytes of filler after a five-byte marker, or 256 KiB of filler in wide.
The large compact and full inputs are 3.69 and 11.69 decimal MB. Each synthetic
identity is unique in these timing fixtures. Decoder, digest, framing and
selection checks run on both sides. Production matching remains unavailable.

Each process measures parse, opening a sealed resolver, cold generation and
selection, 25 repeated reads of ordinal zero, eight distinct first visits,
five individual growth events and six bursts of eight readers. A gate starts
each burst. Successful selections require verified status. First bytes are
checked for valid JSON and a known marker. Repeats, growth and parallel reads
must agree byte for byte. Growth adds one unrelated row per selection.
Parse-only launches are separate. The first full selection includes construction.
Opening includes metadata cloning and seal checks. Repeated hits and misses are
observations of a warm generation. Eight-reader times measure a complete burst.

Times are median / p95 milliseconds. Allocation columns show median cumulative
bytes and allocation count per timed operation from runtime.MemStats deltas.
Here k and M indicate decimal thousands and millions.

| Fixture | Work | Before ms | Stage 4 ms | Bytes/op | Allocs/op |
|---|---|---:|---:|---:|---:|
| small | Compact startup | 12.71 / 18.98 | 5.39 / 7.06 | 3.39M → 2.77M | 12.4k → 8.4k |
| small | Open and seal checks | 2.13 / 4.73 | 2.37 / 3.04 | 934.8k → 934.9k | 4.0k → 4.0k |
| small | First verified selection | 5.62 / 7.79 | 3.11 / 4.77 | 856.8k → 648.6k | 9.2k → 6.1k |
| small | Repeated selection | 0.071 / 0.198 | 0.069 / 0.145 | 10.3k → 9.4k | 82 → 50 |
| small | Other ordinal | 0.078 / 0.106 | 0.099 / 0.158 | 10.3k → 11.1k | 82 → 78 |
| small | First growth | 0.447 / 0.557 | 0.346 / 0.592 | 232.2k → 233.1k | 100 → 96 |
| small | Later growth | 0.428 / 0.857 | 0.345 / 0.658 | 232.5k → 233.1k | 101 → 96 |
| small | Eight simultaneous reads | 0.882 / 2.14 | 0.144 / 0.708 | 85.3k → 28.6k | 672 → 157 |
| large | Compact startup | 316.82 / 350.44 | 204.51 / 234.54 | 150.29M → 77.89M | 551.0k → 350.7k |
| large | Open and seal checks | 61.82 / 71.62 | 96.20 / 118.04 | 46.40M → 46.40M | 200.0k → 200.0k |
| large | First verified selection | 178.38 / 220.16 | 117.86 / 130.54 | 45.10M → 25.74M | 450.2k → 300.1k |
| large | Repeated selection | 0.652 / 1.36 | 0.053 / 0.151 | 7.1k → 6.1k | 81 → 49 |
| large | Other ordinal | 0.649 / 1.54 | 0.688 / 1.51 | 7.1k → 7.8k | 81 → 77 |
| large | First growth | 9.67 / 17.80 | 8.62 / 23.15 | 4.55M → 4.55M | 99 → 95 |
| large | Later growth | 11.66 / 20.42 | 13.46 / 24.94 | 4.55M → 4.55M | 99 → 95 |
| large | Eight simultaneous reads | 7.51 / 11.55 | 0.188 / 0.707 | 59.0k → 24.1k | 670 → 154 |
| wide | Compact startup | 0.877 / 0.972 | 0.524 / 0.804 | 175.1k → 173.9k | 553 → 476 |
| wide | Open and seal checks | 0.060 / 0.105 | 0.038 / 0.061 | 16.3k → 16.4k | 79 → 79 |
| wide | First verified selection | 29.06 / 47.21 | 17.54 / 20.38 | 9.17M → 9.43M | 459 → 345 |
| wide | Repeated selection | 1.89 / 3.01 | 0.496 / 0.935 | 556.1k → 554.9k | 83 → 50 |
| wide | Other ordinal | 2.00 / 3.25 | 1.13 / 2.40 | 556.1k → 827.5k | 83 → 81 |
| wide | First growth | 7.13 / 8.19 | 3.88 / 7.93 | 690.0k → 962.5k | 103 → 99 |
| wide | Later growth | 4.93 / 8.42 | 4.02 / 6.20 | 692.5k → 962.5k | 102 → 99 |
| wide | Eight simultaneous reads | 14.16 / 25.01 | 1.04 / 2.06 | 4.47M → 2.46M | 735 → 120 |

Peak RSS comes from wait4 on each isolated child. Live heap is HeapAlloc
after GC with the summary and resolver kept alive. Neither measures cumulative
allocation traffic. RSS includes the test runtime and all phases in that process.
The heap comparison excludes caller-owned results dropped before GC.

| Fixture | Scope | Median peak RSS MiB, before → after | p95 peak RSS MiB | Median live heap MB |
|---|---|---:|---:|---:|
| small | Parser | 12.62 → 12.62 | 12.62 → 12.62 | 0.58 → 0.47 |
| small | Parser, resolver and full index | 12.62 → 12.62 | 12.62 → 12.62 | 0.98 → 0.87 |
| large | Parser | 63.73 → 34.12 | 72.43 → 34.88 | 17.84 → 14.59 |
| large | Parser, resolver and full index | 91.75 → 80.50 | 92.38 → 84.50 | 35.50 → 32.23 |
| wide | Parser | 12.62 → 12.62 | 12.62 → 12.62 | 0.18 → 0.18 |
| wide | Parser, resolver and full index | 12.62 → 12.62 | 12.62 → 12.62 | 0.23 → 0.48 |

A companion append still pays linear prefix I/O, a copy of the old candidate
slice and a cardinality scan after growth. Large repeated-growth latency can regress even
when allocation counts improve. On short records, admission, cancellation
and ownership costs can outweigh saved decoding. A large cache hit still
reads and hashes selected bytes and copies the result. First large selections
can allocate more because the LRU retains an independent payload.

The 49,995-row parser allocated 77.89 MB cumulatively versus 150.29 MB
before. The first full selection allocated 25.74 MB versus 45.10 MB.
Selection hot-path savings do not remove the initial row scan. Opening the
large resolver became slower in this sample; it still copies and checks
every ordinal, with about 46.4 MB of allocation traffic. Parser startup
and resolver opening are separate phases. The 250 ms startup target
cannot be credited across the whole path by timing the parser alone.

The checked-in BenchmarkStage4Payload compares warm retained and bypassed
reads under identical observation rules. Use go test -run '^$' -bench
BenchmarkStage4Payload -benchmem ./internal/transcript. Three 300 ms microbenchmark runs on the same implementation produced
median retained/bypassed times of 31.0/33.5 microseconds for 256 bytes
and 1.30/2.04 ms for 256 KiB. Large hits incurred about 548 KB per
operation versus 541 KB with retention disabled. Both variants include the
same scope and observation policy. The retained case also verifies a hit
again at the final selected-row boundary. The synthetic matcher is test-only.

## Legacy application boundary

A separate headless harness measured the current parser, NewModel, first
View, inspector command/update, one real watcher poll and model application.
Five process runs used the same synthetic inputs, one appended compact line
and exact payload checks. This includes fixture materialization in the RSS
and heap figures. It excludes terminal rendering loops, live user input,
clipboard and any production verified matching.

| Fixture | Startup ms | First / subsequent selection medians ms | Poll ms | Synchronous append ms | Update MB allocated | RSS MiB median / p95 |
|---|---:|---:|---:|---:|---:|---:|
| small | 14.589/17.741 | 0.184 / 0.040 | 0.107/0.120 | 3.931/5.991 | 1.62 | 12.750/12.875 |
| large | 189.260/251.741 | 0.141 / 0.016 | 0.101/0.135 | 122.795/201.137 | 70.59 | 100.047/107.047 |
| wide | 1.675/1.800 | 0.119 / 0.040 | 0.055/0.128 | 0.166/0.632 | 0.34 | 12.625/12.625 |

On the large fixture, heap after GC rose from 19.18 MB after parse to
41.95 MB after model construction and view. Model construction allocated
23.91 MB. Polling allocated about 73 KB. Model application allocated
70.59 MB and retained about 37.46 MB total after GC. The fixture itself
can become unreachable between checkpoints. Map-owned row copies, immutable
candidate cloning, checked append and grid reconstruction overlap. A
coordinated TUI/matrix change would be needed to address those costs.

Startup below 250 ms, selection below 20 ms and RSS below 35 MB remain
unresolved as combined targets. The initial synthetic full build and the
large model's memory and append cost particularly matter. CLI selection,
inspector and search still use legacy loaders and ordinal hints. Their
measurements cannot demonstrate production verified recovery. Production
identity, observation consistency, fallback policy and resource approval
remain project decisions. This stage ends at parser and resolver ownership.

## Stage 4 corrective updates (B1 and B2)

Two correctness findings from independent Stage 4 review were corrected and
independently accepted with targeted regression coverage in
`internal/transcript/corrective_b1_b2_test.go`:

- **B1 — Reentrant context deadlock:** `join` previously called `r.check(ctx)`
  and publication paths called `interested()` while holding `r.owner.mu`,
  deadlocking when a caller's `Context.Err()` called `r.PayloadStats()`.
  Caller context checks now run strictly outside `r.owner.mu` (`join` and
  `lockWithInterest`), preserving retirement, cancellation, stale-error
  precedence, and publication checks. Synchronous context callbacks depending
  on their own resolver's progress remain unsupported.
- **B2 — Transient prefix read failure poisoning:** Both growth and same-size
  recheck `VerifyPrefix` paths previously called `poison` on non-cancellation
  errors. Transient read failures (such as `syscall.EIO`) now route through
  `observationError`: they drop cached payloads, return `ErrFullSnapshotStale`
  joined with the underlying error (`errors.Is` preserved), keep `r.recheck`
  set without resetting observation history, and allow fresh prefix
  authentication on retry on the same resolver. Confirmed integrity violations
  (`ErrFullSnapshotStale` digest mismatch, `io.EOF`, `io.ErrUnexpectedEOF`,
  `os.ErrNotExist`, replacement, shrink, or rewrite) continue to permanently
  invalidate the resolver.

Known limitations retained after these fixes: production compact-to-full
matching remains unsupported (`ErrMatchingUnsupported`), filesystem consistency
covers validated observations only, legacy inspector/search/CLI loaders still
require coordinated cutover, and combined startup, cold selection, and
application-wide memory/append performance targets remain `PARTIAL`.

## Worker finalization and Windows test portability

`runRequest` finalizes completion inside a `defer` so abnormal worker
termination (such as `runtime.Goexit()` or an unrecovered panic) still records
an explicit failure (`errWorkerTerminated`), removes `r.active[a.key]` only when
the request still owns that key, closes `a.done` once, wakes `r.space` waiters,
releases `r.writer`, and cancels `a.ctx` without swallowing panics or publishing
partial results. On Windows, Go's `os.Open` omits `FILE_SHARE_DELETE`, so tests
that unlink or rename over an actively open companion file are isolated into
narrowly scoped POSIX subtests on the owning test goroutine; non-POSIX checks
(overwrite/shrink while open, replace between opens, cancel, retire, and stale
precedence) run on all platforms. Native Windows runtime validation remains
pending Windows CI execution.
