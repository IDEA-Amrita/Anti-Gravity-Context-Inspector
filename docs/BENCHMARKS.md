# AGCI Benchmarks & Performance Report

## 1. Environment

- **OS:** Ubuntu on WSL2 (`linux/amd64`)
- **CPU:** 13th Gen Intel(R) Core(TM) i5-1340P (16 logical CPUs)
- **Go:** `go1.27.5 linux/amd64`
- **Target Budgets:**
  - Load a 200,000-token session in **< 250 ms**
  - Peak memory consumption **< 35 MB**

## 2. Workload Methodology

Synthetic JSONL transcripts were generated deterministically (`cmd/agci/bench_test.go`), where each record is a `PLANNER_RESPONSE` containing an 800-byte `content` string (~200 estimated payload tokens using the `bytes / 4` heuristic) plus incremental `input_tokens` and `output_tokens` metadata:

- **10k tokens:** 50 records (~49 KB)
- **50k tokens:** 250 records (~245 KB)
- **200k tokens:** 1,000 records (~980 KB)
- **500k tokens:** 2,500 records (~2.45 MB)
- **1,000k tokens:** 5,000 records (~4.90 MB)

> **Metric Distinction:** Go benchmark `B/op` reports *cumulative heap allocations* per iteration (reclaimed across GC cycles), whereas `/usr/bin/time -v` reports actual *peak resident set size (RSS)* of the OS process.

## 3. Measurement Commands

```bash
go test -bench=. -benchmem ./...
/usr/bin/time -v ./dist/agci matrix --transcript /tmp/bench_200k.jsonl --width 40
/usr/bin/time -v ./dist/agci matrix --transcript /tmp/bench_1m.jsonl --width 40
```

## 4. Measured Results

### End-to-End Initialization (`ParseFile` + `NewModelWithOptions` + `BuildGrid` + `View`)

| Workload | Latency (`ns/op`) | Latency (`ms`) | Cumulative Alloc (`B/op`) | Allocs/op |
|---|---:|---:|---:|---:|
| 10,000 tokens (50 steps) | 1,590,398 | 1.59 ms | 499,134 (~487 KiB) | 4,350 |
| 50,000 tokens (250 steps) | 2,424,435 | 2.42 ms | 1,129,262 (~1.08 MiB) | 5,562 |
| **200,000 tokens (1,000 steps)** | **5,935,893** | **5.94 ms** | **3,868,855 (~3.69 MiB)** | **11,098** |
| 500,000 tokens (2,500 steps) | 13,199,886 | 13.20 ms | 8,868,443 (~8.46 MiB) | 20,391 |
| 1,000,000 tokens (5,000 steps) | 27,321,060 | 27.32 ms | 18,738,936 (~17.87 MiB) | 33,219 |

### Component & Live-Update Benchmarks (200,000-token baseline)

| Benchmark | Latency | Cumulative Alloc | Allocs/op |
|---|---:|---:|---:|
| `BenchmarkParse200kTokens` | 3.86 ms | 3,059,557 B (~2.92 MiB) | 3,046 |
| `BenchmarkFullTranscriptIndexing200k` | 3.51 ms | 1,384,003 B (~1.32 MiB) | 3,051 |
| `BenchmarkMatrix200k` | 0.22 ms | 316,757 B (~309 KiB) | 3,014 |
| `BenchmarkWatcherIncrementalAppend` (1 new record) | 22.49 µs | 68,791 B (~67 KiB) | 14 |
| `BenchmarkLiveDetectionToUpdate200k` (Poll + TUI update) | 0.64 ms | 960,557 B (~938 KiB) | 5,777 |

### Peak Resident Set Size (RSS via `/usr/bin/time -v`)

| Workload | Wall Time | Peak RSS | Target (< 35 MB) |
|---|---:|---:|---|
| 200,000 tokens | 0.01 s | **10,112 KiB (~9.88 MiB)** | **PASS** |
| 1,000,000 tokens | 0.07 s | **13,352 KiB (~13.04 MiB)** | **PASS** |

## 5. Limitations

- Synthetic payloads use uniform 800-byte records; real transcripts with deeply nested JSON `tool_calls` or multi-megabyte single records will exhibit higher per-record JSON unmarshaling allocations when lazily inspected.
- Live-monitoring polling interval is `300 ms` (bounded for WSL `/mnt/c` compatibility), so wall-clock detection latency is bounded by `<= 300 ms` plus `< 1 ms` processing time.
