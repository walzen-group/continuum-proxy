package protocol

import (
	"errors"
	"net/url"
	"strings"
)

type HTTPTarget string

const (
	TargetAPI       HTTPTarget = "api"
	TargetExchanger HTTPTarget = "exchanger"
	TargetModule    HTTPTarget = "module"
)

type HTTPRequest struct {
	Target  HTTPTarget          `json:"target"`
	Module  string              `json:"module,omitempty"`
	Method  string              `json:"method"`
	Path    string              `json:"path"`
	Query   string              `json:"query,omitempty"`
	Headers map[string][]string `json:"headers,omitempty"`
	Body    []byte              `json:"body,omitempty"`
	More    bool                `json:"more,omitempty"`
}

type HTTPResponse struct {
	StatusCode int                 `json:"status_code"`
	Headers    map[string][]string `json:"headers,omitempty"`
	Body       []byte              `json:"body,omitempty"`
	More       bool                `json:"more,omitempty"`
}

type HTTPChunk struct {
	Body []byte `json:"body,omitempty"`
	More bool   `json:"more"`
}

func (HTTPRequest) FrameType() FrameType  { return TypeHTTPRequest }
func (HTTPResponse) FrameType() FrameType { return TypeHTTPResponse }
func (HTTPChunk) FrameType() FrameType    { return TypeHTTPChunk }

func (r HTTPRequest) validate(string) error {
	if blank(r.Method) || strings.ContainsAny(r.Method, " \t\r\n") {
		return errors.New("invalid HTTP method")
	}
	if !strings.HasPrefix(r.Path, "/") || strings.ContainsAny(r.Path, "?#") {
		return errors.New("expected an absolute path without query or fragment")
	}
	if _, err := url.ParseRequestURI(r.Path); err != nil {
		return err
	}
	switch r.Target {
	case TargetAPI:
		if !strings.HasPrefix(r.Path, "/api/v1/") {
			return errors.New("expected /api/v1/ path")
		}
	case TargetExchanger:
	case TargetModule:
		if blank(r.Module) {
			return errors.New("missing module name")
		}
	default:
		return errors.New("unknown HTTP target")
	}
	return nil
}

func (r HTTPResponse) validate(string) error {
	if r.StatusCode < 100 || r.StatusCode > 599 {
		return errors.New("invalid HTTP status code")
	}
	return nil
}

func (c HTTPChunk) validate(string) error {
	if c.More && len(c.Body) == 0 {
		return errors.New("empty non-final chunk")
	}
	return nil
}
