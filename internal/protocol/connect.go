package protocol

// Version is the protocol version this build speaks. It changes only when a
// change would break a client written against the previous version.
const Version = 1

// MethodConnect is the method of the first request on every connection.
// No other request is answered before it succeeds.
const MethodConnect = "connect"

// ConnectParams are the params of a connect request. Sign-in happens on the
// HTTP request that opens the connection, before this frame is read.
type ConnectParams struct {
	Protocol int `json:"protocol"` // must equal Version
}

// ConnectResult answers a connect request.
type ConnectResult struct {
	Protocol  int    `json:"protocol"`
	GatewayID string `json:"gatewayId"`
}
