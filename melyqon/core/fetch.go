package core

import (
	"context"
	"errors"
	"io"
	"sync"
	"time"

	"github.com/rclone/rclone/fs"
)

// prefetchReader is an io.ReadSeeker over a remote object that hides the
// per-connection throttling cloud hosts apply. It fetches the file in ranged
// chunks over several connections at once, ahead of the reader, and hands the
// bytes back in order.
//
//   - Ramp-up: the first chunk is small and chunks/connections grow while the
//     reads stay sequential. A video starts quickly, a full download reaches
//     full speed after a few MB, and a tiny random read (Android's file
//     provider asks for ~128 KB at a time) wastes almost nothing.
//   - Seek discards the window and ramps again from the new position.
//   - Every chunk is retried; if the download link has gone stale the object
//     is re-resolved once.
//   - A global limit keeps all readers together under a polite number of
//     simultaneous connections.
type prefetchReader struct {
	ctx     context.Context
	cancel  context.CancelFunc
	obj     fs.Object
	refresh func() (fs.Object, error) // re-resolve the object (fresh link)
	size    int64
	prof    fetchProfile

	mu       sync.Mutex
	pos      int64     // next byte the caller will read
	q        []*pchunk // in-order window of scheduled chunks
	nextOff  int64     // offset of the next chunk to schedule
	nextSize int64     // size of the next chunk to schedule
	depth    int       // current parallelism
	consumed int       // chunks consumed since the last seek (drives ramp-up)
	closed   bool
}

type pchunk struct {
	off, n int64
	buf    []byte
	err    error
	done   chan struct{}
}

// fetchProfile says how eagerly to read ahead.
type fetchProfile struct {
	first, max int64 // first chunk size, and the size chunks ramp up to
	start      int   // connections opened immediately
	streams    int   // most connections at once
	rampEvery  int   // add a connection every N consumed chunks
}

// Tunables (variables so tests can shrink them).
var (
	// Streaming / seeking (video, Android file provider): gentle, because a
	// player or provider may only want a few KB and then jump elsewhere.
	prefetchFirst   int64 = 256 << 10
	prefetchMax     int64 = 4 << 20
	prefetchStreams       = 6
	// Whole-file downloads: we know every byte will be read, so open many
	// connections at once from the very first byte.
	dlChunk   int64 = 2 << 20
	dlStreams       = 8

	fetchSem  = make(chan struct{}, 24) // all readers combined
	chunkBufs = sync.Pool{}
)

func streamProfile() fetchProfile {
	return fetchProfile{first: prefetchFirst, max: prefetchMax, start: 1, streams: prefetchStreams, rampEvery: 2}
}

func downloadProfile() fetchProfile {
	return fetchProfile{first: dlChunk, max: dlChunk, start: dlStreams, streams: dlStreams, rampEvery: 1}
}

func getBuf(n int64) []byte {
	if b, ok := chunkBufs.Get().([]byte); ok && int64(cap(b)) >= n {
		return b[:n]
	}
	c := n
	if c < prefetchMax {
		c = prefetchMax
	}
	if c < dlChunk {
		c = dlChunk
	}
	return make([]byte, n, c)
}

func newPrefetchReader(ctx context.Context, obj fs.Object, refresh func() (fs.Object, error), prof fetchProfile) *prefetchReader {
	cctx, cancel := context.WithCancel(ctx)
	if prof.start < 1 {
		prof.start = 1
	}
	if prof.rampEvery < 1 {
		prof.rampEvery = 1
	}
	return &prefetchReader{ctx: cctx, cancel: cancel, obj: obj, refresh: refresh, size: obj.Size(),
		prof: prof, nextSize: prof.first, depth: prof.start}
}

// schedule tops the window up to the current depth. Caller holds mu.
func (p *prefetchReader) schedule() {
	for len(p.q) < p.depth && p.nextOff < p.size && !p.closed {
		n := p.nextSize
		if p.nextOff+n > p.size {
			n = p.size - p.nextOff
		}
		c := &pchunk{off: p.nextOff, n: n, done: make(chan struct{})}
		p.q = append(p.q, c)
		p.nextOff += n
		if p.nextSize < p.prof.max {
			p.nextSize *= 2
			if p.nextSize > p.prof.max {
				p.nextSize = p.prof.max
			}
		}
		go p.fetch(c)
	}
}

func (p *prefetchReader) fetch(c *pchunk) {
	defer close(c.done)
	select {
	case fetchSem <- struct{}{}:
		defer func() { <-fetchSem }()
	case <-p.ctx.Done():
		c.err = p.ctx.Err()
		return
	}
	buf := getBuf(c.n)
	var err error
	refreshed := false
	for attempt := 0; attempt < 4; attempt++ {
		if attempt > 0 {
			select {
			case <-time.After(time.Duration(attempt) * 400 * time.Millisecond):
			case <-p.ctx.Done():
				c.err = p.ctx.Err()
				return
			}
		}
		p.mu.Lock()
		obj := p.obj
		p.mu.Unlock()
		var rc io.ReadCloser
		rc, err = obj.Open(p.ctx, &fs.RangeOption{Start: c.off, End: c.off + c.n - 1})
		if err == nil {
			_, err = io.ReadFull(rc, buf)
			_ = rc.Close()
			if err == nil {
				c.buf = buf
				return
			}
		}
		if p.ctx.Err() != nil {
			c.err = p.ctx.Err()
			return
		}
		if !refreshed && p.refresh != nil { // the download link may have expired
			refreshed = true
			if fresh, rerr := p.refresh(); rerr == nil {
				p.mu.Lock()
				p.obj = fresh
				p.mu.Unlock()
			}
		}
	}
	c.err = err
}

func (p *prefetchReader) Read(b []byte) (int, error) {
	if len(b) == 0 {
		return 0, nil
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return 0, errors.New("reader closed")
	}
	if p.pos >= p.size {
		p.mu.Unlock()
		return 0, io.EOF
	}
	if len(p.q) == 0 {
		p.nextOff = p.pos
		p.schedule()
	}
	head := p.q[0]
	p.mu.Unlock()

	select {
	case <-head.done:
	case <-p.ctx.Done():
		return 0, p.ctx.Err()
	}
	if head.err != nil {
		return 0, head.err
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.q) == 0 || p.q[0] != head { // a Seek replaced the window meanwhile
		return 0, errors.New("reader moved during read")
	}
	rel := p.pos - head.off
	n := copy(b, head.buf[rel:])
	p.pos += int64(n)
	if rel+int64(n) >= head.n { // chunk fully consumed
		chunkBufs.Put(head.buf[:0])
		head.buf = nil
		p.q = p.q[1:]
		p.consumed++
		if p.depth < p.prof.streams && p.consumed%p.prof.rampEvery == 0 {
			p.depth++ // sequential reading: open another connection
		}
		p.schedule()
	}
	return n, nil
}

func (p *prefetchReader) Seek(offset int64, whence int) (int64, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var target int64
	switch whence {
	case io.SeekStart:
		target = offset
	case io.SeekCurrent:
		target = p.pos + offset
	case io.SeekEnd:
		target = p.size + offset
	default:
		return 0, errors.New("bad whence")
	}
	if target < 0 {
		return 0, errors.New("negative position")
	}
	if target == p.pos {
		return target, nil
	}
	// Moving: drop the window and ramp up again from the new place.
	p.dropWindow()
	p.pos = target
	p.nextSize = p.prof.first
	p.depth = p.prof.start
	p.consumed = 0
	return target, nil
}

// dropWindow forgets scheduled chunks. In-flight fetches finish into buffers
// that are simply garbage collected. Caller holds mu.
func (p *prefetchReader) dropWindow() {
	p.q = nil // never touch a chunk's fields here: its fetch goroutine may still own them
}

func (p *prefetchReader) Close() error {
	p.mu.Lock()
	p.closed = true
	p.dropWindow()
	p.mu.Unlock()
	p.cancel()
	return nil
}
