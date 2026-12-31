package transcript

import (
	"bufio"
	"bytes"
	"context"
	"io"
)

// ReadFrame borrows the reader buffer until the next read. Length includes delimiters.
func ReadFrame(ctx context.Context, r *bufio.Reader, limit int64) ([]byte, error) {
	// A complete single fragment stays borrowed. For split lines, retain
	// disjoint owned fragments and flatten once after the delimiter or EOF.
	// This avoids repeatedly copying the whole prefix on slice growth.
	var parts [][]byte
	var size int64
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		chunk, err := r.ReadSlice(10)
		if limit <= 0 || limit > 1<<62 || int64(len(chunk))+size > limit+2 {
			return nil, ErrRecordTooLarge
		}
		if err == bufio.ErrBufferFull {
			parts = append(parts, bytes.Clone(chunk))
			size += int64(len(chunk))
			continue
		}
		buf := chunk
		if size != 0 {
			if size > int64(int(^uint(0)>>1)-len(chunk)) {
				return nil, ErrRecordTooLarge
			}
			buf = make([]byte, 0, int(size)+len(chunk))
			for _, part := range parts {
				if e := ctx.Err(); e != nil {
					return nil, e
				}
				buf = append(buf, part...)
			}
			buf = append(buf, chunk...)
		}
		if int64(len(bytes.TrimSuffix(bytes.TrimSuffix(buf, []byte{10}), []byte{13}))) > limit || err == io.EOF && int64(len(buf)) > limit {
			return nil, ErrRecordTooLarge
		}
		return buf, err
	}
}
