// Package jsonrpc is the JSON-RPC 2.0 connection the kernel uses to talk to
// plugins and local clients.
//
// A Conn runs over one pair of byte streams and carries one JSON message per
// line, at most MaxMessageSize bytes. Both ends may send requests,
// responses and notifications at the same time.
//
// Messages are decoded with the rules of the value model (package value):
// invalid UTF-8, unpaired surrogates and duplicate member names are a parse
// error. Messages are written in their canonical form (package jcs), so a
// number reaches the other end with the same text that was hashed.
//
// Batches are not used: a message that is a JSON array is answered with
// CodeInvalidRequest. The W3C traceparent of a message travels in
// params._meta.traceparent; it is taken out of the params before a handler
// sees them and put in the handler's context.
package jsonrpc
