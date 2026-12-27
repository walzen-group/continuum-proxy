package protocol

import (
	"errors"
	"time"
)

type PairMode string

const (
	PairBrowser  PairMode = "browser"
	PairHeadless PairMode = "headless"
	PairEnv      PairMode = "env"
)

type PairStartRequest struct {
	Mode        PairMode `json:"mode"`
	MachineName string   `json:"machine_name"`
	OS          string   `json:"os,omitempty"`
	Arch        string   `json:"arch,omitempty"`
}

type PairStartResponse struct {
	Code       string    `json:"code"`
	BrowserURL string    `json:"browser_url,omitempty"`
	ExpiresAt  time.Time `json:"expires_at"`
}

type PairCompleteRequest struct {
	Code string `json:"code"`
	CSR  string `json:"csr"`
}

type PairCompleteResponse struct {
	MachineID     string `json:"machine_id"`
	ClientCertPEM string `json:"client_cert_pem"`
	CACertPEM     string `json:"ca_cert_pem"`
	DaemonURL     string `json:"daemon_url"`
}

func (r PairStartRequest) Validate() error {
	if blank(r.MachineName) {
		return errors.New("missing machine_name")
	}
	switch r.Mode {
	case PairBrowser, PairHeadless, PairEnv:
		return nil
	default:
		return errors.New("invalid pairing mode")
	}
}

func (r PairStartResponse) Validate() error {
	if blank(r.Code) || r.ExpiresAt.IsZero() {
		return errors.New("code and expires_at are required")
	}
	return nil
}

func (r PairCompleteRequest) Validate() error {
	if blank(r.Code) || blank(r.CSR) {
		return errors.New("code and csr are required")
	}
	return nil
}

func (r PairCompleteResponse) Validate() error {
	if blank(r.MachineID) || blank(r.ClientCertPEM) || blank(r.CACertPEM) || blank(r.DaemonURL) {
		return errors.New("machine_id, client and CA certificates and daemon_url are required")
	}
	return nil
}
