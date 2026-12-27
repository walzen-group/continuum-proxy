package protocol

import "errors"

type ControlKind string

const (
	ControlProbeRequest    ControlKind = "probe_request"
	ControlProbeReport     ControlKind = "probe_report"
	ControlUpdateAvailable ControlKind = "update_available"
)

type Control struct {
	Kind   ControlKind      `json:"kind"`
	Report *ProbeReport     `json:"report,omitempty"`
	Update *UpdateAvailable `json:"update,omitempty"`
}

type ProbeReport struct {
	Version    string          `json:"version"`
	Commit     string          `json:"commit,omitempty"`
	Checks     map[string]bool `json:"checks,omitempty"`
	RolledBack bool            `json:"rolled_back,omitempty"`
	Error      string          `json:"error,omitempty"`
}

type UpdateAvailable struct {
	Version    string `json:"version"`
	Commit     string `json:"commit,omitempty"`
	ReleaseURL string `json:"release_url,omitempty"`
	SHA256     string `json:"sha256,omitempty"`
}

func (Control) FrameType() FrameType { return TypeControl }

func (c Control) validate(string) error {
	switch c.Kind {
	case ControlProbeRequest:
		if c.Report == nil && c.Update == nil {
			return nil
		}
	case ControlProbeReport:
		if c.Report != nil && c.Update == nil && (!blank(c.Report.Version) || !blank(c.Report.Error)) {
			return nil
		}
	case ControlUpdateAvailable:
		if c.Update != nil && c.Report == nil && !blank(c.Update.Version) {
			return nil
		}
	}
	return errors.New("invalid control kind or body")
}
