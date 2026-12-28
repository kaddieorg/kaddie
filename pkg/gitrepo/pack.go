package gitrepo

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/format/idxfile"
	"github.com/go-git/go-git/v5/plumbing/format/packfile"
)

// Indexing a pack holds whole objects in memory and a record of every object.
// The size of the pack bounds neither: an object can inflate a thousandfold.
const (
	maxObjectBytes = 64 << 20
	maxObjects     = 1 << 19
)

// storePack writes pack and its index to dir, laid out as a git directory.
// It doesn't use go-git's own pack writer, which leaves its files open when
// a pack is bad and can't refuse an object before inflating it.
func storePack(ctx context.Context, dir string, pack io.Reader, maxBytes int64) error {
	packs := filepath.Join(dir, "objects", "pack")
	if err := os.MkdirAll(packs, 0o700); err != nil {
		return err
	}
	root, err := os.OpenRoot(packs)
	if err != nil {
		return err
	}
	defer root.Close()
	const incoming = "incoming"
	checksum, index, err := writePack(ctx, root, incoming, pack, maxBytes)
	if err != nil {
		return err
	}
	name := "pack-" + checksum.String()
	if err := root.Rename(incoming, name+".pack"); err != nil {
		return err
	}
	f, err := root.OpenFile(name+".idx", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = idxfile.NewEncoder(f).Encode(index)
	return errors.Join(err, f.Close())
}

// writePack streams pack to the file name in root, then indexes it from there.
func writePack(ctx context.Context, root *os.Root, name string, pack io.Reader, maxBytes int64) (_ plumbing.Hash, _ *idxfile.MemoryIndex, err error) {
	f, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return plumbing.ZeroHash, nil, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	n, err := io.Copy(f, io.LimitReader(pack, maxBytes+1))
	if err != nil {
		return plumbing.ZeroHash, nil, err
	}
	if n > maxBytes {
		return plumbing.ZeroHash, nil, fmt.Errorf("the pack is %w of %d bytes", ErrTooLarge, maxBytes)
	}

	src := contextFile{ctx: ctx, f: f}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return plumbing.ZeroHash, nil, err
	}
	if err := checkObjects(src); err != nil {
		return plumbing.ZeroHash, nil, err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return plumbing.ZeroHash, nil, err
	}
	var index idxfile.Writer
	parser, err := packfile.NewParser(packfile.NewScanner(src), &index)
	if err != nil {
		return plumbing.ZeroHash, nil, err
	}
	checksum, err := parser.Parse()
	if err != nil {
		return plumbing.ZeroHash, nil, err
	}
	idx, err := index.Index()
	return checksum, idx, err
}

// contextFile stops the indexing, which takes no context, when ctx ends.
type contextFile struct {
	ctx context.Context
	f   *os.File
}

func (f contextFile) Read(p []byte) (int, error) {
	if err := f.ctx.Err(); err != nil {
		return 0, err
	}
	return f.f.Read(p)
}

func (f contextFile) Seek(offset int64, whence int) (int64, error) { return f.f.Seek(offset, whence) }

// checkObjects refuses a pack that would take too much memory to index. It
// inflates every object, but keeps none.
func checkObjects(pack io.ReadSeeker) error {
	s := packfile.NewScanner(pack)
	_, count, err := s.Header()
	if err != nil {
		return err
	}
	if count > maxObjects {
		return fmt.Errorf("the pack's object count is %w of %d", ErrTooLarge, maxObjects)
	}
	for range count {
		h, err := s.NextObjectHeader()
		if err != nil {
			return err
		}
		size := h.Length
		if h.Type.IsDelta() {
			var start prefix
			if _, _, err := s.NextObject(&start); err != nil {
				return err
			}
			size = max(size, start.targetSize())
		}
		if size > maxObjectBytes {
			return fmt.Errorf("an object in the pack is %w of %d bytes", ErrTooLarge, maxObjectBytes)
		}
	}
	return nil
}

// prefix keeps the start of what is written to it.
type prefix struct {
	b [2 * binary.MaxVarintLen64]byte
	n int
}

func (p *prefix) Write(b []byte) (int, error) {
	p.n += copy(p.b[p.n:], b)
	return len(b), nil
}

// targetSize is the size of the object a delta makes. A delta starts with the
// size of its base and then this one; a malformed one is left to the parser.
func (p *prefix) targetSize() int64 {
	_, n := binary.Uvarint(p.b[:p.n])
	if n <= 0 {
		return 0
	}
	size, _ := binary.Uvarint(p.b[n:p.n])
	return int64(min(size, maxObjectBytes+1))
}
