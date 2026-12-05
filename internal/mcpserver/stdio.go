package mcpserver

import (
	"bytes"
	"encoding/json"
	"io"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// StdioTransport is the stdio transport of `any-rag mcp`. The SDK's
// IOTransport closes the connection as soon as the reader reports EOF, so the
// replies to requests still running are lost when a client pipes its requests
// and closes stdin. This transport holds EOF back until every request read so
// far has its response written (or was cancelled), so `printf ... | any-rag
// mcp` answers everything it read.
func StdioTransport(in io.Reader, out io.Writer) mcp.Transport {
	p := &pending{ids: map[jsonrpc.ID]bool{}}
	p.cond = sync.NewCond(&p.mu)
	return &mcp.IOTransport{
		Reader: &drainReader{in: in, p: p},
		Writer: &trackWriter{out: out, p: p},
	}
}

// pending is the set of request IDs read but not yet answered.
type pending struct {
	mu     sync.Mutex
	cond   *sync.Cond
	ids    map[jsonrpc.ID]bool
	closed bool
}

func (p *pending) set(id jsonrpc.ID, on bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if on {
		p.ids[id] = true
		return
	}
	delete(p.ids, id)
	p.cond.Broadcast()
}

// wait blocks until no request is pending or the transport is closed.
func (p *pending) wait() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for len(p.ids) > 0 && !p.closed {
		p.cond.Wait()
	}
}

func (p *pending) close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	p.cond.Broadcast()
}

// lines splits a byte stream into newline-delimited frames.
type lines struct{ buf []byte }

func (l *lines) feed(b []byte, frame func([]byte)) {
	l.buf = append(l.buf, b...)
	for {
		i := bytes.IndexByte(l.buf, '\n')
		if i < 0 {
			return
		}
		frame(l.buf[:i])
		l.buf = l.buf[i+1:]
	}
}

func (l *lines) flush(frame func([]byte)) {
	frame(l.buf)
	l.buf = nil
}

// messages decodes one frame: a single message or a batch. Frames that do not
// decode are skipped; the SDK answers or rejects them itself.
func messages(frame []byte) []jsonrpc.Message {
	frame = bytes.TrimSpace(frame)
	raws := []json.RawMessage{frame}
	if len(frame) > 0 && frame[0] == '[' {
		if json.Unmarshal(frame, &raws) != nil {
			return nil
		}
	}
	var out []jsonrpc.Message
	for _, raw := range raws {
		if m, err := jsonrpc.DecodeMessage(raw); err == nil {
			out = append(out, m)
		}
	}
	return out
}

type drainReader struct {
	in    io.Reader
	p     *pending
	lines lines
}

// Read registers each incoming call before the SDK sees it and forgets a call
// the client cancels. At EOF it waits for the pending calls to be answered.
func (r *drainReader) Read(b []byte) (int, error) {
	n, err := r.in.Read(b)
	r.lines.feed(b[:n], r.frame)
	if err == io.EOF {
		if n > 0 {
			// The SDK must decode these bytes before EOF can be held back.
			return n, nil
		}
		r.lines.flush(r.frame)
		r.p.wait()
	}
	return n, err
}

func (r *drainReader) frame(f []byte) {
	for _, m := range messages(f) {
		req, ok := m.(*jsonrpc.Request)
		if !ok {
			continue
		}
		if req.ID.IsValid() {
			r.p.set(req.ID, true)
			continue
		}
		if req.Method == "notifications/cancelled" {
			var params struct {
				RequestID any `json:"requestId"`
			}
			if json.Unmarshal(req.Params, &params) == nil {
				if id, err := jsonrpc.MakeID(params.RequestID); err == nil && id.IsValid() {
					r.p.set(id, false)
				}
			}
		}
	}
}

// Close releases a Read waiting at EOF; the SDK calls it when the session
// ends for any other reason (a signal, a write error).
func (r *drainReader) Close() error {
	r.p.close()
	return nil
}

type trackWriter struct {
	out   io.Writer
	p     *pending
	mu    sync.Mutex
	lines lines
}

// Write forwards a frame and marks the calls it answers as done.
func (w *trackWriter) Write(b []byte) (int, error) {
	n, err := w.out.Write(b)
	if err != nil {
		// The session ends on a write error; nothing more will be answered.
		w.p.close()
		return n, err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.lines.feed(b, func(f []byte) {
		for _, m := range messages(f) {
			if resp, ok := m.(*jsonrpc.Response); ok {
				w.p.set(resp.ID, false)
			}
		}
	})
	return n, nil
}

// Close does not close the underlying writer: stdout belongs to the process.
func (w *trackWriter) Close() error { return nil }
