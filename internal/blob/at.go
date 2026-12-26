package blob

import (
	"io"
	"sync"
)

// At reads at offsets from something that may only be able to seek.
func At(r io.ReadSeeker) io.ReaderAt {
	if a, ok := r.(io.ReaderAt); ok {
		return a
	}
	return &place{r: r}
}

type place struct {
	sync.Mutex
	r io.ReadSeeker
}

func (p *place) ReadAt(b []byte, at int64) (int, error) {
	p.Lock()
	defer p.Unlock()
	if _, err := p.r.Seek(at, io.SeekStart); err != nil {
		return 0, err
	}
	n, err := io.ReadFull(p.r, b)
	if err == io.ErrUnexpectedEOF {
		err = io.EOF
	}
	return n, err
}
