package relay

import (
	"context"
	"io"
	"net"
	"sync"
	"time"
)

// lingerTimeout is how long input of a workload is still read and dropped after
// the gateway stopped taking it. Closing with unread input would reset the
// connection and could destroy the answer on its way to the workload.
const lingerTimeout = 5 * time.Second

type closeWriter interface{ CloseWrite() error }

// pipe copies between the workload and the gateway until both directions have
// ended. The end of one direction is passed on as a half-close. A connection
// that breaks instead of ending cuts both sides, and the workload sees a reset
// rather than a complete answer.
func (c *client) pipe(ctx context.Context, w net.Conn, g *stream) {
	var once sync.Once
	abort := func() {
		once.Do(func() {
			g.abort()
			if t, ok := w.(interface{ SetLinger(sec int) error }); ok {
				_ = t.SetLinger(0)
			}
			_ = w.Close()
		})
	}
	stop := context.AfterFunc(ctx, abort)
	defer stop()

	active := func() {}
	if c.IdleTimeout > 0 {
		idle := time.AfterFunc(c.IdleTimeout, abort)
		defer idle.Stop()
		active = func() { idle.Reset(c.IdleTimeout) }
	}

	var wg sync.WaitGroup
	wg.Go(func() {
		switch readErr, writeErr := forward(g, w, active); {
		case readErr != nil:
			abort()
		case writeErr != nil:
			_ = w.SetReadDeadline(time.Now().Add(lingerTimeout))
			_, _ = io.Copy(io.Discard, w)
		default:
			_ = g.CloseWrite()
		}
	})
	wg.Go(func() {
		switch readErr, writeErr := forward(w, g, active); {
		case readErr != nil:
			abort()
		case writeErr != nil:
			// The workload is gone; the other direction finds out.
		default:
			if cw, ok := w.(closeWriter); ok {
				_ = cw.CloseWrite()
			} else {
				_ = w.Close()
			}
		}
	})
	wg.Wait()
}

// forward copies src to dst until src ends, calling active for every chunk that
// went through. It tells a failure of src from one of dst; both are nil after a
// clean end of src.
func forward(dst io.Writer, src io.Reader, active func()) (readErr, writeErr error) {
	buf := make([]byte, 32*1024)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return nil, werr //nolint:wrapcheck // the caller only asks which side failed
			}
			active()
		}
		switch {
		case err == io.EOF:
			return nil, nil
		case err != nil:
			return err, nil //nolint:wrapcheck // the caller only asks which side failed
		}
	}
}
