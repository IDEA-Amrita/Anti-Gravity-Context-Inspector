# Raw record integration

> **Historical engineering context:** This note records Stage 2 integration
> decisions and early measurements. For the current Stage 4 parser/resolver
> contracts, bounded payload cache behavior, and corrective fixes (B1/B2), see
> [stage4-parser-resolver.md](stage4-parser-resolver.md).

ParseFile delegates to ParseFileContext(ctx,path,Limits{}). Compact validation uses
the strict top-level JSON object scanner before the existing metadata projection.
Only top-level duplicate names are rejected. Nested tool JSON bytes stay intact.
Malformed interior lines fail the session. Invalid unterminated compact EOF
still warns. ReadFrame lends bytes until the next call. Only spans, hashes and
decoded metadata survive compact construction. The watcher consumes terminated
lines, retries pending tails and sends hints on the original schedule.

OpenResolver(ctx,*SessionSummary,fullPath,Limits) returns (*Resolver,error).
Call it on the summary owner before concurrent work. Pass the original
StepMetadata to Resolve(ctx,step) (RecordResult,error). RecordID selects the
captured slot, then session pointer, span, fingerprint and identity metadata
are checked. Token estimates may change independently. Raw is caller-owned
trimmed JSON. Compact plus ErrMatchingUnsupported in Fallback is preview only.
Only VerifiedFull permits recovery accounting. Errors carry no result bytes.
Production constructors install no matching rule. Tests alone install a
synthetic matcher. Existing CLI, inspection and search retain the legacy
span maps and heuristic loaders until approval and cutover. Their ordinal,
duplicate and mutation risks persist. Watcher spans never authorize verified
reads. The generation engine is exercised through tests until approval.

Retire ends one resolver. RetireSelections cancels the shared session snapshot.
The model advances the compact snapshot on append and rebinds RecordIDs.
Open a fresh resolver after compact publication or a full reset. ObserveFull
marks in-flight work stale. Growth refreshes on demand under one writer gate.
No mutex spans filesystem access. Cancellation is cooperative between chunks,
records and publication checks. Blocking OS calls can delay it.

On growth verify SHA-256 over S previous bytes, clone retained rows, replay
the pending suffix from the last LF B and hash only new bytes through N.
This verifies S and parses N-B, with linear metadata copying and selection.
Frequent tiny appends can cause quadratic total reads. This trade-off needs
approval. Same-file size, mtime, descriptor/path identity and selected bytes
are observable. Restored timestamps on unselected same-size changes or a
writer acting after the final check can evade detection.

Snapshot rejection suppresses candidate match and field errors and rejected
parse and resource conclusions. Cancellation, retirement and filesystem causes remain
independent. Stable builds retain typed size, count and metadata failures. A pending full tail
prevents a uniqueness conclusion.

Provisional defaults are 2/4 MiB compact/full frames, 512 MiB full snapshot,
50k rows, 32 MiB logical metadata per index, 128 warnings and nesting levels,
two reads per resolver. Logical weights exclude transient buffers, Go heap
overheads and simultaneous generations. The legacy watcher and index do not
enforce every resolver budget. No payload cache. Production identity, budget
approval and integrated latency/RSS measurement precede Phase 4 acceptance.

Three single-iteration framing samples on 50k 75-byte lines used about 3.28 GB
cumulative allocations with the preserved callback framer versus about 66 KB
with borrowed frames. These exclude decoding, indexing and fixture generation.
A one-row refresh of 49,999 prior 56-byte rows verified 2,799,944 bytes,
parsed 56 and allocated about 4.48 MB, largely from metadata copying.

## Corrective contracts

The parsed snapshot retains a private 32-byte SHA-256 commitment per ordinal
to the record digest and exported metadata, with EstimatedTokens zeroed for
model reconciliation. Both opening and selection compare the commitment. The
resolver copies slice and pointer metadata. The model owner serializes mutations
of exported summary rows. Consumers must avoid concurrent mutation of their
own selection slices during calls.

The live model validates a private candidate before updating compact rows,
counts or estimates. Check old seals and the old physical frames, verify file
identity and captured version on both sides of suffix validation, and reparse
each proposed row against its exact position. A rejected append leaves the
old summary intact. Stop the advanced cursor and request a fresh session parse.
Ignore results for another summary or screen. A failed reload is visible and
needs a retry. Retire and generation publication use the same short snapshot
lock. File reads and parsing occur outside it. Checking old compact frames
adds a linear read on each committed batch in addition to full prefix work.

Selected content and thinking must be JSON strings. Tool calls are arrays of
objects. A present name is a string and present args an object. The checks
impose no required tool argument names. The verified result retains stored
wire bytes. Unknown selected fields, wrong representations, absent or null
values and continuing truncation fail closed. The matcher remains test-only.

Full watcher framing failures reject the batch, invalidate ordinal spans and
report a typed error. An unchanged invalid file is held until observable
change. Correction triggers a fresh replay. Valid pending fragments wait for
a delimiter. Filesystem errors remain retryable. Compact ingestion accepts
JSON whitespace only. Raw display remains trimmed. Duplicate nested names
retain their prior behavior.

The preserved 8 MiB index charged reserved capacity and identity text. The
provisional 32 MiB budget permits richer application metadata and distinct
logical weights. Compact uses 288 bytes per record (including the 32-byte
commitment) plus retained strings and slice elements. Full uses 128 bytes
plus identity text. Initial ingestion and generation advancement enforce the
session limits. Watcher batches use default bounds before owner validation.
The legacy span maps, temporary JSON buffers, copied candidates, model maps
and diagnostic text require separate measurement. These are neither RSS caps
nor approved product defaults.

## Corrective measurements

Linux x86-64. Three one-iteration trials per sample, same byte-checking visitor
through an external overlay. A 64 KiB reader still borrows single fragments.
For long frames a copy of each fragment survives until one final flatten.
A 3 MiB pending tail fell from 16,031,904 to 6,360,560 B/op while allocation
count rose from 18 to 58. Mixed short and 70k lines fell from 7,848,096 to
7,028,896 B/op. Small records stayed at 65,584 B/op and two allocations.
A headless TUI harness ran ParseFile, NewModel, View, payload command/update,
100 selections and one watcher poll plus live application using 1,000 rows
of 800 content bytes. No terminal rendering loop, clipboard or live writer
latency is included. Prefix costs, production identity and independent
acceptance remain open. No payload cache or policy cutover.

## Round 3 recovery and returned records

The inspector owns one compact reload attempt. A rejected append stops its
watcher. A simultaneous full reset immediately revokes display, copy, search,
payload sequence and hint authority. The last coherent grid remains visible
while the initial parse runs. On the first failure after revocation, the model
restores saved compact weights and clears the reconciliation ledger once.
The current attempt alone can publish. The model retries after 1, 4 and 9
seconds, then shows a manual refresh prompt (r). The session can leave at any
point. Retirement, session switch and exit cancel timer and parser work.
Cancellation is cooperative at parser checkpoints. An operating system call
already blocked in the filesystem may take longer to return. Successful
replay replaces all rows and resumes the single live watcher when enabled.

The synthetic resolver validates the complete rawStep projection and the
typed ToolCall array before returning original full bytes. Canonical spellings,
wire-order tool members and strict object framing apply across the record.
Optional unselected values follow the consumer's null/absence semantics.
Selected fields must exist, be non-null and have no remaining truncation.
Nested argument keys keep their application-level duplicate semantics.
Generation and compact checks still override obsolete field errors.

## Full-file observation boundary (proposal pending project approval)

The watcher captures an open-file identity, size and modification time,
checks the committed prefix digest on growth, and parses only complete frames
through that size. Its last handle and path checks bound an observation.
Publishing the digest, cursor and ordinal and delivering a queued delta occur
later. A rewrite before those checks can reject the entire suffix. A rewrite
after them can leave a provisional suffix in the queue. The next observable
prefix change causes reset and replay. Shrink and replacement also reset.
An unterminated tail stays pending. An unchanged stat tuple can hide a rewrite
until a later prefix read. Repeated prefix reads still cost linear work.

The live model observes the full epoch and merges those hints by ordinal
and step. Observable resets invalidate prior loads, search, copy and estimates.
Inspector and search still read the legacy span index. The CLI builds its
own legacy hints. A unique span can return changed bytes, and estimating a
matching step and type does not establish generation identity. In particular,
a queued span can be consumed before the next reset. These paths cannot
promise verified payload authority. Production Resolve returns the exact
compact preview with ErrMatchingUnsupported for unsupported matching.

The test-only matcher checks generation identity, compact ownership, selected
bytes against the row digest, epoch and final resource observations. This
supports verification at the last successful observation. A same-size write
with restored metadata outside re-read spans, or a write after validation,
can escape observation. Project approval is required for the consistency
boundary, stronger writer coordination, legacy display/copy and reconciliation
policy, production matching and the cost of prefix checks. No file lease is
implied by event delivery.
