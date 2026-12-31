// Package capped bounds what a render may print.
package capped

import "bytes"

// Buffer keeps the first Max bytes written to it. It takes the rest without
// an error, so that the writer doesn't fail for another reason than its size.
type Buffer struct {
	Max      int64
	Exceeded bool
	kept     bytes.Buffer
}

func (b *Buffer) Write(p []byte) (int, error) {
	n := len(p)
	if left := b.Max - int64(b.kept.Len()); int64(n) > left {
		b.Exceeded = true
		p = p[:left]
	}
	b.kept.Write(p)
	return n, nil
}

func (b *Buffer) Bytes() []byte { return b.kept.Bytes() }
