package server

import (
	"encoding/json"
	"net/http"

	"ellie/internal/protocol"
)

// RPCRequest is the body of POST /rpc: the same call a request frame makes.
type RPCRequest struct {
	Method string          `json:"method"`
	Target protocol.Path   `json:"target,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
}

// RPCResult is the body of a successful POST /rpc answer. A failed call is
// answered with {"error": {...}} and the HTTP status for its code.
type RPCResult struct {
	Result json.RawMessage `json:"result"`
}

// handleRPC makes one call, so the protocol can be driven with curl.
func (s *Server) handleRPC(w http.ResponseWriter, r *http.Request) {
	var req RPCRequest
	if err := decodeBody(r, &req); err != nil {
		s.writeError(w, err)
		return
	}
	if req.Method == "" || req.Method == protocol.MethodConnect {
		s.writeError(w, protocol.Errorf(protocol.CodeBadRequest, "method is required, and connect is only for WebSocket connections"))
		return
	}
	if err := req.Target.Validate(); err != nil {
		s.writeError(w, protocol.Errorf(protocol.CodeBadRequest, "%v", err))
		return
	}
	res, err := s.gw.Call(r.Context(), protocol.Request{Method: req.Method, Target: req.Target, Params: req.Params})
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, RPCResult{Result: res})
}
