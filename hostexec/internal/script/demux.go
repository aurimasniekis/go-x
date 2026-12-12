package script

import (
	"bytes"
	"errors"
	"fmt"
	"io"
)

const chunk = 32 * 1024

// SkipToMarker copies src to dst, leaving out everything up to and
// including the first occurrence of marker followed by a newline. It
// reports whether the marker was found; without it nothing is written.
// If dst fails, SkipToMarker keeps draining src so the writer on the other
// end never blocks, and returns the write error at EOF.
func SkipToMarker(dst io.Writer, src io.Reader, marker string) (found bool, err error) {
	need := []byte(marker + "\n")
	keep := len(need) - 1
	var window []byte
	buf := make([]byte, chunk)
	for {
		n, rerr := src.Read(buf)
		if n > 0 {
			window = append(window, buf[:n]...)
			if i := bytes.Index(window, need); i >= 0 {
				return true, forward(dst, window[i+len(need):], src)
			}
			if len(window) > keep {
				window = append(window[:0], window[len(window)-keep:]...)
			}
		}
		if rerr != nil {
			return false, eofOK(rerr)
		}
	}
}

// ReadStatus reads src up to the end of the first line that contains
// marker followed by a space, and returns the rest of that line (the
// status, such as "pid 42"). Bytes before the marker are written to pre;
// bytes after the line that were already read are returned in rest. At
// EOF without a status it returns "" and a nil error.
func ReadStatus(src io.Reader, marker string, pre io.Writer) (status string, rest []byte, err error) {
	need := []byte(marker + " ")
	keep := len(need) - 1
	var window []byte // bytes not yet written to pre
	buf := make([]byte, chunk)
	for {
		n, rerr := src.Read(buf)
		if n > 0 {
			window = append(window, buf[:n]...)
			if i := bytes.Index(window, need); i >= 0 {
				if j := bytes.IndexByte(window[i:], '\n'); j >= 0 {
					_, _ = pre.Write(window[:i])
					line := window[i+len(need) : i+j]
					return string(line), bytes.Clone(window[i+j+1:]), nil
				}
				// The status line is incomplete: keep it all.
				if i > 0 {
					_, _ = pre.Write(window[:i])
					window = append(window[:0], window[i:]...)
				}
			} else if len(window) > keep {
				_, _ = pre.Write(window[:len(window)-keep])
				window = append(window[:0], window[len(window)-keep:]...)
			}
		}
		if rerr != nil {
			_, _ = pre.Write(window)
			return "", nil, eofOK(rerr)
		}
	}
}

// Forward writes head and then the rest of src to dst. Like
// [SkipToMarker], it drains src after a write error and returns that error
// at EOF.
func Forward(dst io.Writer, head []byte, src io.Reader) error {
	return forward(dst, head, src)
}

func forward(dst io.Writer, head []byte, src io.Reader) error {
	var werr error
	if len(head) > 0 {
		_, werr = dst.Write(head)
	}
	buf := make([]byte, chunk)
	for {
		n, rerr := src.Read(buf)
		if n > 0 && werr == nil {
			_, werr = dst.Write(buf[:n])
		}
		if rerr != nil {
			if !errors.Is(rerr, io.EOF) {
				return fmt.Errorf("read: %w", rerr)
			}
			if werr != nil {
				return fmt.Errorf("write: %w", werr)
			}
			return nil
		}
	}
}

func eofOK(err error) error {
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}
