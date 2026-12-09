package pipewire

import "testing"

func TestMeetingAppsNeedActiveJabraMicrophoneCapture(t *testing.T) {
	for _, app := range []string{"Teams", "Microsoft Teams", "Zoom", "ZOOM VoiceEngine", "Discord", "Google Chrome", "Chromium", "Firefox"} {
		snap := &Snapshot{Nodes: []Node{
			{ID: 1, State: "running", Props: NodeProps{MediaClass: "Audio/Source", NodeDescription: "Jabra Link 380"}},
			{ID: 2, State: "running", Props: NodeProps{MediaClass: "Stream/Input/Audio", AppName: app}},
		}, Links: []Link{{OutputNodeID: 1, InputNodeID: 2, State: "active"}}}
		if !DetectCall(snap).InCall {
			t.Fatal("active call not recognized", app)
		}
		snap.Nodes[1].State = "idle"
		if DetectCall(snap).InCall {
			t.Fatal("open/idle app counted as call", app)
		}
		snap.Nodes[1].State = "running"
		snap.Links[0].State = "paused"
		if DetectCall(snap).InCall {
			t.Fatal("inactive link counted", app)
		}
		snap.Links[0].State = "active"
		snap.Nodes[1].Props.MediaClass = "Stream/Output/Audio"
		if DetectCall(snap).InCall {
			t.Fatal("playback counted as mic capture", app)
		}
	}
}
func TestMusicAndUnrelatedMicrophonesDoNotStartCallLight(t *testing.T) {
	snap := &Snapshot{Nodes: []Node{{ID: 1, State: "running", Props: NodeProps{MediaClass: "Audio/Source", NodeDescription: "Laptop microphone"}}, {ID: 2, State: "running", Props: NodeProps{MediaClass: "Stream/Input/Audio", AppName: "Discord"}}}, Links: []Link{{OutputNodeID: 1, InputNodeID: 2, State: "active"}}}
	if DetectCall(snap).InCall {
		t.Fatal("unrelated microphone counted")
	}
	snap.Nodes[0].Props.NodeDescription = "Jabra Link 380"
	snap.Nodes[1].Props.MediaRole = "Music"
	if DetectCall(snap).InCall {
		t.Fatal("music counted")
	}
	snap.Nodes[1].Props.MediaRole = ""
	snap.Nodes[1].Props.AppName = "OBS"
	if DetectCall(snap).InCall {
		t.Fatal("recording-only app counted without communication role")
	}
}

func TestDetectCallExpandedLinuxAppsAndProcessBinary(t *testing.T) {
	if DetectCall(nil).InCall {
		t.Fatal("nil snapshot reported active call")
	}

	expandedApps := []string{
		"WEBRTC VoiceEngine", "webrtc", "Google Chrome input", "Chromium input",
		"Brave", "brave-browser", "Brave Browser", "Vivaldi",
		"Microsoft Edge", "microsoft-edge", "Edge",
		"LibreWolf", "Zen", "Floorp",
		"Vesktop", "Vencord", "ArmCord", "WebCord",
		"Telegram", "telegram-desktop", "Telegram Desktop",
		"Mumble", "TeamSpeak", "ts3client", "Jitsi", "Linphone", "Chime", "WhatsApp", "Electron",
	}
	for _, app := range expandedApps {
		snap := &Snapshot{
			Nodes: []Node{
				{ID: 1, State: "running", Props: NodeProps{MediaClass: "Audio/Source", NodeDescription: "Jabra Link 380"}},
				{ID: 2, State: "running", Props: NodeProps{MediaClass: "Stream/Input/Audio", AppName: app}},
			},
			Links: []Link{{OutputNodeID: 1, InputNodeID: 2, State: "active"}},
		}
		got := DetectCall(snap)
		if !got.InCall {
			t.Fatalf("expected active call for app %q", app)
		}
		if got.AppName != app {
			t.Fatalf("AppName for %q = %q", app, got.AppName)
		}
	}

	// ParseSnapshot extracts application.process.binary and node.name, matching even when application.name is blank.
	raw := []byte(`[
		{"id": 10, "type": "PipeWire:Interface:Node", "info": {
			"state": "running",
			"props": {"media.class": "Audio/Source", "node.name": "alsa_input.usb-0b0e_Jabra_Link_380-00.mono-fallback"}
		}},
		{"id": 20, "type": "PipeWire:Interface:Node", "info": {
			"state": "running",
			"props": {"media.class": "Stream/Input/Audio", "application.name": "", "application.process.binary": "/usr/bin/telegram-desktop", "node.name": "capture"}
		}},
		{"id": 30, "type": "PipeWire:Interface:Link", "info": {
			"output-node-id": 10, "input-node-id": 20, "state": "active"
		}}
	]`)
	snap, err := ParseSnapshot(raw)
	if err != nil {
		t.Fatal(err)
	}
	got := DetectCall(snap)
	if !got.InCall || got.AppName != "telegram-desktop" {
		t.Fatalf("process binary match = %+v, want InCall=true AppName=telegram-desktop", got)
	}

	// NodeName match (e.g. WebRTC VoiceEngine without application.name).
	nodeMatch := &Snapshot{
		Nodes: []Node{
			{ID: 1, State: "running", Props: NodeProps{MediaClass: "Audio/Source", NodeDescription: "Jabra Evolve2 65"}},
			{ID: 2, State: "running", Props: NodeProps{MediaClass: "Stream/Input/Audio", NodeName: "WEBRTC VoiceEngine"}},
		},
		Links: []Link{{OutputNodeID: 1, InputNodeID: 2, State: "active"}},
	}
	got = DetectCall(nodeMatch)
	if !got.InCall || got.AppName != "WEBRTC VoiceEngine" {
		t.Fatalf("node.name match = %+v, want InCall=true AppName=WEBRTC VoiceEngine", got)
	}

	// media.role=Communication still matches unknown app names.
	commRole := &Snapshot{
		Nodes: []Node{
			{ID: 1, State: "running", Props: NodeProps{MediaClass: "Audio/Source", NodeDescription: "Jabra Evolve2 85"}},
			{ID: 2, State: "running", Props: NodeProps{MediaClass: "Stream/Input/Audio", AppName: "CustomSIP", MediaRole: "Communication"}},
		},
		Links: []Link{{OutputNodeID: 1, InputNodeID: 2, State: "active"}},
	}
	if got := DetectCall(commRole); !got.InCall || got.AppName != "CustomSIP" {
		t.Fatalf("Communication role match = %+v", got)
	}
}

func TestDetectCallDeskMicWithJabraSinkAndPlaybackGuards(t *testing.T) {
	// Case B: desk USB mic captured by WebRTC VoiceEngine + Brave call output on Jabra headphones (no Jabra source node).
	deskCall := &Snapshot{
		Nodes: []Node{
			{ID: 1, State: "running", Props: NodeProps{MediaClass: "Audio/Source", NodeDescription: "Blue Yeti USB Microphone"}},
			{ID: 2, State: "running", Props: NodeProps{MediaClass: "Audio/Sink", NodeName: "alsa_output.usb-0b0e_Jabra_Evolve2_85-00.analog-stereo"}},
			{ID: 3, State: "running", Props: NodeProps{MediaClass: "Stream/Input/Audio", AppName: "WEBRTC VoiceEngine", ProcessBinary: "/opt/brave.com/brave/brave"}},
			{ID: 4, State: "running", Props: NodeProps{MediaClass: "Stream/Output/Audio", AppName: "Brave"}},
		},
		Links: []Link{
			{OutputNodeID: 1, InputNodeID: 3, State: "active"},
			{OutputNodeID: 4, InputNodeID: 2, State: "active"},
		},
	}
	got := DetectCall(deskCall)
	if !got.InCall || got.AppName != "WEBRTC VoiceEngine" {
		t.Fatalf("desk mic + Jabra sink call = %+v, want InCall=true AppName=WEBRTC VoiceEngine", got)
	}

	// YouTube / browser playback alone on Jabra sink must NEVER trigger busylight.
	youtubeOnly := &Snapshot{
		Nodes: []Node{
			{ID: 2, State: "running", Props: NodeProps{MediaClass: "Audio/Sink", NodeName: "alsa_output.usb-0b0e_Jabra_Evolve2_85-00.analog-stereo"}},
			{ID: 4, State: "running", Props: NodeProps{MediaClass: "Stream/Output/Audio", AppName: "Brave"}},
		},
		Links: []Link{{OutputNodeID: 4, InputNodeID: 2, State: "active"}},
	}
	if DetectCall(youtubeOnly).InCall {
		t.Fatal("YouTube/browser playback alone triggered call state")
	}

	// Music playback on Jabra sink while Discord captures desk mic must NOT trigger when Jabra sink only carries Music.
	musicSink := &Snapshot{
		Nodes: []Node{
			{ID: 1, State: "running", Props: NodeProps{MediaClass: "Audio/Source", NodeDescription: "Desk Microphone"}},
			{ID: 2, State: "running", Props: NodeProps{MediaClass: "Audio/Sink", NodeName: "alsa_output.usb-0b0e_Jabra_Evolve2_85-00.analog-stereo"}},
			{ID: 3, State: "running", Props: NodeProps{MediaClass: "Stream/Input/Audio", AppName: "Vesktop"}},
			{ID: 4, State: "running", Props: NodeProps{MediaClass: "Stream/Output/Audio", AppName: "Spotify", MediaRole: "Music"}},
		},
		Links: []Link{
			{OutputNodeID: 1, InputNodeID: 3, State: "active"},
			{OutputNodeID: 4, InputNodeID: 2, State: "active"},
		},
	}
	if DetectCall(musicSink).InCall {
		t.Fatal("music-only Jabra sink triggered desk-mic call state")
	}

	// OBS recording desk mic while watching YouTube in Firefox on Jabra sink must NOT trigger.
	obsAndYouTube := &Snapshot{
		Nodes: []Node{
			{ID: 1, State: "running", Props: NodeProps{MediaClass: "Audio/Source", NodeDescription: "Desk Microphone"}},
			{ID: 2, State: "running", Props: NodeProps{MediaClass: "Audio/Sink", NodeName: "alsa_output.usb-0b0e_Jabra_Evolve2_85-00.analog-stereo"}},
			{ID: 3, State: "running", Props: NodeProps{MediaClass: "Stream/Input/Audio", AppName: "OBS", ProcessBinary: "obs"}},
			{ID: 4, State: "running", Props: NodeProps{MediaClass: "Stream/Output/Audio", AppName: "Firefox"}},
		},
		Links: []Link{
			{OutputNodeID: 1, InputNodeID: 3, State: "active"},
			{OutputNodeID: 4, InputNodeID: 2, State: "active"},
		},
	}
	if DetectCall(obsAndYouTube).InCall {
		t.Fatal("OBS recording + browser playback triggered call state")
	}
}
