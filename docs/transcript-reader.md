# Transcript reader

The Phase 2 reader builds an immutable snapshot of a compact JSONL transcript.
It opens transcript files read-only and does not inspect the full-log path at
construction time.

## Snapshot and key contract

`BlockKey` contains a byte offset and field name but no reader identity. A key
is valid only with the `Reader` that produced it. Callers must discard all keys
when replacing a reader. The implementation validates the selected record's
fingerprint, but cannot mechanically reject a foreign key that coincidentally
has the same offset and field in another reader.

Compact appends do not change `Blocks()`. Existing keys remain usable when
their indexed bytes are unchanged; construct a new reader to expose appended
compact records. Detected mutation of an indexed record returns
`ErrStaleBlockKey`. Arbitrary rewrites that are unobservable to the read cannot
be detected.

Preview and synthetic retrieval check compact file identity, the captured
minimum size and the selected byte range and digest. A provisional final
record can grow past its indexed end only with an immediate LF or CRLF.
Successful synthetic reads repeat compact validation before returning.

Full scans and retrieval reject known nonregular paths before opening them.
A replacement between stat and open can still block in the OS (for example
on a FIFO). Descriptor and path checks after opening cannot interrupt that
wait. Full snapshot changes invalidate even missing or truncated field
conclusions. Reopening the reader is required after invalidation.

Construction captures the compact file length from the opened descriptor and
reads exactly that byte range. Growth after capture is excluded until a new
reader is constructed. Failure to read the entire captured range is fatal. The
length boundary is not an atomic filesystem snapshot: concurrent in-place or
equal-length rewrites can still produce bytes from an indeterminate filesystem
state, although indexed records retain their existing fingerprint checks.

## Framing and malformed data

Records may use LF or CRLF. A complete final JSON value without a newline is
accepted provisionally. An incomplete final value is left pending. Malformed
interior records are skipped with bounded, payload-free diagnostics so valid
neighbors remain inspectable. BOMs, invalid raw UTF-8, unpaired surrogate
escapes, and duplicate top-level names are malformed.

Nested duplicate names are allowed inside structured payloads because
`tool_calls` is returned as the exact validated raw JSON field. `content` and
`thinking` are decoded JSON strings. A record over `MaxRecordBytes` fails
construction; it is never truncated.

## Resource accounting

Options bound record bytes, physical records, blocks, logical retained index
bytes, diagnostics, and concurrent previews. Logical index bytes account for
controlled slice capacities and interned source/type strings. They do not
measure temporary parser maps, allocator metadata, Go runtime memory, or
process RSS. The defaults, including the 2 MiB record limit, are provisional
until integrated application measurements are available.

Phase 3A adds separate full-index limits: 4 MiB per full record, 50,000 full
records, 8 MiB of logical retained full-index metadata, and a 512 MiB captured
full snapshot. `MaxIndexBytes` remains compact-only; `MaxFullIndexBytes` does
not silently change its meaning. These limits are provisional.

Full-index accounting covers retained metadata slice capacity and retained
identity strings. It does not include the current record buffer, strict-parser
maps, allocator metadata, runtime overhead, filesystem buffers, or process RSS.
Refresh may temporarily overlap an old published generation with a new
generation under construction. Consequently neither logical index budget is a
bound on heap or process memory.

Compact previews use their existing bounded read gate. Synthetic full indexing
uses a separate single-operation gate, so an expensive full scan cannot occupy
the compact preview gate. Phase 3B holds the single full-operation slot through
selection and retrieval. Compact validation and full retrieval share the
preview read limit (default two). A request releases its compact validation
slot before scanning and reacquires one for the selected read. Gate waits
observe cancellation. Index publication locks never span file I/O.

## Phase 3A full-index foundation

Nontruncated `Resolve` remains compact-only. Ordinary production readers reject
truncated resolution with both `ErrResolutionUnsupported` and
`ErrMatchingUnsupported` and do not open the full log, because no stable
production record identity has been established.

The package-internal `SyntheticComposite` profile exists only for controlled
fixtures, tests, and benchmarks. Its exact identity tuple is decoded
`(step_index, source, type)`. It is never selected automatically and is not
available to ordinary production callers.

On the first truncated synthetic resolution, Phase 3A opens the full path
read-only, captures its descriptor size, and scans exactly that range before
publishing an immutable metadata-only index. It retains offsets, lengths,
identity fields, field-presence bits, and fingerprints, but no full payloads.
Incomplete or valid-but-unterminated terminal records make the index incomplete;
malformed and unsupported records make it invalid for matching. Hard resource
limits or cancellation publish no partial index.

Snapshot validation restats both the opened descriptor and the configured path,
so an observable pathname replacement is rejected. Filesystem metadata is not
an atomic snapshot and cannot detect every possible concurrent rewrite.

The Phase 3C retry protocol below supersedes the original reopen-on-growth rule.

## Phase 3B synthetic retrieval

The completed Phase 3A scan validates identity, truncation metadata and
inspectable field types across the snapshot. A pending or invalid scan yields
`ErrFullIndexIncomplete` with available parse causes. Initial open failure
returns `ErrFullLogUnavailable`. Record, record-count, logical index and file
limits return `ErrFullRecordTooLarge`, `ErrFullRecordLimit`, `ErrFullIndexLimit`
and `ErrFullSnapshotLimit` respectively.

For a truncated synthetic block, Resolve checks the compact file identity,
captured minimum size, line boundary and selected fingerprint. It searches the complete
metadata slice by exact decoded tuple. No match returns `ErrFullMatchMissing`.
A second match returns `ErrFullMatchAmbiguous` even if only one contains the
field. The worst case is one linear pass per request with no candidate map.

The reader reopens the full file read-only and checks descriptor and path
metadata before selection. For a unique identity it reads the indexed byte range, compares SHA-256,
strictly reparses and checks identity. Missing and still-truncated fields yield
`ErrFullFieldMissing` and `ErrFullFieldTruncated`. Content and thinking decode
JSON escapes, null yields the text `null`, and tool_calls retains the exact
validated JSON value including internal whitespace. Compact previews remain
independent. The reader rechecks compact bytes, full metadata and cancellation
before returning. Observable changes revoke matching authority immediately.

Each reader retains one generation or one retired prefix. Slice growth can transiently hold both
allocations. Record buffers, decoded strings, parser objects, returned payloads
and separate readers can overlap. Logical limits do not establish application
RSS. Payloads are read anew on every request. Phase 3D still requires an
independently verified production identity contract.

## Phase 3C: active synthetic sessions

Only a truncated synthetic Resolve enters this lifecycle. Production matching
remains fail-closed before any full-path access. No watcher, background refresh,
production heuristic, suffix polling loop, matching cache or payload cache is
involved. Compact keys and Blocks remain scoped to the original snapshot.

* A complete generation serves unchanged files. First observed same-file growth
  immediately revokes matching authority and returns ErrFullSnapshotStale.
  Retry on the same reader for one verified refresh. This replaces the second
  stale assertion for the append case in TestLazySnapshot. Its duplicate now
  yields ErrFullMatchAmbiguous. Growth during retrieval follows the same rule.
* Pending or provisional EOF never establishes cardinality. On growth it can
  refresh immediately. An unterminated parser failure (including split UTF-8)
  can be replayed when all terminated frames were valid. A malformed or blank
  terminated frame permanently prevents matching on this reader.
* A failed initial capture publishes nothing and can retry from zero. A retired
  reader retains a private verification baseline and the largest observed
  descriptor/path size. Cancellation, resource errors and unstable growth
  discard the candidate. Retry only on a consistent file. Shrink relative to
  any observed high-water mark, replacement, disappearance, observable
  same-size rewrite, prefix mismatch or selected fingerprint failure requires a
  fresh reader. Restoring timestamps and length cannot restore authority.
* Identity counts use the entire complete generation and exact decoded
  (step_index, source, type). A later duplicate counts even without the field.
  Context cancellation suppresses publication and successful results. An
  observed change takes precedence over candidate conclusions. Joined errors
  preserve cancellation or I/O causes where available. Existing hard limits
  apply cumulatively, including skipped physical lines and one pending frame.

### Verification and publication

Let S be the old size, B the first byte after the last LF (zero if absent)
and N the captured new size. Hash [0,S) in 64 KiB chunks and compare SHA-256
including every delimiter and pending byte. Sum leaves the hasher live.
Copy immutable metadata into a private array in cancellable batches of 256.
Reframe [B,S) followed by [S,N), feeding only the latter into the continuing
hash. Absolute offsets start at B. Strip LF or CRLF for lengths and fingerprints.
Only terminated frames count toward the retained prefix. Check both section
positions, boundaries, descriptor and pathname before publication. The last
context check and pointer swap occur under fullMu. Generation zero has no
matching authority.

The full operation gate covers validation through the last use of the index.
Waiters check the latest state under that gate. Compact validation releases its
payload slot before scanning. Retrieval shares the preview gate and rechecks
compact bytes within its existing slot. No state mutex spans I/O or hooks.
Cancellation is cooperative and cannot interrupt a blocked OS open. The
regular-file to FIFO race described above remains deferred. No file metadata
check freezes a writer. A same-size edit with restored timestamps can escape
a warm read of another record. Prefix verification checks the observed bytes,
not an atomic filesystem snapshot.

Verified growth reads S + (N-B) bytes and parses N-B bytes. CPU also includes
the metadata copy and a linear uniqueness search. Tiny writes can cause
quadratic cumulative prefix reads. **The plan.md milestone against repeated
prefix scans remains unresolved**: old terminated JSON is skipped, but its bytes
are reread. Filesystem cache effects determine physical disk traffic.

The 8 MiB logical limit includes retained capacity and identity text. Growth
may temporarily hold baseline, candidate and replacement arrays. Strings are
shared across copies. Verification, 64 KiB framing, record buffers, parser maps,
decoded values, compact previews, selected payloads and independent readers
add separate allocations. Default limits remain 4 MiB per full frame, 50,000
frames, 512 MiB captured, depth 128 and two payload slots. Retired metadata is
released on successful publication or permanent invalidation.

### Synthetic measurements (WSL Linux amd64, Go 1.27.5)

Warm filesystem cache, local generated inputs, one bounded sample per cell.
Each row ran in a separate test process with -test.benchtime=1x. Use
`/usr/local/go/bin/go test -c -o /tmp/phase3c.test ./internal/transcript`
then e.g. `/usr/bin/time -f %M /tmp/phase3c.test -test.run='^$' -test.bench='^BenchmarkRefresh$/^10k$/^one$' -test.benchtime=1x`.
Fixture writing, baseline creation and the first stale signal are outside the
timed refresh. RSS is process peak KiB including preparation. B/op is cumulative
allocation volume, including temporary framing buffers. The existing framer
allocates at least 64 KiB per small frame under default limits, so rebuilding
50,000 records incurs substantial allocation churn even when RSS is modest.
These are observations, not integrated Phase 5 latency or RSS guarantees.

Workload labels 1k/10k/50k are final frame counts. 16MiB and 128MiB are
approximately sized padded 10k and 50k cases. One/many append 1/100 records.
Rebuild/rebuild100 index the corresponding identical final bytes from zero.
Replace measures constructing a fresh reader and indexing after replacement
has been detected. Verify hashes the full final file in isolation. Warm is
one unchanged Resolve. Pending completes a near-4 MiB tail by LF and
replayRebuild builds the same completed bytes. Tiny aggregates 16 separate
refreshes excluding writes. Preview times 100 compact reads while a refresh
is paused inside verification. The preview row counts the overlapping refresh
in read and frame totals but times only previews. Read bytes are logical file
ranges, including compact reads where applicable, excluding stat calls.

| Input/mode | ns/op | B/op | allocs/op | Verified B | Parsed B | Read B | Frames | Published | Peak KiB |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| 1k/initial | 23732462 | 66408832 | 8236 | 0 | 75034 | 75034 | 1000 | 1 | 10608 |
| 1k/one | 260879 | 305464 | 44 | 74959 | 75 | 75034 | 1 | 1 | 10752 |
| 1k/many | 1749227 | 6842504 | 840 | 67534 | 7500 | 75034 | 100 | 1 | 10876 |
| 1k/verify | 135115 | 65696 | 3 | 75034 | 0 | 75034 | 0 | 0 | 11008 |
| 1k/rebuild | 22403095 | 66427032 | 8265 | 0 | 75034 | 75034 | 1000 | 1 | 11136 |
| 1k/rebuild100 | 24227902 | 66424816 | 8263 | 0 | 75034 | 75034 | 1000 | 1 | 10980 |
| 1k/replace | 24729035 | 66522104 | 8230 | 0 | 75034 | 75143 | 1000 | 1 | 10832 |
| 1k/warm | 73924 | 4544 | 43 | 0 | 0 | 324 | 0 | 0 | 11136 |
| 1k/preview | 837090 | 123040 | 1507 | 74959 | 75 | 85834 | 1 | 1 | 10588 |
| 10k/initial | 259692762 | 664861648 | 82490 | 0 | 750034 | 750034 | 10000 | 1 | 13940 |
| 10k/one | 1980222 | 1772352 | 33 | 749959 | 75 | 750034 | 1 | 1 | 13888 |
| 10k/many | 3892742 | 8317576 | 843 | 742534 | 7500 | 750034 | 100 | 1 | 16156 |
| 10k/verify | 999382 | 65696 | 3 | 750034 | 0 | 750034 | 0 | 0 | 13504 |
| 10k/rebuild | 261059504 | 664732848 | 82300 | 0 | 750034 | 750034 | 10000 | 1 | 13100 |
| 10k/rebuild100 | 243229926 | 664814224 | 82411 | 0 | 750034 | 750034 | 10000 | 1 | 13164 |
| 10k/replace | 249032774 | 665048168 | 82593 | 0 | 750034 | 750143 | 10000 | 1 | 13400 |
| 10k/warm | 143143 | 4544 | 43 | 0 | 0 | 324 | 0 | 0 | 14076 |
| 10k/pending | 29574126 | 10032296 | 43 | 4944262 | 4194304 | 9138566 | 1 | 1 | 25972 |
| 10k/replayRebuild | 275559630 | 672999120 | 82287 | 0 | 4944263 | 4944263 | 10000 | 1 | 17776 |
| 10k/tiny | 31723482 | 28412976 | 601 | 11990344 | 1200 | 11991544 | 16 | 16 | 14492 |
| 10k/preview | 1071842 | 123040 | 1507 | 749959 | 75 | 760834 | 1 | 1 | 13040 |
| 50k/initial | 1099016467 | 3316045040 | 407740 | 0 | 3750034 | 3750034 | 50000 | 1 | 23220 |
| 50k/one | 8329979 | 5007560 | 43 | 3749959 | 75 | 3750034 | 1 | 1 | 25448 |
| 50k/many | 8645445 | 11534728 | 827 | 3742534 | 7500 | 3750034 | 100 | 1 | 24912 |
| 50k/verify | 3565178 | 65696 | 3 | 3750034 | 0 | 3750034 | 0 | 0 | 21196 |
| 50k/rebuild | 1136358867 | 3316126776 | 407884 | 0 | 3750034 | 3750034 | 50000 | 1 | 22476 |
| 50k/rebuild100 | 1120652486 | 3315958032 | 407639 | 0 | 3750034 | 3750034 | 50000 | 1 | 23032 |
| 50k/replace | 1132643400 | 3316253856 | 407902 | 0 | 3750034 | 3750143 | 50000 | 1 | 22712 |
| 50k/warm | 440499 | 4544 | 43 | 0 | 0 | 324 | 0 | 0 | 23668 |
| 50k/preview | 1124511 | 117824 | 1501 | 3749959 | 75 | 3760834 | 1 | 1 | 24752 |
| 16MiB/initial | 346085883 | 664842792 | 82391 | 0 | 16768432 | 16768432 | 10000 | 1 | 12344 |
| 16MiB/one | 19880497 | 1777664 | 41 | 16766755 | 1677 | 16768432 | 1 | 1 | 13276 |
| 16MiB/many | 21640029 | 8319952 | 845 | 16600732 | 167700 | 16768432 | 100 | 1 | 14132 |
| 16MiB/verify | 16413195 | 65696 | 3 | 16768432 | 0 | 16768432 | 0 | 0 | 12956 |
| 16MiB/rebuild | 351920374 | 664910008 | 82506 | 0 | 16768432 | 16768432 | 10000 | 1 | 13076 |
| 16MiB/rebuild100 | 347955557 | 664925520 | 82515 | 0 | 16768432 | 16768432 | 10000 | 1 | 12708 |
| 16MiB/replace | 363381543 | 664960728 | 82397 | 0 | 16768432 | 16768541 | 10000 | 1 | 13348 |
| 16MiB/warm | 275041 | 9904 | 51 | 0 | 0 | 324 | 0 | 0 | 13244 |
| 16MiB/preview | 774785 | 117824 | 1501 | 16766755 | 1677 | 16779232 | 1 | 1 | 13100 |
| 128MiB/initial | 1804764619 | 3316685864 | 408431 | 0 | 134197425 | 134197425 | 50000 | 1 | 21076 |
| 128MiB/one | 132574372 | 5002376 | 35 | 134194741 | 2684 | 134197425 | 1 | 1 | 23732 |
| 128MiB/many | 138189222 | 11540040 | 835 | 133929025 | 268400 | 134197425 | 100 | 1 | 21824 |
| 128MiB/verify | 133079594 | 65696 | 3 | 134197425 | 0 | 134197425 | 0 | 0 | 20604 |
| 128MiB/rebuild | 2208180277 | 3316438904 | 408082 | 0 | 134197425 | 134197425 | 50000 | 1 | 21208 |
| 128MiB/rebuild100 | 2372389553 | 3316046264 | 407505 | 0 | 134197425 | 134197425 | 50000 | 1 | 20544 |
| 128MiB/replace | 1938725197 | 3316459144 | 407926 | 0 | 134197425 | 134197534 | 50000 | 1 | 21076 |
| 128MiB/warm | 802320 | 4656 | 43 | 0 | 0 | 324 | 0 | 0 | 19196 |
| 128MiB/preview | 801688 | 117824 | 1501 | 134194741 | 2684 | 134208225 | 1 | 1 | 23820 |

Preview latencies in ns (100 observations per workload):

| Workload | p50 | p95 | p99 | max |
|---|---:|---:|---:|---:|
| 1k | 6635 | 11697 | 25952 | 90565 |
| 10k | 7745 | 21926 | 66442 | 79482 |
| 50k | 7539 | 22423 | 44938 | 93829 |
| 16MiB | 6658 | 10256 | 22707 | 38795 |
| 128MiB | 6726 | 14241 | 23005 | 40202 |

BenchmarkGenerationHeap samples HeapAlloc after GC and at metadata copy,
parse and prepublication during a one-line refresh. Samples include unreachable
objects awaiting GC and can miss short peaks. They are separate from timing.

| Workload | Baseline B | Highest sampled B |
|---|---:|---:|
| 1k | 503376 | 803104 |
| 10k | 1994856 | 3766352 |
| 50k | 5252600 | 10175056 |
| 16MiB | 1995240 | 3701648 |
| 128MiB | 5255576 | 10183232 |

BenchmarkSuffixParse with five timed iterations (already resident input,
framing, validation and metadata building only) measured 50,902 ns/op,
133,976 B/op and 13 allocations for 75 bytes, and 3,257,590 ns/op,
6,703,984 B/op and 825 allocations for 7,500 bytes. Use -benchtime=5x
for this separate microbenchmark. These small samples are indicative only.
