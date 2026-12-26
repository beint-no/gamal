package proxy

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var (
	errBodyTimeout  = errors.New("timed out waiting for request body")
	errBodyTooLarge = errors.New("maximum size exceeded")

	// Response buffers are reused; ones that grew past this are left to the garbage collector.
	maxPooledBuffer    = 128 << 10
	responseBufferPool = sync.Pool{New: func() any { return new(bufferedResponse) }}
)

// deadlineBody bounds how long a client may stall while sending a request body. Every read gets
// a fresh deadline, so an upload that keeps making progress is never cut off. On HTTP/1 the
// deadline stays armed between reads, which also bounds the drain net/http performs when a
// handler answers without reading the body.
type deadlineBody struct {
	io.ReadCloser
	controller *http.ResponseController
	timeout    time.Duration
	keepArmed  bool
	timedOut   atomic.Bool

	mu       sync.Mutex
	disabled bool
}

func newDeadlineBody(w http.ResponseWriter, r *http.Request, timeout time.Duration) *deadlineBody {
	b := &deadlineBody{
		ReadCloser: r.Body,
		controller: http.NewResponseController(w),
		timeout:    timeout,
		keepArmed:  r.ProtoMajor == 1,
	}
	if b.keepArmed {
		_ = b.controller.SetReadDeadline(time.Now().Add(timeout))
	}
	return b
}

func (b *deadlineBody) setDeadline(deadline time.Time) {
	b.mu.Lock()
	if !b.disabled {
		_ = b.controller.SetReadDeadline(deadline)
	}
	b.mu.Unlock()
}

// done stops further deadline updates before ServeHTTP returns, because http.Transport may keep
// reading the request body after the handler exits and net/http invalidates the ResponseWriter.
func (b *deadlineBody) done() {
	b.mu.Lock()
	b.disabled = true
	if !b.keepArmed {
		_ = b.controller.SetReadDeadline(time.Time{})
	}
	b.mu.Unlock()
}

func (b *deadlineBody) Read(p []byte) (int, error) {
	b.setDeadline(time.Now().Add(b.timeout))
	n, err := b.ReadCloser.Read(p)
	if err == io.EOF || !b.keepArmed {
		b.setDeadline(time.Time{})
	}
	if err != nil && err != io.EOF && (errors.Is(err, os.ErrDeadlineExceeded) || isTimeout(err)) {
		b.timedOut.Store(true)
		err = fmt.Errorf("%w: %w", errBodyTimeout, err)
	}
	return n, err
}

func (b *deadlineBody) Close() error {
	b.mu.Lock()
	b.disabled = true
	b.mu.Unlock()
	return b.ReadCloser.Close()
}

func bodyTimedOut(r *http.Request) bool {
	b, ok := r.Body.(*deadlineBody)
	return ok && b.timedOut.Load()
}

func hasBody(r *http.Request) bool {
	return r.ContentLength != 0 && r.Body != nil && r.Body != http.NoBody
}

// bufferedBody is a request body read in full before the app sees the request: up to maxMemory
// in memory, the rest in an unlinked temporary file. It is not pooled, because the transport
// may still read it after the handler has returned.
type bufferedBody struct {
	io.Reader
	memory []byte
	file   *os.File
}

// rewind makes a body held in memory readable from the start again. A body that spilled to
// disk cannot be read twice: the transport closes its file.
func (b *bufferedBody) rewind() bool {
	if b.file != nil {
		return false
	}
	b.Reader = bytes.NewReader(b.memory)
	return true
}

func (b *bufferedBody) Close() error {
	if b.file != nil {
		return b.file.Close()
	}
	return nil
}

func bufferRequestBody(r *http.Request, spillDir string, maxMemory, maxBody int64) (*bufferedBody, error) {
	if maxBody > 0 && r.ContentLength > maxBody {
		return nil, errBodyTooLarge
	}
	src := io.Reader(r.Body)
	var limited *io.LimitedReader
	if maxBody > 0 {
		limited = &io.LimitedReader{R: r.Body, N: maxBody + 1}
		src = limited
	}

	var mem bytes.Buffer
	if n := r.ContentLength; n > 0 && n <= maxMemory {
		mem.Grow(int(n) + bytes.MinRead)
	}
	body := &bufferedBody{Reader: &mem}
	switch _, err := io.CopyN(&mem, src, maxMemory); err {
	case io.EOF:
	case nil:
		// Memory is full; anything left goes to disk.
		file, written, err := spill(spillDir, src)
		if err != nil {
			return nil, err
		}
		if written > 0 {
			body = &bufferedBody{Reader: io.MultiReader(&mem, file), file: file}
		} else {
			file.Close()
		}
	default:
		return nil, err
	}
	if limited != nil && limited.N <= 0 {
		body.Close()
		return nil, errBodyTooLarge
	}
	body.memory = mem.Bytes()
	return body, nil
}

// spill copies src to a temporary file that is already unlinked, so it cannot outlive the
// process, and rewinds it for reading.
func spill(spillDir string, src io.Reader) (*os.File, int64, error) {
	file, err := os.CreateTemp(spillDir, "proxy-buffer-")
	if err != nil {
		return nil, 0, err
	}
	_ = os.Remove(file.Name())
	written, err := io.Copy(file, src)
	if err == nil {
		_, err = file.Seek(0, io.SeekStart)
	}
	if err != nil {
		file.Close()
		return nil, 0, err
	}
	return file, written, nil
}

// bufferedResponse holds an app's response until it is complete, so the app is done with the
// request as soon as it has produced the response, however slowly the client reads it. Event
// streams, interim responses and upgraded connections pass straight through.
type bufferedResponse struct {
	http.ResponseWriter
	spillDir  string
	maxMemory int64
	maxBody   int64

	mem         bytes.Buffer
	file        *os.File
	size        int64
	status      int
	wroteHeader bool
	streaming   bool
	hijacked    bool
	overflowed  bool
	failed      error
}

func newBufferedResponse(w http.ResponseWriter, spillDir string, maxMemory, maxBody int64) *bufferedResponse {
	b := responseBufferPool.Get().(*bufferedResponse)
	b.ResponseWriter = w
	b.spillDir = spillDir
	b.maxMemory = maxMemory
	b.maxBody = maxBody
	return b
}

func (b *bufferedResponse) WriteHeader(status int) {
	if status >= 100 && status < 200 && status != http.StatusSwitchingProtocols {
		b.ResponseWriter.WriteHeader(status)
		return
	}
	if b.wroteHeader {
		return
	}
	b.wroteHeader = true
	b.status = status
	contentType, _, _ := strings.Cut(b.Header().Get("Content-Type"), ";")
	if strings.EqualFold(strings.TrimSpace(contentType), "text/event-stream") {
		b.streaming = true
		b.ResponseWriter.WriteHeader(status)
	}
}

func (b *bufferedResponse) Write(p []byte) (int, error) {
	if !b.wroteHeader {
		b.WriteHeader(http.StatusOK)
	}
	if b.streaming {
		return b.ResponseWriter.Write(p)
	}
	if b.overflowed || b.failed != nil {
		return len(p), nil
	}
	if b.maxBody > 0 && b.size+int64(len(p)) > b.maxBody {
		// An error here would make the reverse proxy abort the connection; report the
		// overflow when the response is sent instead.
		b.overflowed = true
		return len(p), nil
	}
	b.size += int64(len(p))
	rest := p
	if b.file == nil {
		room := b.maxMemory - int64(b.mem.Len())
		if int64(len(rest)) <= room {
			b.mem.Write(rest)
			return len(p), nil
		}
		b.mem.Write(rest[:room])
		rest = rest[room:]
		file, err := os.CreateTemp(b.spillDir, "proxy-buffer-")
		if err != nil {
			b.failed = err
			return len(p), nil
		}
		_ = os.Remove(file.Name())
		b.file = file
	}
	if _, err := b.file.Write(rest); err != nil {
		b.failed = err
	}
	return len(p), nil
}

func (b *bufferedResponse) Flush() {
	if b.streaming {
		if f, ok := b.ResponseWriter.(http.Flusher); ok {
			f.Flush()
		}
	}
}

func (b *bufferedResponse) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h, ok := b.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, http.ErrNotSupported
	}
	conn, rw, err := h.Hijack()
	if err == nil {
		b.hijacked = true
	}
	return conn, rw, err
}

func (b *bufferedResponse) Unwrap() http.ResponseWriter { return b.ResponseWriter }

// send writes the held response to the client. It reports an error the client should see as a
// 500; a client that went away is not an error.
func (b *bufferedResponse) send() error {
	if b.hijacked || b.streaming {
		return nil
	}
	if b.overflowed {
		return errBodyTooLarge
	}
	if b.failed != nil {
		return b.failed
	}
	if b.wroteHeader {
		b.ResponseWriter.WriteHeader(b.status)
	}
	if b.mem.Len() > 0 {
		if _, err := b.ResponseWriter.Write(b.mem.Bytes()); err != nil {
			return nil
		}
	}
	if b.file != nil {
		if _, err := b.file.Seek(0, io.SeekStart); err != nil {
			return nil
		}
		buf := copyBufferPool.Get()
		_, _ = io.CopyBuffer(writerOnly{b.ResponseWriter}, b.file, buf)
		copyBufferPool.Put(buf)
	}
	return nil
}

// release returns the memory buffer for reuse. The response writer must not be used afterwards.
func (b *bufferedResponse) release() {
	if b.file != nil {
		b.file.Close()
	}
	if b.mem.Cap() <= maxPooledBuffer {
		b.mem.Reset()
		*b = bufferedResponse{mem: b.mem}
		responseBufferPool.Put(b)
	} else {
		*b = bufferedResponse{}
	}
}

// writerOnly hides ReadFrom, so io.CopyBuffer uses the buffer it is given.
type writerOnly struct{ io.Writer }
