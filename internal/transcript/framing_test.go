package transcript

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
)

func FuzzReadFrame(f *testing.F) {
	f.Add([]byte("a\r\nb\nend"))
	f.Fuzz(func(t *testing.T, b []byte) {
		r := bufio.NewReaderSize(bytes.NewReader(b), 16)
		for {
			line, e := ReadFrame(context.Background(), r, 4096)
			if errors.Is(e, ErrRecordTooLarge) {
				return
			}
			if !bytes.HasPrefix(b, line) {
				t.Fatal("frame mismatch")
			}
			b = b[len(line):]
			if e == io.EOF {
				if len(b) != 0 {
					t.Fatal("lost tail")
				}
				return
			}
			if e != nil || len(line) == 0 || line[len(line)-1] != 10 {
				t.Fatal("invalid delimiter")
			}
		}
	})
}

func BenchmarkFrame(b *testing.B) {
	data := bytes.Repeat(append(bytes.Repeat([]byte{65}, 74), 10), 50000)
	b.ReportAllocs()
	b.SetBytes(int64(len(data)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		r := bufio.NewReaderSize(bytes.NewReader(data), 65536)
		for j := 0; j < 50000; j++ {
			if _, err := ReadFrame(context.Background(), r, 4<<20); err != nil {
				b.Fatal(err)
			}
		}
	}
}
