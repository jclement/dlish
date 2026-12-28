package filing

import (
	"context"
	"crypto/sha256"
	"errors"
	"io/fs"
)

// ImportChecks lasts for one preview or one agreement. A batch can have
// hundreds of files of one size and time. Read each piece only once.
type ImportChecks map[Place]*importFile

type importFile struct {
	info fs.FileInfo
	sums [4]*[sha256.Size]byte
}

func (checks ImportChecks) lookup(p Place) (*importFile, error) {
	if f := checks[p]; f != nil {
		return f, nil
	}
	info, err := lstat(p)
	if err != nil {
		return nil, err
	}
	f := &importFile{info: info}
	checks[p] = f
	return f, nil
}

// Compare distinguishes a known alias from a possible alias on a share
// that gives two names for one file different file numbers.
func (checks ImportChecks) Compare(ctx context.Context, same SameFile, a, b Place) (alias, equal bool, err error) {
	x, err := checks.lookup(a)
	if err != nil {
		return false, false, err
	}
	y, err := checks.lookup(b)
	if errors.Is(err, fs.ErrNotExist) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	if same(x.info, y.info) {
		return true, false, nil
	}
	size := x.info.Size()
	if size != y.info.Size() || x.info.ModTime().Sub(y.info.ModTime()).Abs() > sameTime {
		return false, false, nil
	}
	const piece = 32 << 10
	for i, offset := range [...]int64{0, (size - piece) / 2, size - piece, 0} {
		length := int64(piece)
		if i == 3 {
			length = size
		} else if size <= 3*piece {
			continue
		}
		left, err := x.digest(ctx, a, i, offset, length)
		if err != nil {
			return false, false, err
		}
		right, err := y.digest(ctx, b, i, offset, length)
		if err != nil || left != right {
			return false, false, err
		}
	}
	return false, true, nil
}

func (f *importFile) digest(ctx context.Context, p Place, i int, offset, length int64) ([sha256.Size]byte, error) {
	if sum := f.sums[i]; sum != nil {
		return *sum, nil
	}
	var sum [sha256.Size]byte
	file, err := OpenFiled(p.Library, p.Path)
	if err != nil {
		return sum, err
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil || info.Size() != f.info.Size() || !info.ModTime().Equal(f.info.ModTime()) {
		return sum, errors.New("file changed during import")
	}
	h := sha256.New()
	buf := make([]byte, min(length, 64<<10))
	for length > 0 {
		if err := ctx.Err(); err != nil {
			return sum, err
		}
		n, err := file.ReadAt(buf[:min(length, int64(len(buf)))], offset)
		if err != nil {
			return sum, err
		}
		_, _ = h.Write(buf[:n])
		offset += int64(n)
		length -= int64(n)
	}
	h.Sum(sum[:0])
	f.sums[i] = &sum
	return sum, nil
}
