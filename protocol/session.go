package protocol

import "errors"

type PromptImage struct {
	Data     string `json:"data"`
	MimeType string `json:"mimeType"`
}

type QueuedMessagePolicy string

const (
	QueuedPolicyQueue     QueuedMessagePolicy = "queue"
	QueuedPolicySteer     QueuedMessagePolicy = "steer"
	QueuedPolicyInterrupt QueuedMessagePolicy = "interrupt"
)

type SendOptions struct {
	Images []PromptImage       `json:"images,omitempty"`
	Policy QueuedMessagePolicy `json:"policy,omitempty"`
}

type SessionSend struct {
	SessionID string      `json:"session_id"`
	Message   string      `json:"message"`
	Options   SendOptions `json:"options,omitzero"`
}

type SessionCompact struct {
	SessionID string `json:"session_id"`
}

type SessionStop struct {
	SessionID string `json:"session_id"`
	Force     bool   `json:"force"`
	Reason    string `json:"reason,omitempty"`
}

type SessionActivity struct {
	SessionID string `json:"session_id"`
}

type SessionTranscript struct {
	SessionID string `json:"session_id"`
	Limit     int    `json:"limit,omitempty"`
}

type SessionUsage struct {
	Harness        string `json:"harness"`
	SubscriptionID string `json:"subscription_id"`
	SessionID      string `json:"session_id,omitempty"`
}

type ModelsList struct {
	Harness string `json:"harness"`
}

func (SessionSend) FrameType() FrameType       { return TypeSessionSend }
func (SessionCompact) FrameType() FrameType    { return TypeSessionCompact }
func (SessionStop) FrameType() FrameType       { return TypeSessionStop }
func (SessionActivity) FrameType() FrameType   { return TypeSessionActivity }
func (SessionTranscript) FrameType() FrameType { return TypeSessionTranscript }
func (SessionUsage) FrameType() FrameType      { return TypeSessionUsage }
func (ModelsList) FrameType() FrameType        { return TypeModelsList }

func (p QueuedMessagePolicy) Valid() bool {
	return p == QueuedPolicyQueue || p == QueuedPolicySteer || p == QueuedPolicyInterrupt
}

func validateImages(images []PromptImage) error {
	for _, image := range images {
		if blank(image.Data) || blank(image.MimeType) {
			return errors.New("image data and mimeType are required")
		}
	}
	return nil
}

func validateSessionID(id string) error {
	if blank(id) {
		return errors.New("missing session_id")
	}
	return nil
}

func (s SessionSend) validate(string) error {
	if err := validateSessionID(s.SessionID); err != nil {
		return err
	}
	if s.Message == "" && len(s.Options.Images) == 0 {
		return errors.New("missing message or images")
	}
	if s.Options.Policy != "" && !s.Options.Policy.Valid() {
		return errors.New("invalid queued policy")
	}
	return validateImages(s.Options.Images)
}

func (s SessionCompact) validate(string) error  { return validateSessionID(s.SessionID) }
func (s SessionActivity) validate(string) error { return validateSessionID(s.SessionID) }
func (s SessionStop) validate(string) error     { return validateSessionID(s.SessionID) }

func (s SessionTranscript) validate(string) error {
	if s.Limit < 0 {
		return errors.New("negative transcript limit")
	}
	return validateSessionID(s.SessionID)
}

func (s SessionUsage) validate(string) error {
	return validateUsage(s.Harness, s.SubscriptionID)
}

func validateUsage(harness, subscription string) error {
	if blank(harness) || blank(subscription) {
		return errors.New("harness and subscription_id are required")
	}
	return nil
}

func (m ModelsList) validate(string) error {
	if blank(m.Harness) {
		return errors.New("missing harness")
	}
	return nil
}
