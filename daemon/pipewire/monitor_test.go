package pipewire

import (
	"testing"
)

// Fixture: minimal pw-dump JSON with a Jabra source, a Firefox stream, and a link between them.
var fixtureCallActive = []byte(`[
  {"id": 82, "type": "PipeWire:Interface:Node", "info": {
    "state": "running",
    "props": {"media.class": "Audio/Source", "node.name": "alsa_input.usb-0b0e_Jabra_Evolve2_85-00.mono-fallback"}
  }},
  {"id": 92, "type": "PipeWire:Interface:Node", "info": {
    "state": "running",
    "props": {"media.class": "Audio/Sink", "node.name": "alsa_output.usb-0b0e_Jabra_Evolve2_85-00.analog-stereo"}
  }},
  {"id": 200, "type": "PipeWire:Interface:Node", "info": {
    "state": "running",
    "props": {"media.class": "Stream/Input/Audio", "application.name": "Firefox", "media.role": "Communication"}
  }},
  {"id": 300, "type": "PipeWire:Interface:Link", "info": {
    "output-node-id": 82, "input-node-id": 200, "state": "active"
  }}
]`)

var fixtureNoCall = []byte(`[
  {"id": 82, "type": "PipeWire:Interface:Node", "info": {
    "state": "suspended",
    "props": {"media.class": "Audio/Source", "node.name": "alsa_input.usb-0b0e_Jabra_Evolve2_85-00.mono-fallback"}
  }},
  {"id": 92, "type": "PipeWire:Interface:Node", "info": {
    "state": "suspended",
    "props": {"media.class": "Audio/Sink", "node.name": "alsa_output.usb-0b0e_Jabra_Evolve2_85-00.analog-stereo"}
  }}
]`)

var fixtureMusicNotCall = []byte(`[
  {"id": 82, "type": "PipeWire:Interface:Node", "info": {
    "state": "running",
    "props": {"media.class": "Audio/Source", "node.name": "alsa_input.usb-0b0e_Jabra_Evolve2_85-00.mono-fallback"}
  }},
  {"id": 200, "type": "PipeWire:Interface:Node", "info": {
    "state": "running",
    "props": {"media.class": "Stream/Input/Audio", "application.name": "Spotify", "media.role": "Music"}
  }},
  {"id": 300, "type": "PipeWire:Interface:Link", "info": {
    "output-node-id": 82, "input-node-id": 200, "state": "active"
  }}
]`)

var fixtureTeamsCall = []byte(`[
  {"id": 73, "type": "PipeWire:Interface:Node", "info": {
    "state": "running",
    "props": {"media.class": "Audio/Source", "node.name": "alsa_input.usb-0b0e_Jabra_Link_380-00.mono-fallback"}
  }},
  {"id": 500, "type": "PipeWire:Interface:Node", "info": {
    "state": "running",
    "props": {"media.class": "Stream/Input/Audio", "application.name": "teams", "media.role": ""}
  }},
  {"id": 600, "type": "PipeWire:Interface:Link", "info": {
    "output-node-id": 73, "input-node-id": 500, "state": "active"
  }}
]`)

func TestParseSnapshot(t *testing.T) {
	snap, err := ParseSnapshot(fixtureCallActive)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Nodes) != 3 {
		t.Errorf("nodes = %d, want 3", len(snap.Nodes))
	}
	if len(snap.Links) != 1 {
		t.Errorf("links = %d, want 1", len(snap.Links))
	}
}

func TestJabraSourceNodes(t *testing.T) {
	snap, _ := ParseSnapshot(fixtureCallActive)
	sources := snap.JabraSourceNodes()
	if len(sources) != 1 {
		t.Fatalf("jabra sources = %d, want 1", len(sources))
	}
	if sources[0].ID != 82 {
		t.Errorf("source ID = %d, want 82", sources[0].ID)
	}
}

func TestJabraSinkNodes(t *testing.T) {
	snap, _ := ParseSnapshot(fixtureCallActive)
	sinks := snap.JabraSinkNodes()
	if len(sinks) != 1 {
		t.Fatalf("jabra sinks = %d, want 1", len(sinks))
	}
	if sinks[0].ID != 92 {
		t.Errorf("sink ID = %d, want 92", sinks[0].ID)
	}
}

func TestStreamNodes(t *testing.T) {
	snap, _ := ParseSnapshot(fixtureCallActive)
	streams := snap.StreamNodes()
	if len(streams) != 1 {
		t.Fatalf("streams = %d, want 1", len(streams))
	}
	if streams[0].Props.AppName != "Firefox" {
		t.Errorf("app = %q, want Firefox", streams[0].Props.AppName)
	}
}

func TestDetectCall_Active(t *testing.T) {
	snap, _ := ParseSnapshot(fixtureCallActive)
	state := DetectCall(snap)
	if !state.InCall {
		t.Fatal("expected InCall=true for active Firefox+Communication stream linked to Jabra")
	}
	if state.AppName != "Firefox" {
		t.Errorf("app = %q, want Firefox", state.AppName)
	}
}

func TestDetectCall_NoCall(t *testing.T) {
	snap, _ := ParseSnapshot(fixtureNoCall)
	state := DetectCall(snap)
	if state.InCall {
		t.Fatal("expected InCall=false when no streams exist")
	}
}

func TestDetectCall_MusicNotCall(t *testing.T) {
	snap, _ := ParseSnapshot(fixtureMusicNotCall)
	state := DetectCall(snap)
	if state.InCall {
		t.Fatal("expected InCall=false for Spotify music (not a communication app, role=Music)")
	}
}

func TestDetectCall_TeamsViaAppName(t *testing.T) {
	snap, _ := ParseSnapshot(fixtureTeamsCall)
	state := DetectCall(snap)
	if !state.InCall {
		t.Fatal("expected InCall=true for Teams stream linked to Jabra (matched by app name)")
	}
	if state.AppName != "teams" {
		t.Errorf("app = %q, want teams", state.AppName)
	}
}

func TestLinkedTo(t *testing.T) {
	snap, _ := ParseSnapshot(fixtureCallActive)
	if !snap.LinkedTo(200, 82) {
		t.Error("expected link between node 200 and 82")
	}
	if snap.LinkedTo(200, 92) {
		t.Error("unexpected link between node 200 and 92")
	}
}

func TestDetectCall_NoJabra(t *testing.T) {
	// No Jabra devices at all
	fixture := []byte(`[
		{"id": 100, "type": "PipeWire:Interface:Node", "info": {
			"state": "running",
			"props": {"media.class": "Stream/Output/Audio", "application.name": "Firefox", "media.role": "Communication"}
		}}
	]`)
	snap, _ := ParseSnapshot(fixture)
	state := DetectCall(snap)
	if state.InCall {
		t.Fatal("expected InCall=false when no Jabra source nodes exist")
	}
}

func TestParseSnapshotExtractsGraphMetadataAndMonitorPorts(t *testing.T) {
	raw := []byte(`[
		{"id": 10, "type": "PipeWire:Interface:Node", "info": {
			"state": "running",
			"props": {
				"media.class": "Stream/Input/Audio",
				"media.name": "Voice Call",
				"application.name": "WEBRTC VoiceEngine",
				"application.id": "com.discordapp.Discord",
				"application.process.id": 4242,
				"client.id": 88,
				"node.link-group": "fc-1"
			}
		}},
		{"id": 11, "type": "PipeWire:Interface:Node", "info": {
			"state": "running",
			"props": {
				"media.class": "Stream/Output/Audio",
				"application.name": "Discord",
				"application.process.id": "4242",
				"client.id": "88"
			}
		}},
		{"id": 12, "type": "PipeWire:Interface:Node", "info": {
			"state": "running",
			"props": {
				"media.class": "Audio/Sink",
				"application.process.id": "",
				"client.id": null
			}
		}},
		{"id": 51, "type": "PipeWire:Interface:Port", "info": {
			"direction": "out",
			"props": {"port.name": "monitor_FL", "port.monitor": true}
		}},
		{"id": 52, "type": "PipeWire:Interface:Port", "info": {
			"direction": "out",
			"props": {"port.name": "capture_FL", "port.monitor": "true"}
		}},
		{"id": 53, "type": "PipeWire:Interface:Port", "info": {
			"direction": "out",
			"props": {"port.name": "monitor_FR"}
		}},
		{"id": 54, "type": "PipeWire:Interface:Port", "info": {
			"direction": "out",
			"props": {"port.name": "capture_FR", "port.monitor": false}
		}},
		{"id": 90, "type": "PipeWire:Interface:Link", "info": {
			"output-node-id": 10, "output-port-id": 51,
			"input-node-id": 11, "input-port-id": 54,
			"state": "active"
		}}
	]`)

	snap, err := ParseSnapshot(raw)
	if err != nil {
		t.Fatalf("ParseSnapshot failed: %v", err)
	}
	if len(snap.Nodes) != 3 {
		t.Fatalf("nodes = %d, want 3", len(snap.Nodes))
	}
	n0 := snap.Nodes[0].Props
	if n0.ProcessID != "4242" || n0.ClientID != "88" || n0.AppID != "com.discordapp.Discord" ||
		n0.MediaName != "Voice Call" || n0.LinkGroup != "fc-1" {
		t.Fatalf("node 0 props = %+v", n0)
	}
	n1 := snap.Nodes[1].Props
	if n1.ProcessID != "4242" || n1.ClientID != "88" {
		t.Fatalf("node 1 string IDs = %+v", n1)
	}
	n2 := snap.Nodes[2].Props
	if n2.ProcessID != "" || n2.ClientID != "" {
		t.Fatalf("node 2 empty/null IDs = %+v", n2)
	}
	if !snap.MonitorPorts[51] || !snap.MonitorPorts[52] || !snap.MonitorPorts[53] || snap.MonitorPorts[54] {
		t.Fatalf("MonitorPorts = %+v, want {51,52,53} true and 54 false", snap.MonitorPorts)
	}
	if len(snap.Links) != 1 || snap.Links[0].OutputPortID != 51 || snap.Links[0].InputPortID != 54 {
		t.Fatalf("Links = %+v, want port IDs 51 -> 54", snap.Links)
	}
}

func TestParseSnapshotFlexibleTypesAndMalformedNonJabraIsolation(t *testing.T) {
	// Numeric 0/1 port.monitor, numeric media.name / node.link-group, boolean FlexString,
	// and malformed optional properties on unrelated ports/nodes must not break snapshot parsing.
	raw := []byte(`[
		{"id": 1, "type": "PipeWire:Interface:Node", "info": {
			"state": "running",
			"props": {
				"media.class": "Audio/Source",
				"node.name": "alsa_input.usb-0b0e_Jabra_Link_380-00.mono-fallback",
				"media.name": 12345,
				"node.link-group": 77,
				"client.id": true
			}
		}},
		{"id": 2, "type": "PipeWire:Interface:Node", "info": {
			"state": "running",
			"props": {
				"media.class": "Stream/Input/Audio",
				"application.name": "Discord",
				"device.id": "not-an-int"
			}
		}},
		{"id": 60, "type": "PipeWire:Interface:Port", "info": {
			"direction": "out",
			"props": {"port.name": "out_0", "port.monitor": 1}
		}},
		{"id": 61, "type": "PipeWire:Interface:Port", "info": {
			"direction": "out",
			"props": {"port.name": "out_1", "port.monitor": 0}
		}},
		{"id": 62, "type": "PipeWire:Interface:Port", "info": {
			"direction": "out",
			"props": {"port.name": "monitor_weird", "port.monitor": {"nested": true}}
		}}
	]`)

	snap, err := ParseSnapshot(raw)
	if err != nil {
		t.Fatalf("ParseSnapshot failed on resilient non-Jabra/port properties: %v", err)
	}
	if !snap.HasPortMetadata {
		t.Fatal("HasPortMetadata = false, want true")
	}
	if len(snap.Nodes) != 2 {
		t.Fatalf("nodes = %d, want 2", len(snap.Nodes))
	}
	if snap.Nodes[0].Props.MediaName != "12345" || snap.Nodes[0].Props.LinkGroup != "77" || snap.Nodes[0].Props.ClientID != "true" {
		t.Fatalf("flex string props = %+v", snap.Nodes[0].Props)
	}
	if snap.Nodes[1].Props.AppName != "Discord" {
		t.Fatalf("fallback parsed non-Jabra node = %+v, want AppName=Discord", snap.Nodes[1].Props)
	}
	if !snap.MonitorPorts[60] || snap.MonitorPorts[61] || !snap.MonitorPorts[62] {
		t.Fatalf("MonitorPorts = %+v, want 60 & 62 true and 61 false", snap.MonitorPorts)
	}

	// Malformed unrelated stream or video camera mentioning "Jabra" must NOT abort snapshot.
	jabraTitleStream := []byte(`[
		{"id": 1, "type": "PipeWire:Interface:Node", "info": {
			"state": "running",
			"props": {
				"media.class": "Audio/Source",
				"node.name": "alsa_input.usb-0b0e_Jabra_Link_380-00.mono-fallback"
			}
		}},
		{"id": 2, "type": "PipeWire:Interface:Node", "info": {
			"state": "running",
			"props": {
				"media.class": "Stream/Output/Audio",
				"application.name": "Firefox",
				"media.name": "Jabra Evolve2 85 review (0b0e)",
				"device.id": "malformed"
			}
		}},
		{"id": 3, "type": "PipeWire:Interface:Node", "info": {
			"state": "idle",
			"props": {
				"media.class": "Video/Source",
				"node.name": "v4l2_input.usb-0b0e_Jabra_PanaCast-00",
				"device.id": "malformed"
			}
		}}
	]`)
	if parsed, err := ParseSnapshot(jabraTitleStream); err != nil || len(parsed.Nodes) != 3 {
		t.Fatalf("malformed stream/video node mentioning Jabra aborted snapshot: parsed=%+v err=%v", parsed, err)
	}

	// Malformed Jabra audio node where vendor.id itself is malformed must still fail closed.
	badVendorJabra := []byte(`[
		{"id": 1, "type": "PipeWire:Interface:Node", "info": {
			"state": "running",
			"props": {
				"media.class": "Audio/Sink",
				"device.vendor.id": ["0x0b0e"]
			}
		}}
	]`)
	if _, err := ParseSnapshot(badVendorJabra); err == nil {
		t.Fatal("malformed Jabra audio node with non-string vendor ID did not fail closed")
	}

	// Malformed Jabra hardware node must still fail closed.
	badJabra := []byte(`[
		{"id": 1, "type": "PipeWire:Interface:Node", "info": {
			"state": "running",
			"props": {
				"media.class": "Audio/Source",
				"node.name": "alsa_input.usb-0b0e_Jabra_Link_380-00.mono-fallback",
				"device.id": "broken"
			}
		}}
	]`)
	if _, err := ParseSnapshot(badJabra); err == nil {
		t.Fatal("malformed Jabra hardware node was not rejected")
	}
}
