// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goexperiment.arenas

package proto_test

// ARENA EXPERIMENT tests and benchmarks. This file is kept at
// experiments/go-arena/arena_experiment_test.go in the protobuf fork and
// copied to protobuf/proto/ by experiments/go-arena/setup.sh.
//
// Workloads use test3.TestAllTypes in two shapes:
//   - Nested:   singular/repeated nested messages, strings, bytes, repeated
//     scalars and strings; no maps (the arena-favourable subset).
//   - WithMaps: Nested plus two populated maps (maps cannot be
//     arena-allocated, so this measures the residual heap cost).

import (
	"arena"
	"bytes"
	"fmt"
	"strings"
	"testing"

	"google.golang.org/protobuf/internal/testprotos/test3"
	"google.golang.org/protobuf/proto"
)

var arenaSink int64

func arenaPayload(withMaps bool) *test3.TestAllTypes {
	repeatedNested := make([]*test3.TestAllTypes_NestedMessage, 8)
	for i := range repeatedNested {
		repeatedNested[i] = &test3.TestAllTypes_NestedMessage{A: int32(i)}
	}
	repeatedStr := make([]string, 8)
	for i := range repeatedStr {
		repeatedStr[i] = fmt.Sprintf("value-%d-%s", i, strings.Repeat("x", 24))
	}
	repeatedI32 := make([]int32, 32)
	for i := range repeatedI32 {
		repeatedI32[i] = int32(i * 7)
	}
	m := &test3.TestAllTypes{
		SingularInt32:         123456,
		SingularInt64:         -9876543210,
		SingularString:        strings.Repeat("singular-string ", 8), // 128 B
		SingularBytes:         bytes.Repeat([]byte{0xAB}, 256),
		SingularNestedMessage: &test3.TestAllTypes_NestedMessage{A: 42},
		RepeatedInt32:         repeatedI32,
		RepeatedString:        repeatedStr,
		RepeatedNestedMessage: repeatedNested,
		OneofField:            &test3.TestAllTypes_OneofString{OneofString: "oneof-value"},
	}
	if withMaps {
		m.MapStringString = make(map[string]string, 10)
		m.MapInt32Int32 = make(map[int32]int32, 10)
		for i := 0; i < 10; i++ {
			m.MapStringString[fmt.Sprintf("key-%d", i)] = fmt.Sprintf("val-%d", i)
			m.MapInt32Int32[int32(i)] = int32(i * 3)
		}
	}
	return m
}

func arenaWire(tb testing.TB, withMaps bool) ([]byte, *test3.TestAllTypes) {
	tb.Helper()
	want := arenaPayload(withMaps)
	wire, err := proto.MarshalOptions{Deterministic: true}.Marshal(want)
	if err != nil {
		tb.Fatal(err)
	}
	return wire, want
}

func touch(m *test3.TestAllTypes) int64 {
	var n int64 = int64(m.SingularInt32) + int64(len(m.SingularString)) +
		int64(len(m.SingularBytes)) + int64(len(m.RepeatedNestedMessage)) +
		int64(len(m.RepeatedString)) + int64(len(m.MapStringString))
	if m.SingularNestedMessage != nil {
		n += int64(m.SingularNestedMessage.A)
	}
	return n
}

func TestArenaUnmarshalMatchesHeap(t *testing.T) {
	for _, withMaps := range []bool{false, true} {
		wire, want := arenaWire(t, withMaps)

		heapMsg := &test3.TestAllTypes{}
		if err := proto.Unmarshal(wire, heapMsg); err != nil {
			t.Fatal(err)
		}
		if !proto.Equal(heapMsg, want) {
			t.Fatalf("withMaps=%v: heap decode differs from source", withMaps)
		}

		a := arena.NewArena()
		arenaMsg := arena.New[test3.TestAllTypes](a)
		if err := proto.UnmarshalArena(a, wire, arenaMsg); err != nil {
			t.Fatal(err)
		}
		if !proto.Equal(arenaMsg, want) {
			t.Fatalf("withMaps=%v: arena decode differs from source\n got: %v\nwant: %v", withMaps, arenaMsg, want)
		}
		// Arena-decoded message must re-marshal to identical bytes.
		got, err := proto.MarshalOptions{Deterministic: true}.Marshal(arenaMsg)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, wire) {
			t.Fatalf("withMaps=%v: re-marshal of arena message differs", withMaps)
		}
		a.Free()
	}
}

func TestArenaUnmarshalInvalidInput(t *testing.T) {
	wire, _ := arenaWire(t, false)
	a := arena.NewArena()
	defer a.Free()
	m := arena.New[test3.TestAllTypes](a)
	if err := proto.UnmarshalArena(a, wire[:len(wire)-3], m); err == nil {
		t.Fatal("truncated input: got nil error, want decode error")
	}
	if err := proto.UnmarshalArena(a, []byte{0xff, 0xff, 0xff}, m); err == nil {
		t.Fatal("garbage input: got nil error, want decode error")
	}
}

func TestArenaEmptyMessage(t *testing.T) {
	a := arena.NewArena()
	defer a.Free()
	m := arena.New[test3.TestAllTypes](a)
	if err := proto.UnmarshalArena(a, nil, m); err != nil {
		t.Fatal(err)
	}
	if !proto.Equal(m, &test3.TestAllTypes{}) {
		t.Fatalf("empty decode produced %v, want empty message", m)
	}
}

// The escape hatch: values Clone'd before Free survive it; the message
// itself must never be touched after Free (not exercised here: doing so
// may fault by design).
func TestArenaCloneSurvivesFree(t *testing.T) {
	wire, want := arenaWire(t, false)
	a := arena.NewArena()
	m := arena.New[test3.TestAllTypes](a)
	if err := proto.UnmarshalArena(a, wire, m); err != nil {
		t.Fatal(err)
	}
	cloned := arena.Clone(m.SingularString)
	clonedBytes := arena.Clone(m.SingularBytes)
	a.Free()
	if cloned != want.SingularString {
		t.Fatalf("cloned string = %q, want %q", cloned, want.SingularString)
	}
	if !bytes.Equal(clonedBytes, want.SingularBytes) {
		t.Fatal("cloned bytes differ after Free")
	}
}

func TestMarshalArenaMatchesHeap(t *testing.T) {
	_, want := arenaWire(t, true)
	heapBytes, err := proto.MarshalOptions{Deterministic: true}.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	a := arena.NewArena()
	defer a.Free()
	arenaBytes, err := proto.MarshalArena(a, want)
	if err != nil {
		t.Fatal(err)
	}
	if len(arenaBytes) != len(heapBytes) {
		t.Fatalf("MarshalArena len = %d, heap len = %d", len(arenaBytes), len(heapBytes))
	}
	// Non-deterministic marshal order may differ for maps; check decodability.
	back := &test3.TestAllTypes{}
	if err := proto.Unmarshal(arenaBytes, back); err != nil {
		t.Fatal(err)
	}
	if !proto.Equal(back, want) {
		t.Fatal("MarshalArena output does not decode to source message")
	}
}

// arenaLargeWire builds a ~130 KiB message: 100 KiB bytes field, 200
// repeated strings, 200 repeated nested messages.
func arenaLargeWire(tb testing.TB) ([]byte, *test3.TestAllTypes) {
	tb.Helper()
	want := arenaPayload(false)
	want.SingularBytes = bytes.Repeat([]byte{0xCD}, 100<<10)
	want.RepeatedString = make([]string, 200)
	for i := range want.RepeatedString {
		want.RepeatedString[i] = fmt.Sprintf("s-%d-%s", i, strings.Repeat("y", 100))
	}
	want.RepeatedNestedMessage = make([]*test3.TestAllTypes_NestedMessage, 200)
	for i := range want.RepeatedNestedMessage {
		want.RepeatedNestedMessage[i] = &test3.TestAllTypes_NestedMessage{A: int32(i)}
	}
	opt := "optional-string-value"
	want.OptionalString = &opt
	wire, err := proto.MarshalOptions{Deterministic: true}.Marshal(want)
	if err != nil {
		tb.Fatal(err)
	}
	return wire, want
}

// A ~130 KiB message with 200-element repeated fields decoded into an
// arena must equal heap decode, element by element.
func TestArenaLargeMessage(t *testing.T) {
	wire, want := arenaLargeWire(t)
	opt := "optional-string-value"
	a := arena.NewArena()
	defer a.Free()
	m := arena.New[test3.TestAllTypes](a)
	if err := proto.UnmarshalArena(a, wire, m); err != nil {
		t.Fatal(err)
	}
	if !proto.Equal(m, want) {
		t.Fatal("arena decode of large message differs from source")
	}
	// Elements must be distinct, correctly valued messages.
	seen := make(map[*test3.TestAllTypes_NestedMessage]bool, len(m.RepeatedNestedMessage))
	for i, nm := range m.RepeatedNestedMessage {
		if nm == nil || nm.A != int32(i) {
			t.Fatalf("element %d = %v, want A=%d", i, nm, i)
		}
		if seen[nm] {
			t.Fatalf("element %d aliases an earlier element", i)
		}
		seen[nm] = true
	}
	if m.OptionalString == nil || *m.OptionalString != opt {
		t.Fatalf("OptionalString = %v, want %q", m.OptionalString, opt)
	}
}

// Decoded strings/bytes must be copies, never aliases of the input buffer.
func TestArenaInputMutationIsolation(t *testing.T) {
	wire, want := arenaWire(t, false)
	a := arena.NewArena()
	defer a.Free()
	m := arena.New[test3.TestAllTypes](a)
	if err := proto.UnmarshalArena(a, wire, m); err != nil {
		t.Fatal(err)
	}
	for i := range wire {
		wire[i] ^= 0xFF
	}
	if m.SingularString != want.SingularString {
		t.Fatal("SingularString changed when input was mutated: string aliases input")
	}
	if !bytes.Equal(m.SingularBytes, want.SingularBytes) {
		t.Fatal("SingularBytes changed when input was mutated: bytes alias input")
	}
	if len(m.RepeatedString) > 0 && m.RepeatedString[0] != want.RepeatedString[0] {
		t.Fatal("RepeatedString[0] changed when input was mutated: string aliases input")
	}
}

// Two different messages decoded sequentially into one arena must both
// stay valid (allocations for the second must never reuse the first's).
func TestArenaSequentialDecodesStayValid(t *testing.T) {
	wireA, wantA := arenaWire(t, false)
	other := arenaPayload(true)
	other.SingularInt32 = -777
	other.SingularString = "second message, different contents"
	wireB, err := proto.MarshalOptions{Deterministic: true}.Marshal(other)
	if err != nil {
		t.Fatal(err)
	}

	a := arena.NewArena()
	defer a.Free()
	mA := arena.New[test3.TestAllTypes](a)
	if err := proto.UnmarshalArena(a, wireA, mA); err != nil {
		t.Fatal(err)
	}
	mB := arena.New[test3.TestAllTypes](a)
	if err := proto.UnmarshalArena(a, wireB, mB); err != nil {
		t.Fatal(err)
	}
	if !proto.Equal(mA, wantA) {
		t.Fatal("first message corrupted by second decode into same arena")
	}
	if !proto.Equal(mB, other) {
		t.Fatal("second message does not match its source")
	}
}

func BenchmarkArenaUnmarshal(b *testing.B) {
	for _, tc := range []struct {
		name     string
		withMaps bool
	}{{"Nested", false}, {"WithMaps", true}} {
		wire, _ := arenaWire(b, tc.withMaps)

		b.Run(tc.name+"/Heap", func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(wire)))
			for i := 0; i < b.N; i++ {
				m := &test3.TestAllTypes{}
				if err := proto.Unmarshal(wire, m); err != nil {
					b.Fatal(err)
				}
				arenaSink += touch(m)
			}
		})

		b.Run(tc.name+"/ArenaPerMessage", func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(wire)))
			for i := 0; i < b.N; i++ {
				a := arena.NewArena()
				m := arena.New[test3.TestAllTypes](a)
				if err := proto.UnmarshalArena(a, wire, m); err != nil {
					b.Fatal(err)
				}
				arenaSink += touch(m)
				a.Free()
			}
		})

		// One arena per 100 messages: the bulk lifetime arenas are
		// designed for ("on the order of MiB per use", arena docs).
		// ns/op and B/op are per batch of 100; SetBytes keeps MB/s honest.
		const batch = 100
		b.Run(tc.name+"/ArenaBatch100", func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(wire) * batch))
			for i := 0; i < b.N; i++ {
				a := arena.NewArena()
				for j := 0; j < batch; j++ {
					m := arena.New[test3.TestAllTypes](a)
					if err := proto.UnmarshalArena(a, wire, m); err != nil {
						b.Fatal(err)
					}
					arenaSink += touch(m)
				}
				a.Free()
			}
		})

	}
}

// RetainedBatch1000 is the strongest case for arenas: 1000 messages stay
// reachable for the whole batch (so the GC must repeatedly scan the heap
// versions), are all touched, and are then dropped / freed together.
// ns/op and B/op are per batch of 1000.
func BenchmarkArenaUnmarshalRetained(b *testing.B) {
	wire, _ := arenaWire(b, false)
	const batch = 1000

	b.Run("HeapBatch1000", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(wire) * batch))
		for i := 0; i < b.N; i++ {
			msgs := make([]*test3.TestAllTypes, 0, batch)
			for j := 0; j < batch; j++ {
				m := &test3.TestAllTypes{}
				if err := proto.Unmarshal(wire, m); err != nil {
					b.Fatal(err)
				}
				msgs = append(msgs, m)
			}
			for _, m := range msgs {
				arenaSink += touch(m)
			}
		}
	})

	b.Run("ArenaBatch1000", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(wire) * batch))
		for i := 0; i < b.N; i++ {
			a := arena.NewArena()
			msgs := make([]*test3.TestAllTypes, 0, batch)
			for j := 0; j < batch; j++ {
				m := arena.New[test3.TestAllTypes](a)
				if err := proto.UnmarshalArena(a, wire, m); err != nil {
					b.Fatal(err)
				}
				msgs = append(msgs, m)
			}
			for _, m := range msgs {
				arenaSink += touch(m)
			}
			a.Free()
		}
	})
}

// Large tests whether the arena trade-off flips at MiB-adjacent scales,
// where GC savings per message are largest. Batch is 10 (~1.3 MiB wire).
func BenchmarkArenaUnmarshalLarge(b *testing.B) {
	wire, _ := arenaLargeWire(b)

	b.Run("Heap", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(wire)))
		for i := 0; i < b.N; i++ {
			m := &test3.TestAllTypes{}
			if err := proto.Unmarshal(wire, m); err != nil {
				b.Fatal(err)
			}
			arenaSink += touch(m)
		}
	})

	b.Run("ArenaPerMessage", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(wire)))
		for i := 0; i < b.N; i++ {
			a := arena.NewArena()
			m := arena.New[test3.TestAllTypes](a)
			if err := proto.UnmarshalArena(a, wire, m); err != nil {
				b.Fatal(err)
			}
			arenaSink += touch(m)
			a.Free()
		}
	})

	const batch = 10
	b.Run("ArenaBatch10", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(wire) * batch))
		for i := 0; i < b.N; i++ {
			a := arena.NewArena()
			for j := 0; j < batch; j++ {
				m := arena.New[test3.TestAllTypes](a)
				if err := proto.UnmarshalArena(a, wire, m); err != nil {
					b.Fatal(err)
				}
				arenaSink += touch(m)
			}
			a.Free()
		}
	})
}

func BenchmarkArenaMarshal(b *testing.B) {
	wire, msg := arenaWire(b, false)
	size := proto.Size(msg)

	b.Run("Heap", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(wire)))
		for i := 0; i < b.N; i++ {
			out, err := proto.Marshal(msg)
			if err != nil {
				b.Fatal(err)
			}
			arenaSink += int64(len(out))
		}
	})

	// Control: same exact preallocation and cached-size shortcut as
	// MarshalArena, but heap-backed. Isolates "arena vs heap buffer"
	// from preallocation and size caching.
	b.Run("HeapAppendPrealloc", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(wire)))
		for i := 0; i < b.N; i++ {
			out, err := proto.MarshalOptions{AllowPartial: true, UseCachedSize: true}.MarshalAppend(make([]byte, 0, size), msg)
			if err != nil {
				b.Fatal(err)
			}
			arenaSink += int64(len(out))
		}
	})

	b.Run("ArenaPerMessage", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(wire)))
		for i := 0; i < b.N; i++ {
			a := arena.NewArena()
			out, err := proto.MarshalArena(a, msg)
			if err != nil {
				b.Fatal(err)
			}
			arenaSink += int64(len(out))
			a.Free()
		}
	})

	const batch = 100
	b.Run("ArenaBatch100", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(wire) * batch))
		for i := 0; i < b.N; i++ {
			a := arena.NewArena()
			for j := 0; j < batch; j++ {
				out, err := proto.MarshalArena(a, msg)
				if err != nil {
					b.Fatal(err)
				}
				arenaSink += int64(len(out))
			}
			a.Free()
		}
	})
}
