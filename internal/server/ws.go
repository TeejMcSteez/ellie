package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"

	"ellie/internal/protocol"
)

const (
	connectTimeout = 10 * time.Second // to send the connect request
	writeTimeout   = 10 * time.Second // per frame; a client slower than this is dropped
	maxInFlight    = 16               // calls one connection may have running at once
)

// handleWS serves the protocol on one WebSocket connection. The first frame
// must be a connect request; after it the client may send requests, which
// run concurrently and are answered in the order they finish, and it
// receives every event the gateway publishes.
func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	// Accept refuses an Origin that does not match the host, so pages on
	// other sites cannot open a connection with the cookie.
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		s.log.Debug("websocket accept", "err", err)
		return // Accept has answered the request
	}
	defer func() { _ = conn.CloseNow() }()
	conn.SetReadLimit(maxBody)

	err = s.serveConn(r.Context(), conn)
	switch status := websocket.CloseStatus(err); {
	case err == nil, status == websocket.StatusNormalClosure, status == websocket.StatusGoingAway:
		_ = conn.Close(websocket.StatusNormalClosure, "")
	case errors.Is(err, errProtocol):
		s.log.Debug("websocket: client broke the protocol", "err", err)
		_ = conn.Close(websocket.StatusPolicyViolation, err.Error())
	default:
		s.log.Debug("websocket closed", "err", err)
	}
}

// errProtocol marks a client that sent something that cannot be answered.
var errProtocol = errors.New("protocol error")

func (s *Server) serveConn(ctx context.Context, conn *websocket.Conn) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	if err := s.handshake(ctx, conn); err != nil {
		return err
	}
	events, err := s.gw.Events(ctx)
	if err != nil {
		return fmt.Errorf("subscribe: %w", err)
	}

	out := make(chan protocol.Frame, maxInFlight)
	writerDone := make(chan error, 1)
	go func() {
		writerDone <- s.writeLoop(ctx, conn, out, events)
		cancel() // a failed write ends the connection, which ends the read below
	}()

	var calls sync.WaitGroup
	sem := make(chan struct{}, maxInFlight)
	readErr := s.readLoop(ctx, conn, func(f protocol.Frame) {
		sem <- struct{}{}
		calls.Go(func() {
			defer func() { <-sem }()
			res, err := s.gw.Call(ctx, f.Request())
			select {
			case out <- protocol.NewResponseFrame(f.ID, res, err):
			case <-ctx.Done():
			}
		})
	})
	cancel()
	calls.Wait()
	// A failed write ends the read with a canceled context, so the write's
	// error says more; otherwise the read's error says how the client left.
	if writeErr := <-writerDone; writeErr != nil {
		return writeErr
	}
	return readErr
}

// handshake answers the connect request that must open every connection.
func (s *Server) handshake(ctx context.Context, conn *websocket.Conn) error {
	readCtx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	f, err := readFrame(readCtx, conn)
	if err != nil {
		return err
	}
	if f.Type != protocol.TypeRequest || f.Method != protocol.MethodConnect {
		return fmt.Errorf("%w: the first frame must be a connect request", errProtocol)
	}
	var p protocol.ConnectParams
	dec := json.NewDecoder(bytes.NewReader(f.Params))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil || p.Protocol != protocol.Version {
		perr := protocol.Errorf(protocol.CodeBadRequest, "this gateway speaks protocol version %d", protocol.Version)
		_ = writeFrame(ctx, conn, protocol.NewResponseFrame(f.ID, nil, perr))
		return fmt.Errorf("%w: %w", errProtocol, perr)
	}
	res, err := json.Marshal(protocol.ConnectResult{Protocol: protocol.Version, GatewayID: s.gatewayID, Instances: s.gw.Instances()})
	if err != nil {
		return err
	}
	return writeFrame(ctx, conn, protocol.NewResponseFrame(f.ID, res, nil))
}

// readLoop passes each request to call until the connection ends. A frame
// that is not a valid request ends the connection.
func (s *Server) readLoop(ctx context.Context, conn *websocket.Conn, call func(protocol.Frame)) error {
	for {
		f, err := readFrame(ctx, conn)
		if err != nil {
			return err
		}
		if f.Type != protocol.TypeRequest || f.Method == protocol.MethodConnect {
			return fmt.Errorf("%w: only requests other than connect may follow connect", errProtocol)
		}
		call(f)
	}
}

// writeLoop sends responses and events until ctx ends or a write fails.
func (s *Server) writeLoop(ctx context.Context, conn *websocket.Conn, out <-chan protocol.Frame, events <-chan protocol.Event) error {
	for {
		var f protocol.Frame
		select {
		case <-ctx.Done():
			return nil
		case f = <-out:
		case e, ok := <-events:
			if !ok {
				return nil
			}
			f = protocol.NewEventFrame(e)
		}
		if err := writeFrame(ctx, conn, f); err != nil {
			return err
		}
	}
}

func readFrame(ctx context.Context, conn *websocket.Conn) (protocol.Frame, error) {
	typ, data, err := conn.Read(ctx)
	if err != nil {
		return protocol.Frame{}, err
	}
	var f protocol.Frame
	if typ != websocket.MessageText {
		return f, fmt.Errorf("%w: frames are sent as text", errProtocol)
	}
	if err := json.Unmarshal(data, &f); err != nil {
		return f, fmt.Errorf("%w: %w", errProtocol, err)
	}
	if err := f.Validate(); err != nil {
		return f, fmt.Errorf("%w: %w", errProtocol, err)
	}
	return f, nil
}

func writeFrame(ctx context.Context, conn *websocket.Conn, f protocol.Frame) error {
	data, err := json.Marshal(f)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	return conn.Write(ctx, websocket.MessageText, data)
}
