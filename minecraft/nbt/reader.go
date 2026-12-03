package nbt

import (
	"bytes"
	"io"
)

// offsetReader is a wrapper around an io.Reader, used to track the offset (amount of bytes read) of the data
// that is being read, so that errors may have offset data.
type offsetReader struct {
	Reader *bytes.Buffer
	off    int64
	buf    [8]byte

	// limit, when non-zero, is the most bytes, read plus charged, that untrusted decoding may account for.
	limit int64
	// charged is the accounting added on top of the bytes read when decoding untrusted data.
	charged int64

	// ReadByte is a function provided by offsetReader if the io.Reader does not implement io.ByteReader.
	ReadByte func() (byte, error)
	// Next is a function provided by offsetReader if the io.Reader does not have a Next method.
	Next func(n int) []byte
}

// newOffsetReader returns a new offset reader for the io.Reader passed, setting the ReadByte and Next
// functions as appropriate for that particular reader.
func newOffsetReader(r io.Reader) *offsetReader {
	reader := &offsetReader{Reader: r.(*bytes.Buffer)}
	if byteReader, ok := r.(io.ByteReader); ok {
		reader.ReadByte = func() (byte, error) {
			b, err := byteReader.ReadByte()
			if err == nil {
				reader.off++
			}
			return b, err
		}
	} else {
		reader.ReadByte = func() (byte, error) {
			data := make([]byte, 1)
			n, err := io.ReadAtLeast(reader, data, 1)
			if n == 1 && err == nil {
				reader.off++
			}
			return data[0], err
		}
	}
	if r, ok := r.(interface {
		Next(n int) []byte
	}); ok {
		reader.Next = func(n int) []byte {
			data := r.Next(n)
			reader.off += int64(len(data))
			return data
		}
	} else {
		reader.Next = func(n int) []byte {
			data := make([]byte, n)
			_, _ = io.ReadAtLeast(reader, data, n)
			return data
		}
	}
	return reader
}

// Read reads from the io.Reader and increases the reader's offset by exactly n.
// used returns the bytes read plus those charged, the amount counted against limit.
func (b *offsetReader) used() int64 {
	return b.off + b.charged
}

// charge accounts n bytes against limit when decoding untrusted data, and reports whether limit still holds.
func (b *offsetReader) charge(n int64) error {
	if b.limit == 0 {
		return nil
	}
	b.charged += n
	if b.used() > b.limit {
		return BudgetExhaustedError{}
	}
	return nil
}

// reserve charges the storage of count values of size bytes each before it is allocated, without
// overflowing however large count and size are.
func (b *offsetReader) reserve(count int32, size int64) error {
	if b.limit == 0 || size == 0 {
		return nil
	}
	if int64(count) > (b.limit-b.used())/size {
		return BudgetExhaustedError{}
	}
	return b.charge(int64(count) * size)
}

// overLimit reports an error if the bytes read and charged so far passed limit.
func (b *offsetReader) overLimit() error {
	if b.limit > 0 && b.used() > b.limit {
		return BudgetExhaustedError{}
	}
	return nil
}

// checkAvailable reports an error, before a buffer for n bytes is allocated, when they are not left in the
// buffered payload or, for untrusted data, would not fit in what is left of limit.
func (b *offsetReader) checkAvailable(n int64, op string) error {
	if n > int64(b.Reader.Len()) {
		return BufferOverrunError{Op: op}
	}
	if b.limit > 0 && n > b.limit-b.used() {
		return BudgetExhaustedError{}
	}
	return nil
}

// checkBudget reports an error when, decoding untrusted data, count elements of unit accounted bytes each do
// not fit in what is left of limit. It is checked before allocating for a declared element count.
func (b *offsetReader) checkBudget(count int32, unit int64) error {
	if b.limit > 0 && int64(count)*unit > b.limit-b.used() {
		return BudgetExhaustedError{}
	}
	return nil
}

func (b *offsetReader) Read(p []byte) (n int, err error) {
	n, err = io.ReadAtLeast(b.Reader, p, len(p))
	b.off += int64(n)
	return
}
