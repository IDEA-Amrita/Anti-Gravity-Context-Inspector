package transcript

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
)

const framingBufferBytes = 64 << 10

type framedRecord struct {
	offset     int64
	data       []byte
	terminated bool
}

func streamJSONL(ctx context.Context, r io.Reader, maxRecordBytes int64, visit func(framedRecord) error) error {
	return streamJSONLRange(ctx, r, 0, maxRecordBytes, ErrRecordTooLarge, "compact transcript", visit)
}

func streamJSONLRange(
	ctx context.Context,
	r io.Reader,
	baseOffset int64,
	maxRecordBytes int64,
	recordLimitError error,
	source string,
	visit func(framedRecord) error,
) error {
	reader := bufio.NewReaderSize(r, framingBufferBytes)
	offset := baseOffset
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		start := offset
		var record []byte
		var consumed int64
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			chunk, err := reader.ReadSlice('\n')
			consumed += int64(len(chunk))
			if int64(len(record))+int64(len(chunk)) > maxRecordBytes+2 {
				return fmt.Errorf("%w at byte %d (limit %d bytes)", recordLimitError, start, maxRecordBytes)
			}
			record = appendFramingBytes(record, chunk, int(maxRecordBytes)+2)
			switch {
			case err == nil:
				record = record[:len(record)-1]
				if len(record) > 0 && record[len(record)-1] == '\r' {
					record = record[:len(record)-1]
				}
				if int64(len(record)) > maxRecordBytes {
					return fmt.Errorf("%w at byte %d (limit %d bytes)", recordLimitError, start, maxRecordBytes)
				}
				if err := visit(framedRecord{offset: start, data: record, terminated: true}); err != nil {
					return err
				}
				offset += consumed
				goto next
			case errors.Is(err, bufio.ErrBufferFull):
				continue
			case errors.Is(err, io.EOF):
				if len(record) == 0 {
					return nil
				}
				if int64(len(record)) > maxRecordBytes {
					return fmt.Errorf("%w at byte %d (limit %d bytes)", recordLimitError, start, maxRecordBytes)
				}
				return visit(framedRecord{offset: start, data: record, terminated: false})
			default:
				return fmt.Errorf("read %s at byte %d: %w", source, start, err)
			}
		}
	next:
	}
}

func appendFramingBytes(dst, src []byte, maximum int) []byte {
	need := len(dst) + len(src)
	if need > cap(dst) {
		capacity := cap(dst) * 2
		if capacity < framingBufferBytes {
			capacity = framingBufferBytes
		}
		if capacity < need {
			capacity = need
		}
		if capacity > maximum {
			capacity = maximum
		}
		next := make([]byte, len(dst), capacity)
		copy(next, dst)
		dst = next
	}
	return append(dst, src...)
}
