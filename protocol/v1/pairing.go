package v1

import "time"

type StartPairingRequest struct {
	MachineName string `json:"machine_name"`
}

type StartPairingResponse struct {
	Code       string    `json:"code"`
	BrowserURL string    `json:"browser_url"`
	ExpiresAt  time.Time `json:"expires_at"`
}

// CompletePairingRequest includes the PEM certificate request. The private key stays on the proxy.
type CompletePairingRequest struct {
	Code string `json:"code"`
	CSR  string `json:"csr"`
}

type CompletePairingResponse struct {
	MachineID     string `json:"machine_id"`
	ClientCertPEM string `json:"client_cert_pem"`
	CACertPEM     string `json:"ca_cert_pem"`
	DaemonURL     string `json:"daemon_url"`
}
