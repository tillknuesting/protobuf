# Go arena experiment for protobuf

**Question:** can the Go runtime arena experiment
([`arena`](https://go.dev/src/arena/arena.go), `GOEXPERIMENT=arenas`) make
protobuf faster?

**Answer: no measurable win here; do not pursue upstream.** A patched
protobuf-go that arena-allocates nested messages and string/bytes values
during `Unmarshal`, and the output buffer during `Marshal`, cuts allocation
*count* by up to 71% but is **5–63% slower in wall time** than the heap on
every workload tried, including the retained-batch case designed to favour
arenas. The remaining text explains what was patched, how it was measured,
and the hazards that would block this even if it were fast.

## Context

- This repository (`protocolbuffers/protobuf`, C++/upb core) has no Go
  runtime; its only Go file is `go/google/protobuf/go_features.proto`. The
  Go runtime is the separate `google.golang.org/protobuf` module, so the
  experiment patches a local copy of it (v1.36.12). The C++ and upb
  runtimes in this repo already have mature arenas
  (`src/google/protobuf/arena.h`, `upb/mem/arena.h`).
- The Go arena proposal ([golang/go#51317](https://go.dev/issue/51317))
  has been **on hold indefinitely since 2023-01-17** ("serious API
  concerns"); the experiment "may be changed incompatibly or removed at
  any time, and we do not recommend its use in production." Anything built
  on it cannot be upstreamed. This spike is a local fork experiment only.
- Measured on a Raspberry Pi 4 (linux/arm64, 4 cores), `go1.27.4`.
  Absolute numbers will differ on server hardware; the sign of the
  comparison is the result. Per this repo's contribution rules,
  microbenchmarks alone never justify a performance change anyway — and
  here they don't even point the right way.

## What was patched (`arena.patch`, 9 files, +207/−28)

An opaque `Arena any` (holding `*arena.Arena`) is threaded
`proto.UnmarshalOptions` → `protoiface.UnmarshalInput` →
`impl.unmarshalOptions`. Carrying it as `any` keeps every package —
including all previously generated code — building without the
experiment; typed entry points live in a `goexperiment.arenas`-tagged
file. Note the change had to be mirrored in
`reflect/protoreflect/methods.go`, whose types must stay identical to
`runtime/protoiface`'s — a small, concrete instance of the "arenas infect
every API they touch" concern that froze the proposal.

Arena-allocated when an arena is supplied (`proto.UnmarshalArena`):

| Category | Sites |
|---|---|
| Nested/group messages, oneof wrappers, repeated-message elements | `internal/impl/codec_field.go` (9 sites, via `reflect.ArenaNew`) |
| `string`, `*string`, repeated-string elements | `consumeString*` in `codec_gen.go` (`arena.MakeSlice[byte]` + copy + `unsafe.String`) |
| `bytes`, repeated-bytes elements (incl. `NoZero` variants) | `consumeBytes*` in `codec_gen.go` |
| Marshal output buffer | `proto.MarshalArena` preallocates exactly `Size(m)` from the arena, then `MarshalAppend` with `UseCachedSize` (the size was just computed) |

**Not** arena-allocated (no public API exists, or out of scope): maps
(`reflect.MakeMap`), repeated-field backing arrays (`append` growth),
unknown fields, extension maps, the opaque-API codecs
(`codec_*_opaque.go`), lazy decoding, and the reflection slow path
(`dynamicpb`, `proto` package fallback) except where it recurses into
fast-path messages. The destination message itself is allocated by the
caller, e.g. `arena.New[T](a)`.

`codec_gen.go` is generated (`internal/cmd/generate-types`); it is
hand-patched here with a header note. Regenerating loses the patch.

## Method

Workloads (`arena_experiment_test.go`) use `internal/testprotos/test3.TestAllTypes`:

- **Nested** (795 B wire): singular scalars, 128 B string, 256 B bytes,
  nested message, 8 repeated nested messages, 8 repeated strings,
  32 packed int32s, one oneof string. No maps — the arena-favourable subset.
- **WithMaps** (1034 B wire): Nested plus `map[string]string` and
  `map[int32]int32`, 10 entries each.
- **Retained batch**: 1000 Nested messages kept reachable for the whole
  batch (the strongest pro-arena case: the GC must repeatedly scan the
  heap versions), all touched, then dropped/freed together.
- **Large** (~125 KiB wire): 100 KiB bytes field, 200 repeated strings,
  200 repeated nested messages (427 heap allocations/message) — tests
  whether the trade-off flips at scale. It does not; it gets worse.
- Marshal of the Nested message, including a fair heap control with the
  same tricks as `MarshalArena` but heap-backed (`MarshalAppend` with
  `make([]byte, 0, Size(m))` and `UseCachedSize`).

Each benchmark touches the decoded data (field lengths/values folded into
a package-level sink) so nothing is elided. Raw output:
`results-2026-12-03-pi4.txt` (`-benchtime=1s -count=2`; the 2026-12-02
file is the pre-optimisation run).

## Results (per-message means of the two runs; lower is better)

| Workload | Variant | ns/msg | B/msg | allocs/msg | vs heap time |
|---|---|---:|---:|---:|---:|
| Unmarshal Nested | Heap | 12,505 | 2,888 | 31.0 | — |
| | Arena per message | 16,753 | 2,790 | 12.0 | **+34.0%** |
| | Arena batch×100 | 14,243 | 2,674 | 9.0 | **+13.9%** |
| Unmarshal WithMaps | Heap | 36,150 | 4,983 | 121.0 | — |
| | Arena per message | 40,444 | 4,804 | 82.0 | **+11.9%** |
| | Arena batch×100 | 38,749 | 4,852 | 79.0 | **+7.2%** |
| Unmarshal Retained×1000 | Heap | 11,992 | 2,888 | 31.0 | — |
| | Arena | 14,395 | 2,759 | 9.0 | **+20.0%** |
| Unmarshal Large | Heap | 241,492 | 157,040 | 427.0 | — |
| | Arena per message | 396,738 | 150,921 | 22.0 | **+64.3%** |
| | Arena batch×10 | 397,588 | 151,331 | 19.3 | **+64.6%** |
| Marshal Nested | Heap (`proto.Marshal`) | 5,708 | 896 | 1.0 | — |
| | Heap, prealloc + `UseCachedSize` | 4,084 | 896 | 1.0 | **−28.5%** |
| | Arena per message | 7,712 | 841 | 2.0 | **+35.1%** |
| | Arena batch×100 | 6,008 | 778 | 2 per batch | **+5.3%** |

(Run-to-run variance on the Pi moves the small-message rows a few
percent — Nested batch measured +5% to +14% across runs. The sign never
changed.)

Why fewer allocations but more time (first point measured, rest inferred):

- Allocation was never most of decode cost. A heap `alloc_objects`
  profile of Nested decode attributes 39.7% to `reflect.unsafe_New`
  (nested messages — arena-replaced) and 36.7% to repeated-string
  decode (elements arena-replaced after the first profile; slice
  backing remains), yet eliminating those *objects* saved no time:
  `reflect.ArenaNew` / `arena.MakeSlice` go through runtime entries that
  are not cheaper per object here than the ordinary small-object heap
  path, and tag parsing / field dispatch dominate the rest.
- protobuf-go is already allocation-lean where it matters: `Marshal`
  is exactly **1 allocation** (the pre-sized output), so an arena can
  only add `NewArena`/`Free` overhead on top — visible directly:
  per-message arenas are always the slowest variant, and batching
  (amortising create/free) only closes part of the gap.
- `B/msg` barely moves because the runtime accounts arena chunk
  allocations in the same malloc statistics, and because maps and
  slice backings stay on the heap. Treat `allocs/op` as "GC-visible
  objects avoided", not as memory saved.
- WithMaps shows the ceiling imposed by un-arena-able maps: only ~1/3
  of allocations are removable at all.
- The arena tax grows with bytes touched, not with allocation count:
  Large eliminates 95% of allocations yet is 65% *slower*. A CPU
  profile of arena decode puts ~21% in `runtime.memclrNoHeapPointers`
  (vs ~2% on the heap path) plus visible `runtime.madvise`: each
  `Free` returns/quarantines MiB-sized chunk pages (arena chunk =
  min(8 MiB, heap arena size)), and the next arena faults and zeroes
  them again, while the heap keeps reusing warm spans.

## Optimisation attempts (round 2 — all measured, mostly rejected)

Starting from a CPU profile of the v1 arena path (`userArena` alloc
~31% cumulative, `growslice` ~13%, `madvise` ~4%), each of these was
implemented, correctness-tested, and benchmarked against v1. Only the
last one shipped in the patch.

| Attempt | Outcome (Nested unless noted) |
|---|---|
| Bump strings/bytes from one input-sized []byte chunk | Neutral at 795 B; at 125 KiB, 717 µs vs 384 µs without — chunk growth abandons and re-zeroes buffers. Removed. |
| Structs from typed []T chunks (16 KiB) via linknamed `arena.runtime_arena_arena_Slice` | 40 µs/msg vs v1 13.8 — per-decode chunk tails allocated+zeroed, mostly unused. Removed. |
| Same, 1 KiB chunks | 19.3 µs/msg — refill (reflect) overhead eats the saving. Removed. |
| Per-arena bump registry (`sync.Map` + `runtime.AddCleanup`) | Batch 13.1 µs (best arena number, still > heap 12.4), but 50 µs/msg for per-message arenas, pins runtime arena state, needs ABA guards on handle reuse. Removed. |
| Arena-grown repeated backings ([]*T, []string) | 43 µs/msg — same tail disease in the backing chunks. Removed. |
| Dropping arenas without `Free` (let GC reclaim) | 3–4× slower than with `Free`; OOM-killed once on the Pi. `Free` is mandatory. |
| `MarshalArena`: `UseCachedSize` after `Size(m)` | **Kept.** Arena marshal batch 7.3→6.0 µs — but the fair heap control with the same trick is 4.1 µs, so the win belongs to size caching, not the arena. |

## Correctness evidence

- `go test ./...` passes in the patched tree **both** with and without
  `GOEXPERIMENT=arenas` (so the stock path is behaviour-neutral; the
  heap fallbacks are byte-for-byte the old code, including
  nil-vs-empty `bytes` semantics for `NoZero` fields).
- New tests in `arena_experiment_test.go`: arena decode equals heap
  decode equals source (both workloads), re-marshal byte-identical,
  empty message, truncated/garbage input errors, `MarshalArena`
  round-trip, `arena.Clone`'d string/bytes surviving `Free`, the
  125 KiB message with distinct element-by-element checks, input
  mutation after decode (decoded values must be copies, never input
  aliases), and two different messages decoded sequentially into one
  arena both staying valid. The arena tests also pass under `-race`
  (which enables checkptr).

## Hazards (would block this even if it were fast)

- **Use-after-free by design.** Every value decoded — nested messages,
  string/bytes contents, `*string` pointees — dies at `Arena.Free`.
  Accessing it afterwards may fault (intentionally), and the fault is
  heap-layout-dependent debugging hell. `arena.Clone` is *shallow*: it
  promotes one value, not the graph under it. Nothing in the type system
  stops a heap structure from retaining an arena pointer (this patch
  itself stores arena strings into heap-allocated `[]string` backings).
- **Lifetime mixing on reuse.** Unmarshalling with `Merge` into a message
  that already has submessages reuses them whatever arena/heap they came
  from; the caller must keep the loosest lifetime straight by hand.
- **One goroutine per arena, ever.** Sharing an arena, or retaining the
  same arena-decoded message across goroutines past `Free`, races the
  runtime allocator itself.
- **Whole-program flag.** The typed API only exists in
  `GOEXPERIMENT=arenas` builds, which rebuild the standard library and
  must be set by the final binary's builder, not the library. Consumers
  of the patched module without the flag silently get heap behaviour
  (`UnmarshalOptions.Arena` holding a non-`*arena.Arena` is ignored).
- **Partial coverage is silent.** Maps, slice backings, unknown fields,
  opaque-API messages, lazy fields, and slow-path messages quietly stay
  on the heap, so "this message is arena-owned" is never wholly true.

## Verdict and alternatives

Don't pursue Go arenas for protobuf: the experiment is frozen upstream,
and the best case measured here (bulk batch, no maps) is still 5% slower
while introducing use-after-free across the public API. If allocation or
GC pressure from protobuf is a real problem in a Go service, the levers
that stay within supported APIs are, in order of safety:

1. For marshal: size once, then `MarshalAppend` with `UseCachedSize`
   into an exactly-sized (ideally reused) buffer — the control above:
   4.1 µs vs 5.7 µs for `proto.Marshal`, same 1 allocation, stock API,
   no arenas. This is the one concrete speedup this experiment found.
   (Respect `UseCachedSize`'s invariants: `Size` just called, message
   unchanged since.)
2. Reuse messages and buffers: pool destination messages
   (`proto.Reset` + unmarshal again) instead of allocating per decode.
3. Schema shape: maps and repeated strings dominated the allocation
   profile; packed repeated scalars and fewer tiny submessages decode
   cheaper than any allocator swap.
4. If profile data from production (not microbenchmarks) still indicts
   decode, evaluate code-generated fast paths rather than allocator
   experiments — and for non-Go workloads note that C++/upb in this repo
   already provide a supported arena with none of the above hazards.

## Reproduce

```sh
experiments/go-arena/setup.sh          # module-cache v1.36.12 + arena.patch -> ./protobuf/
cd experiments/go-arena/protobuf
go test ./...                                            # stock: patch must be inert
GOEXPERIMENT=arenas go test ./...                        # experiment build
GOEXPERIMENT=arenas go test ./proto/ -run 'TestArena|TestMarshalArena' -v
GOEXPERIMENT=arenas go test ./proto/ -run '^$' -bench BenchmarkArena -benchmem
```

Files: `arena.patch` (the whole change), `arena_experiment_test.go`
(tests + benchmarks), `setup.sh`, `results-2026-12-02-pi4.txt` and
`results-2026-12-03-pi4.txt` (raw output). `./protobuf/` is generated
by `setup.sh` and gitignored.
Not for upstream submission in either repository.
