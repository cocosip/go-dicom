// Copyright (c) 2025 go-dicom contributors.
// Licensed under the MIT License.

package transcode

import (
	"bytes"
	"errors"
	"io"
	"os"
	"testing"
)

type bitFrame struct {
	samples int
	data    []byte
}

// bitsFrame makes deterministic frame bits with dirty unused high bits.
func bitsFrame(samples int, seed uint32) []byte {
	frame := make([]byte, (samples+7)/8)
	for i := range frame {
		seed = seed*1664525 + 1013904223
		frame[i] = byte(seed >> 24)
	}
	if rem := samples % 8; rem != 0 {
		frame[len(frame)-1] |= byte(0xFF << uint(rem))
	}
	return frame
}

func bitsFrames(samples ...int) []bitFrame {
	frames := make([]bitFrame, len(samples))
	for i, n := range samples {
		frames[i] = bitFrame{samples: n, data: bitsFrame(n, uint32(0x9e3779b9)+uint32(i*7919))}
	}
	return frames
}

func tinyBitFrames() []bitFrame {
	frames := make([]bitFrame, bitPackerBufferSize*8/3+2)
	for i := range frames {
		frames[i] = bitFrame{samples: 3, data: bitsFrame(3, uint32(i))}
	}
	return frames
}

func packFrames(p *bitPacker, frames []bitFrame) error {
	for _, f := range frames {
		if err := p.WriteSamples(f.data, f.samples); err != nil {
			return err
		}
	}
	return p.Close()
}

// refPack packs samples at their global bit offset, independently of bitPacker.
func refPack(frames []bitFrame) []byte {
	total := 0
	for _, f := range frames {
		total += f.samples
	}
	out := make([]byte, (total+7)/8)
	offset := 0
	for _, f := range frames {
		for i := 0; i < f.samples; i++ {
			if f.data[i/8]&(1<<uint(i%8)) != 0 {
				bit := offset + i
				out[bit/8] |= 1 << uint(bit%8)
			}
		}
		offset += f.samples
	}
	return out
}

type trackWriter struct {
	allow           int // -1 accepts everything
	err             error
	buf             bytes.Buffer
	calls, maxWrite int
}

func (w *trackWriter) Write(p []byte) (int, error) {
	w.calls++
	if len(p) > w.maxWrite {
		w.maxWrite = len(p)
	}
	n := len(p)
	if w.allow >= 0 && n > w.allow-w.buf.Len() {
		n = max(0, w.allow-w.buf.Len())
	}
	_, _ = w.buf.Write(p[:n])
	if n < len(p) {
		return n, w.err
	}
	return n, nil
}

func TestBitPackerMatchesReference(t *testing.T) {
	exact := bitPackerBufferSize * 8
	cases := []struct {
		name    string
		frames  []bitFrame
		aligned bool
		bounded bool
	}{
		{"aligned", bitsFrames(64, 4096, 1024), true, false},
		{"cross frame unaligned", bitsFrames(9, 7, 13, 1, 23, 17, 31, 33), false, false},
		{"zero samples", bitsFrames(9, 0, 7, 0, 25), false, false},
		{"over chunk aligned", bitsFrames(exact+4096, exact), true, false},
		{"over chunk unaligned", bitsFrames(exact+1, exact-7, exact+13), false, true},
		{"over chunk tiny frames", tinyBitFrames(), false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			want := refPack(tc.frames)
			w := &trackWriter{allow: -1}
			p := &bitPacker{w: w}
			if err := packFrames(p, tc.frames); err != nil {
				t.Fatalf("pack: %v", err)
			}
			got := w.buf.Bytes()
			if !bytes.Equal(got, want) || p.written != int64(len(want)) {
				t.Fatalf("stream mismatch: got %d bytes (written %d), want %d", len(got), p.written, len(want))
			}
			if tc.aligned {
				largest := 0
				for _, f := range tc.frames {
					largest = max(largest, f.samples/8)
				}
				if w.calls != len(tc.frames) || w.maxWrite != largest {
					t.Fatalf("aligned writes = %d, max = %d; want %d direct frame writes, largest %d", w.calls, w.maxWrite, len(tc.frames), largest)
				}
			}
			if maxCalls := (len(want)+bitPackerBufferSize-1)/bitPackerBufferSize + 1; tc.bounded && (w.maxWrite > bitPackerBufferSize || w.calls > maxCalls) {
				t.Fatalf("writes = %d (max %d bytes), want at most %d bounded writes", w.calls, w.maxWrite, maxCalls)
			}
		})
	}
}

var errBitsSink = errors.New("bits sink failure")

func TestBitPackerShortWritesAndErrors(t *testing.T) {
	large := bitsFrames(bitPackerBufferSize*8+1, bitPackerBufferSize*8-7)
	small := bitsFrames(9, 7, 3)
	cases := []struct {
		name     string
		frames   []bitFrame
		allow    int
		writeErr error
		wantErr  error
	}{
		{"complete", large, -1, nil, nil},
		{"small short write", small, 1, nil, io.ErrShortWrite},
		{"small partial error", small, 1, errBitsSink, errBitsSink},
		{"zero bytes error", large, 0, errBitsSink, errBitsSink},
		{"chunk boundary short", large, bitPackerBufferSize + 3, nil, io.ErrShortWrite},
		{"chunk boundary error", large, bitPackerBufferSize + 3, errBitsSink, errBitsSink},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			want := refPack(tc.frames)
			w := &trackWriter{allow: tc.allow, err: tc.writeErr}
			p := &bitPacker{w: w}
			err := packFrames(p, tc.frames)
			if tc.wantErr == nil {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
			} else if !errors.Is(err, tc.wantErr) {
				t.Fatalf("error = %v, want %v", err, tc.wantErr)
			}
			got := w.buf.Bytes()
			if p.written != int64(len(got)) || !bytes.Equal(got, want[:len(got)]) ||
				(tc.wantErr == nil && !bytes.Equal(got, want)) ||
				(tc.allow >= 0 && tc.allow < len(want) && len(got) != tc.allow) {
				t.Fatalf("accepted %d bytes (written %d), allow %d, want %d", len(got), p.written, tc.allow, len(want))
			}
		})
	}
}

func benchFrames(width, height int) []bitFrame {
	samples := width * height
	return bitsFrames(samples, samples, samples, samples)
}

func benchPack(b *testing.B, frames []bitFrame, fileStage bool) {
	var f *os.File
	w := io.Discard
	if fileStage {
		var err error
		if f, err = os.CreateTemp("", "bits2-bitpacker-*"); err != nil {
			b.Fatal(err)
		}
		defer func() { _ = f.Close(); _ = os.Remove(f.Name()) }()
		w = f
	}
	input := int64(0)
	for _, fr := range frames {
		input += int64(len(fr.data))
	}
	b.ReportAllocs()
	b.SetBytes(input)
	for b.Loop() {
		if f != nil {
			if err := f.Truncate(0); err != nil {
				b.Fatal(err)
			}
			if _, err := f.Seek(0, io.SeekStart); err != nil {
				b.Fatal(err)
			}
		}
		p := bitPacker{w: w}
		for _, fr := range frames {
			if err := p.WriteSamples(fr.data, fr.samples); err != nil {
				b.Fatal(err)
			}
		}
		if err := p.Close(); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkBitPackerAligned(b *testing.B)            { benchPack(b, benchFrames(640, 480), false) }
func BenchmarkBitPackerUnaligned(b *testing.B)          { benchPack(b, benchFrames(641, 481), false) }
func BenchmarkBitPackerFileStageAligned(b *testing.B)   { benchPack(b, benchFrames(640, 480), true) }
func BenchmarkBitPackerFileStageUnaligned(b *testing.B) { benchPack(b, benchFrames(641, 481), true) }
