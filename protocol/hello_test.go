package protocol_test

import (
	"testing"

	"github.com/walzen-group/continuum-proxy/protocol"
)

func machine() protocol.Hello {
	return protocol.Hello{MachineID: "host", Name: "desk", OS: "linux", Arch: "amd64", ProxyVersion: "dev"}
}

func TestHello_Discovery(t *testing.T) {
	h := machine()
	roundTrip(t, "hello", h)
	h.Harnesses = []protocol.HarnessInfo{{
		Name: "pi", Version: "1.0", Capabilities: protocol.Capabilities{
			SupportsUsageAPI: true, SupportsEffort: true, SupportsSteer: true, SupportsDirectImages: true,
			SupportedQueuedPolicies: []protocol.QueuedMessagePolicy{protocol.QueuedPolicySteer},
		}, Models: []protocol.ModelInfo{{
			ID: "a", DisplayName: "Big", MaxContextTokens: 256000, SupportedEfforts: []string{"low", "high"}, DefaultEffort: "high",
		}},
	}, {Name: "agy"}}
	h.Accounts = []protocol.ProviderAccount{{Provider: "p", AccountID: "account", AccountLabel: "work", SignedIn: true}, {Provider: "q"}}
	h.Modules = []protocol.ModuleManifest{{
		Name: "comfyui", Transport: protocol.ModuleTransportProxy, Machines: []string{"host"}, OpenAPIPath: "/openapi.json",
		Events: []string{"ready"}, EventOps: map[string]string{"ready": "view"}, TargetProject: "art",
	}}
	roundTrip(t, "hello", h)
	roundTrip(t, "hello_ack", protocol.HelloAck{MachineID: "host", ServerVersion: "dev", HeartbeatSeconds: 15})
}

func TestHello_BadIdentity(t *testing.T) {
	h := machine()
	h.MachineID = "other"
	reject(t, h, protocol.HelloAck{MachineID: "other"}, protocol.HelloAck{MachineID: "host", HeartbeatSeconds: -1})
	h = machine()
	h.Modules = []protocol.ModuleManifest{{Name: "comfyui", Transport: "bad"}}
	reject(t, h)
	h = machine()
	h.Accounts = []protocol.ProviderAccount{{Provider: "p", SignedIn: true}}
	reject(t, h)
	h = machine()
	h.Harnesses = []protocol.HarnessInfo{{Name: "pi", Models: []protocol.ModelInfo{{ID: "m", MaxContextTokens: -1}}}}
	reject(t, h)
}
