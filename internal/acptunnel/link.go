// Package acptunnel carries one Agent Client Protocol (ACP) session over a WebSocket.
//
// Text frames hold one JSON-RPC message each, in both directions. Binary frames tunnel
// TCP connections the agent opens to MCP servers that only the client can reach:
//
//	byte 0     operation (open, data, close)
//	bytes 1-4  stream id, big endian
//	bytes 5-   data
//
// The protocol knows nothing about the client, so any ACP client can use it.
package acptunnel

import (
	"encoding/binary"
	"errors"
	"net"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

const (
	// HeaderCwd is the upgrade response header with the agent's working directory.
	HeaderCwd = "X-Agy-Cwd"
	// HeaderTunnel is the upgrade response header with the agent-side base URL that
	// reaches the client through the tunnel.
	HeaderTunnel = "X-Agy-Tunnel"

	opOpen  byte = 1
	opData  byte = 2
	opClose byte = 3

	frameHeader  = 5
	streamBuffer = 32 * 1024
	streamQueue  = 64
	// pingEvery keeps proxies from closing a session that is quiet during a long tool call.
	pingEvery = 30 * time.Second
)

// Link is one end of a tunnel.
type Link struct {
	ws      *websocket.Conn
	writeMu sync.Mutex

	mu      sync.Mutex
	streams map[uint32]*stream
	nextID  uint32

	accept   chan net.Conn
	done     chan struct{}
	doneOnce sync.Once
}

type stream struct {
	conn     net.Conn
	in       chan []byte
	done     chan struct{}
	doneOnce sync.Once
}

// New wraps an established WebSocket. acceptStreams is set on the client, which receives
// the connections the agent opens.
func New(ws *websocket.Conn, acceptStreams bool) *Link {
	l := &Link{ws: ws, streams: make(map[uint32]*stream), done: make(chan struct{})}
	if acceptStreams {
		l.accept = make(chan net.Conn)
	}
	return l
}

// Send writes one JSON-RPC message.
func (l *Link) Send(message []byte) error {
	l.writeMu.Lock()
	defer l.writeMu.Unlock()
	return l.ws.WriteMessage(websocket.TextMessage, message)
}

// Run reads frames until the WebSocket ends or onMessage fails, then closes the link.
func (l *Link) Run(onMessage func([]byte) error) error {
	defer l.Close()
	go l.keepAlive()
	for {
		kind, data, errRead := l.ws.ReadMessage()
		if errRead != nil {
			return errRead
		}
		if kind == websocket.TextMessage {
			if errMessage := onMessage(data); errMessage != nil {
				return errMessage
			}
			continue
		}
		if len(data) < frameHeader {
			return errors.New("acp tunnel: short frame")
		}
		l.dispatch(data[0], binary.BigEndian.Uint32(data[1:frameHeader]), data[frameHeader:])
	}
}

// Open tunnels conn to the client.
func (l *Link) Open(conn net.Conn) error {
	l.mu.Lock()
	l.nextID++
	id := l.nextID
	l.mu.Unlock()
	if errWrite := l.writeFrame(opOpen, id, nil); errWrite != nil {
		return errors.Join(errWrite, conn.Close())
	}
	l.attach(id, conn)
	return nil
}

// CloseWith tells the peer why the session ended, then closes the link.
func (l *Link) CloseWith(code int, reason string) {
	if len(reason) > 120 {
		reason = reason[len(reason)-120:]
	}
	// WriteControl is safe next to other writers; the peer may already be gone.
	_ = l.ws.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(code, reason), time.Now().Add(time.Second))
	l.Close()
}

// Close ends the WebSocket and every tunneled connection.
func (l *Link) Close() {
	l.doneOnce.Do(func() {
		close(l.done)
		_ = l.ws.Close()
		l.mu.Lock()
		open := l.streams
		l.streams = nil
		l.mu.Unlock()
		for _, s := range open {
			s.stop()
		}
	})
}

// Listener returns the connections the agent opens, for http.Serve on the client.
func (l *Link) Listener() net.Listener { return listener{l} }

func (l *Link) keepAlive() {
	ticker := time.NewTicker(pingEvery)
	defer ticker.Stop()
	for {
		select {
		case <-l.done:
			return
		case <-ticker.C:
			if errPing := l.ws.WriteControl(websocket.PingMessage, nil, time.Now().Add(pingEvery)); errPing != nil {
				l.Close()
				return
			}
		}
	}
}

func (l *Link) dispatch(op byte, id uint32, data []byte) {
	if op == opOpen {
		if l.accept == nil {
			return
		}
		local, remote := net.Pipe()
		l.attach(id, local)
		go func() {
			select {
			case l.accept <- remote:
			case <-l.done:
				_ = remote.Close()
			}
		}()
		return
	}
	l.mu.Lock()
	s := l.streams[id]
	if op == opClose {
		delete(l.streams, id)
	}
	l.mu.Unlock()
	if s == nil {
		return
	}
	if op == opClose {
		// nil marks the end, so data queued before it is still delivered.
		data = nil
	} else if len(data) == 0 {
		return
	}
	select {
	case s.in <- data:
	case <-s.done:
	case <-l.done:
	}
}

func (l *Link) attach(id uint32, conn net.Conn) {
	s := &stream{conn: conn, in: make(chan []byte, streamQueue), done: make(chan struct{})}
	l.mu.Lock()
	if l.streams == nil {
		l.mu.Unlock()
		s.stop()
		return
	}
	l.streams[id] = s
	l.mu.Unlock()

	go func() {
		buf := make([]byte, streamBuffer)
		for {
			n, errRead := conn.Read(buf)
			if n > 0 {
				if errWrite := l.writeFrame(opData, id, buf[:n]); errWrite != nil {
					l.Close()
					return
				}
			}
			if errRead != nil {
				l.drop(id, s)
				return
			}
		}
	}()
	go func() {
		for {
			select {
			case data := <-s.in:
				if data == nil {
					s.stop()
					return
				}
				if _, errWrite := conn.Write(data); errWrite != nil {
					l.drop(id, s)
					return
				}
			case <-s.done:
				return
			}
		}
	}()
}

// drop ends a stream from this side and tells the peer once.
func (l *Link) drop(id uint32, s *stream) {
	l.mu.Lock()
	_, open := l.streams[id]
	delete(l.streams, id)
	l.mu.Unlock()
	s.stop()
	if open {
		if errWrite := l.writeFrame(opClose, id, nil); errWrite != nil {
			l.Close()
		}
	}
}

func (l *Link) writeFrame(op byte, id uint32, data []byte) error {
	frame := make([]byte, frameHeader+len(data))
	frame[0] = op
	binary.BigEndian.PutUint32(frame[1:], id)
	copy(frame[frameHeader:], data)
	l.writeMu.Lock()
	defer l.writeMu.Unlock()
	return l.ws.WriteMessage(websocket.BinaryMessage, frame)
}

func (s *stream) stop() {
	s.doneOnce.Do(func() {
		close(s.done)
		_ = s.conn.Close()
	})
}

type listener struct{ link *Link }

func (l listener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.link.accept:
		return conn, nil
	case <-l.link.done:
		return nil, net.ErrClosed
	}
}

func (l listener) Close() error { return nil }

func (l listener) Addr() net.Addr { return l.link.ws.LocalAddr() }
