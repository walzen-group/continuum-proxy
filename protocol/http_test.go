package protocol_test

import (
	"bytes"
	"testing"

	"github.com/walzen-group/continuum-proxy/protocol"
)

func TestTunnel_RequestTargets(t *testing.T) {
	for _, request := range []protocol.HTTPRequest{
		{Target: protocol.TargetAPI, Method: "GET", Path: "/api/v1/projects/a%2Fb", Query: "q=a+b&q=a%20b",
			Headers: map[string][]string{"X-Continuum-Session": {"s"}, "X-Continuum-Secret": {"sample"}, "Accept": {"a", "b"}}},
		{Target: protocol.TargetExchanger, Method: "POST", Path: "/git-upload-pack", Body: []byte{0, 255, 128}, More: true},
		{Target: protocol.TargetModule, Module: "comfyui", Method: "POST", Path: "/prompt", Body: []byte(`{"a":1}`)},
	} {
		roundTrip(t, "http_request", request)
	}
	roundTrip(t, "http_response", protocol.HTTPResponse{
		StatusCode: 201, Headers: map[string][]string{"Set-Cookie": {"a=1", "b=2"}}, Body: []byte{0, 255},
	})
}

func TestTunnel_StreamChunks(t *testing.T) {
	header := roundTrip(t, "http_response", protocol.HTTPResponse{
		StatusCode: 200, Headers: map[string][]string{"Content-Type": {"text/event-stream"}}, More: true,
	})
	var body []byte
	for _, part := range []protocol.HTTPChunk{{Body: []byte("data: one\n"), More: true}, {Body: []byte("\n")}} {
		e := roundTrip(t, "http_chunk", part)
		got, err := e.DecodePayload()
		if err != nil || header.ID != e.ID {
			t.Fatalf("chunk: %+v, %v", e, err)
		}
		body = append(body, got.(*protocol.HTTPChunk).Body...)
	}
	if !bytes.Equal(body, []byte("data: one\n\n")) {
		t.Fatalf("stream: %q", body)
	}
	roundTrip(t, "http_chunk", protocol.HTTPChunk{})
}

func TestTunnel_InvalidFrames(t *testing.T) {
	reject(t, protocol.HTTPRequest{Target: "bad", Method: "GET", Path: "/"},
		protocol.HTTPRequest{Target: protocol.TargetModule, Method: "GET", Path: "/openapi.json"},
		protocol.HTTPRequest{Target: protocol.TargetAPI, Method: "GET", Path: "/api/v10/foo"},
		protocol.HTTPRequest{Target: protocol.TargetExchanger, Method: "GET", Path: "/git?a=b"},
		protocol.HTTPRequest{Target: protocol.TargetExchanger, Method: "GET", Path: "/%X"},
		protocol.HTTPRequest{Target: protocol.TargetExchanger, Method: "G ET", Path: "/"},
		protocol.HTTPResponse{StatusCode: 99}, protocol.HTTPResponse{StatusCode: 600}, protocol.HTTPChunk{More: true})
}
