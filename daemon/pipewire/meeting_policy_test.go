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

func TestDetectCallMultiHopFilterChainsEasyEffectsAndEchoCancel(t *testing.T) {
	// Case A: Jabra mic -> EasyEffects input DSP chain -> easyeffects_source -> Discord.
	easyEffectsIn := &Snapshot{
		Nodes: []Node{
			{ID: 1, State: "running", Props: NodeProps{MediaClass: "Audio/Source", NodeName: "alsa_input.usb-0b0e_Jabra_Link_380-00.mono-fallback"}},
			{ID: 2, State: "running", Props: NodeProps{MediaClass: "Audio/Filter", NodeName: "ee_sie_input_level"}},
			{ID: 3, State: "running", Props: NodeProps{MediaClass: "", MediaRole: "DSP", NodeName: "ee_sie_rnnoise"}},
			{ID: 4, State: "running", Props: NodeProps{MediaClass: "Audio/Source/Virtual", NodeName: "easyeffects_source"}},
			{ID: 5, State: "running", Props: NodeProps{MediaClass: "Stream/Input/Audio", AppName: "Discord"}},
		},
		Links: []Link{
			{ID: 10, OutputNodeID: 1, InputNodeID: 2, State: "active"},
			{ID: 11, OutputNodeID: 2, InputNodeID: 3, State: "active"},
			{ID: 12, OutputNodeID: 3, InputNodeID: 4, State: "active"},
			{ID: 13, OutputNodeID: 4, InputNodeID: 5, State: "active"},
		},
	}
	if got := DetectCall(easyEffectsIn); !got.InCall || got.AppName != "Discord" {
		t.Fatalf("EasyEffects input chain = %+v, want InCall=true AppName=Discord", got)
	}
	// If an intermediate filter node is suspended, call must not trigger.
	easyEffectsIn.Nodes[2].State = "suspended"
	if DetectCall(easyEffectsIn).InCall {
		t.Fatal("suspended intermediate filter chain counted as active call")
	}

	// Case A: PipeWire libpipewire-module-filter-chain (RNNoise) paired via node.link-group.
	rnnoise := &Snapshot{
		Nodes: []Node{
			{ID: 1, State: "running", Props: NodeProps{MediaClass: "Audio/Source", NodeName: "alsa_input.usb-0b0e_Jabra_Evolve2_85-00.mono-fallback"}},
			{ID: 2, State: "running", Props: NodeProps{MediaClass: "Stream/Input/Audio", NodeName: "capture.rnnoise_source", LinkGroup: "filter-chain-99"}},
			{ID: 3, State: "running", Props: NodeProps{MediaClass: "Audio/Source", NodeName: "rnnoise_source", LinkGroup: "filter-chain-99"}},
			{ID: 4, State: "running", Props: NodeProps{MediaClass: "Stream/Input/Audio", AppName: "Vesktop"}},
		},
		Links: []Link{
			{ID: 10, OutputNodeID: 1, InputNodeID: 2, State: "active"},
			{ID: 11, OutputNodeID: 3, InputNodeID: 4, State: "active"},
		},
	}
	if got := DetectCall(rnnoise); !got.InCall || got.AppName != "Vesktop" {
		t.Fatalf("RNNoise filter-chain = %+v, want InCall=true AppName=Vesktop", got)
	}

	// 4-node module-echo-cancel sharing one node.link-group must NOT cross-leak
	// playback (YouTube) into capture, while real calls through echo-cancel MUST match.
	echoCancelYouTubeOnly := &Snapshot{
		Nodes: []Node{
			{ID: 1, State: "running", Props: NodeProps{MediaClass: "Audio/Source", NodeName: "alsa_input.usb-0b0e_Jabra_Link_380-00.mono-fallback"}},
			{ID: 2, State: "running", Props: NodeProps{MediaClass: "Audio/Sink", NodeName: "alsa_output.usb-0b0e_Jabra_Link_380-00.analog-stereo"}},
			{ID: 10, State: "running", Props: NodeProps{MediaClass: "Stream/Input/Audio", NodeName: "echo-cancel-capture", LinkGroup: "ec-1"}},
			{ID: 11, State: "running", Props: NodeProps{MediaClass: "Audio/Source", NodeName: "echo-cancel-source", LinkGroup: "ec-1"}},
			{ID: 12, State: "running", Props: NodeProps{MediaClass: "Audio/Sink", NodeName: "echo-cancel-sink", LinkGroup: "ec-1"}},
			{ID: 13, State: "running", Props: NodeProps{MediaClass: "Stream/Output/Audio", NodeName: "echo-cancel-playback", LinkGroup: "ec-1"}},
			{ID: 20, State: "running", Props: NodeProps{MediaClass: "Stream/Output/Audio", AppName: "Brave"}},
		},
		Links: []Link{
			{ID: 100, OutputNodeID: 1, InputNodeID: 10, State: "active"},
			{ID: 101, OutputNodeID: 20, InputNodeID: 12, State: "active"},
			{ID: 102, OutputNodeID: 13, InputNodeID: 2, State: "active"},
		},
	}
	if DetectCall(echoCancelYouTubeOnly).InCall {
		t.Fatal("echo-cancel playback leaked into call detection without active capture stream")
	}

	// Case B through 4-node echo-cancel (desk mic + Jabra sink, same app).
	echoCancelCaseB := &Snapshot{
		Nodes: []Node{
			{ID: 1, State: "running", Props: NodeProps{MediaClass: "Audio/Source", NodeDescription: "Blue Yeti USB Microphone"}},
			{ID: 2, State: "running", Props: NodeProps{MediaClass: "Audio/Sink", NodeName: "alsa_output.usb-0b0e_Jabra_Evolve2_85-00.analog-stereo"}},
			{ID: 10, State: "running", Props: NodeProps{MediaClass: "Stream/Input/Audio", NodeName: "echo-cancel-capture", LinkGroup: "ec-1"}},
			{ID: 11, State: "running", Props: NodeProps{MediaClass: "Audio/Source", NodeName: "echo-cancel-source", LinkGroup: "ec-1"}},
			{ID: 12, State: "running", Props: NodeProps{MediaClass: "Audio/Sink", NodeName: "echo-cancel-sink", LinkGroup: "ec-1"}},
			{ID: 13, State: "running", Props: NodeProps{MediaClass: "Stream/Output/Audio", NodeName: "echo-cancel-playback", LinkGroup: "ec-1"}},
			{ID: 20, State: "running", Props: NodeProps{MediaClass: "Stream/Input/Audio", AppName: "Discord"}},
			{ID: 21, State: "running", Props: NodeProps{MediaClass: "Stream/Output/Audio", AppName: "Discord"}},
		},
		Links: []Link{
			{ID: 100, OutputNodeID: 1, InputNodeID: 10, State: "active"},
			{ID: 101, OutputNodeID: 11, InputNodeID: 20, State: "active"},
			{ID: 102, OutputNodeID: 21, InputNodeID: 12, State: "active"},
			{ID: 103, OutputNodeID: 13, InputNodeID: 2, State: "active"},
		},
	}
	if got := DetectCall(echoCancelCaseB); !got.InCall || got.AppName != "Discord" {
		t.Fatalf("Case B through echo-cancel = %+v, want InCall=true AppName=Discord", got)
	}

	// Case B through EasyEffects output pipeline using virtual sink monitor port.
	easyEffectsOutCaseB := &Snapshot{
		Nodes: []Node{
			{ID: 1, State: "running", Props: NodeProps{MediaClass: "Audio/Source", NodeDescription: "Desk Microphone"}},
			{ID: 2, State: "running", Props: NodeProps{MediaClass: "Audio/Sink", NodeName: "alsa_output.usb-0b0e_Jabra_Evolve2_85-00.analog-stereo", DeviceID: 5, DeviceAPI: "alsa"}},
			{ID: 3, State: "running", Props: NodeProps{MediaClass: "Audio/Sink", NodeName: "easyeffects_sink"}},
			{ID: 4, State: "running", Props: NodeProps{MediaClass: "Audio/Filter", NodeName: "ee_soe_input_level"}},
			{ID: 5, State: "running", Props: NodeProps{MediaClass: "Stream/Output/Audio", NodeName: "ee_soe_output_level"}},
			{ID: 6, State: "running", Props: NodeProps{MediaClass: "Stream/Input/Audio", AppName: "WEBRTC VoiceEngine", ProcessBinary: "/opt/brave.com/brave/brave"}},
			{ID: 7, State: "running", Props: NodeProps{MediaClass: "Stream/Output/Audio", AppName: "Brave"}},
		},
		MonitorPorts: map[int]bool{301: true},
		Links: []Link{
			{ID: 10, OutputNodeID: 1, InputNodeID: 6, State: "active"},
			{ID: 11, OutputNodeID: 7, InputNodeID: 3, State: "active"},
			{ID: 12, OutputNodeID: 3, OutputPortID: 301, InputNodeID: 4, State: "active"},
			{ID: 13, OutputNodeID: 4, InputNodeID: 5, State: "active"},
			{ID: 14, OutputNodeID: 5, InputNodeID: 2, State: "active"},
		},
	}
	if got := DetectCall(easyEffectsOutCaseB); !got.InCall || got.AppName != "WEBRTC VoiceEngine" {
		t.Fatalf("Case B through EasyEffects output = %+v, want InCall=true", got)
	}

	// Hardware sink monitor tap (Chrome or OBS tapping Jabra sink monitor) must NEVER trigger.
	hardwareMonitorTap := &Snapshot{
		Nodes: []Node{
			{ID: 1, State: "running", Props: NodeProps{MediaClass: "Audio/Source", NodeName: "alsa_input.usb-0b0e_Jabra_Link_380-00.mono-fallback", DeviceID: 5, DeviceAPI: "alsa"}},
			{ID: 2, State: "running", Props: NodeProps{MediaClass: "Audio/Sink", NodeName: "alsa_output.usb-0b0e_Jabra_Link_380-00.analog-stereo", DeviceID: 5, DeviceAPI: "alsa"}},
			{ID: 3, State: "running", Props: NodeProps{MediaClass: "Stream/Input/Audio", AppName: "Google Chrome"}},
		},
		MonitorPorts: map[int]bool{201: true},
		Links: []Link{
			// Even if mic sidetone loops into Jabra sink and Chrome monitors Jabra sink:
			{ID: 10, OutputNodeID: 1, InputNodeID: 2, State: "active"},
			{ID: 11, OutputNodeID: 2, OutputPortID: 201, InputNodeID: 3, State: "active"},
		},
	}
	if DetectCall(hardwareMonitorTap).InCall {
		t.Fatal("hardware sink monitor tap falsely triggered call state")
	}

	// Cycle safety: filter A <-> filter B loop must terminate cleanly.
	cyclic := &Snapshot{
		Nodes: []Node{
			{ID: 1, State: "running", Props: NodeProps{MediaClass: "Audio/Source", NodeName: "alsa_input.usb-0b0e_Jabra_Link_380-00.mono-fallback"}},
			{ID: 2, State: "running", Props: NodeProps{MediaClass: "Audio/Filter", NodeName: "filter_a"}},
			{ID: 3, State: "running", Props: NodeProps{MediaClass: "Audio/Filter", NodeName: "filter_b"}},
		},
		Links: []Link{
			{ID: 10, OutputNodeID: 1, InputNodeID: 2, State: "active"},
			{ID: 11, OutputNodeID: 2, InputNodeID: 3, State: "active"},
			{ID: 12, OutputNodeID: 3, InputNodeID: 2, State: "active"},
		},
	}
	if DetectCall(cyclic).InCall {
		t.Fatal("cyclic filter chain without comm app triggered call")
	}

	// Depth bound: chain deeper than maxGraphDepth stops safely.
	deep := &Snapshot{
		Nodes: []Node{
			{ID: 1, State: "running", Props: NodeProps{MediaClass: "Audio/Source", NodeName: "alsa_input.usb-0b0e_Jabra_Link_380-00.mono-fallback"}},
		},
	}
	for i := 2; i <= maxGraphDepth+2; i++ {
		deep.Nodes = append(deep.Nodes, Node{ID: i, State: "running", Props: NodeProps{MediaClass: "Audio/Filter"}})
		deep.Links = append(deep.Links, Link{ID: 100 + i, OutputNodeID: i - 1, InputNodeID: i, State: "active"})
	}
	deep.Nodes = append(deep.Nodes, Node{ID: maxGraphDepth + 3, State: "running", Props: NodeProps{MediaClass: "Stream/Input/Audio", AppName: "Discord"}})
	deep.Links = append(deep.Links, Link{ID: 200, OutputNodeID: maxGraphDepth + 2, InputNodeID: maxGraphDepth + 3, State: "active"})
	if DetectCall(deep).InCall {
		t.Fatal("chain exceeding maxGraphDepth unexpectedly matched")
	}
}

func TestDetectCallCaseBCorrelationAndExpandedApps(t *testing.T) {
	// Discord capturing desk mic while Chrome plays YouTube on Jabra must NOT trigger.
	discordDeskChromeYouTube := &Snapshot{
		Nodes: []Node{
			{ID: 1, State: "running", Props: NodeProps{MediaClass: "Audio/Source", NodeDescription: "Desk USB Mic"}},
			{ID: 2, State: "running", Props: NodeProps{MediaClass: "Audio/Sink", NodeName: "alsa_output.usb-0b0e_Jabra_Evolve2_85-00.analog-stereo"}},
			{ID: 3, State: "running", Props: NodeProps{MediaClass: "Stream/Input/Audio", AppName: "WEBRTC VoiceEngine", ProcessBinary: "/usr/lib/discord/Discord", ProcessID: "1001"}},
			{ID: 4, State: "running", Props: NodeProps{MediaClass: "Stream/Output/Audio", AppName: "Google Chrome", ProcessBinary: "/opt/google/chrome/chrome", ProcessID: "2002"}},
		},
		Links: []Link{
			{OutputNodeID: 1, InputNodeID: 3, State: "active"},
			{OutputNodeID: 4, InputNodeID: 2, State: "active"},
		},
	}
	if DetectCall(discordDeskChromeYouTube).InCall {
		t.Fatal("Discord desk mic + Chrome YouTube falsely triggered call")
	}

	// Multiple capture streams on desk mic: uncorrelated Discord must not shadow correlated Zoom call.
	multiStream := &Snapshot{
		Nodes: []Node{
			{ID: 1, State: "running", Props: NodeProps{MediaClass: "Audio/Source", NodeDescription: "Desk USB Mic"}},
			{ID: 2, State: "running", Props: NodeProps{MediaClass: "Audio/Sink", NodeName: "alsa_output.usb-0b0e_Jabra_Evolve2_85-00.analog-stereo"}},
			{ID: 3, State: "running", Props: NodeProps{MediaClass: "Stream/Input/Audio", AppName: "Discord"}},
			{ID: 4, State: "running", Props: NodeProps{MediaClass: "Stream/Input/Audio", AppName: "ZOOM VoiceEngine", ProcessBinary: "/opt/zoom/zoom.real"}},
			{ID: 5, State: "running", Props: NodeProps{MediaClass: "Stream/Output/Audio", AppName: "Zoom"}},
		},
		Links: []Link{
			{OutputNodeID: 1, InputNodeID: 3, State: "active"},
			{OutputNodeID: 1, InputNodeID: 4, State: "active"},
			{OutputNodeID: 5, InputNodeID: 2, State: "active"},
		},
	}
	if got := DetectCall(multiStream); !got.InCall || got.AppName != "ZOOM VoiceEngine" {
		t.Fatalf("multi-stream Case B = %+v, want ZOOM VoiceEngine", got)
	}

	// Same ProcessID correlates split Electron/Chromium streams even when AppName differs.
	samePID := &Snapshot{
		Nodes: []Node{
			{ID: 1, State: "running", Props: NodeProps{MediaClass: "Audio/Source", NodeDescription: "Desk Mic"}},
			{ID: 2, State: "running", Props: NodeProps{MediaClass: "Audio/Sink", NodeName: "alsa_output.usb-0b0e_Jabra_Link_380-00.analog-stereo"}},
			{ID: 3, State: "running", Props: NodeProps{MediaClass: "Stream/Input/Audio", AppName: "WEBRTC VoiceEngine", ProcessBinary: "/usr/lib/discord/Discord", ProcessID: "4242"}},
			{ID: 4, State: "running", Props: NodeProps{MediaClass: "Stream/Output/Audio", AppName: "Chromium", ProcessID: "4242"}},
		},
		Links: []Link{
			{OutputNodeID: 1, InputNodeID: 3, State: "active"},
			{OutputNodeID: 4, InputNodeID: 2, State: "active"},
		},
	}
	if !DetectCall(samePID).InCall {
		t.Fatal("same ProcessID did not correlate Case B streams")
	}

	// Same ClientID correlates split streams.
	sameClient := &Snapshot{
		Nodes: []Node{
			{ID: 1, State: "running", Props: NodeProps{MediaClass: "Audio/Source", NodeDescription: "Desk Mic"}},
			{ID: 2, State: "running", Props: NodeProps{MediaClass: "Audio/Sink", NodeName: "alsa_output.usb-0b0e_Jabra_Link_380-00.analog-stereo"}},
			{ID: 3, State: "running", Props: NodeProps{MediaClass: "Stream/Input/Audio", AppName: "Vesktop", ClientID: "77"}},
			{ID: 4, State: "running", Props: NodeProps{MediaClass: "Stream/Output/Audio", AppName: "Chromium", ClientID: "77"}},
		},
		Links: []Link{
			{OutputNodeID: 1, InputNodeID: 3, State: "active"},
			{OutputNodeID: 4, InputNodeID: 2, State: "active"},
		},
	}
	if !DetectCall(sameClient).InCall {
		t.Fatal("same ClientID did not correlate Case B streams")
	}

	// media.role=Communication playback correlates cleanly.
	commRolePlayback := &Snapshot{
		Nodes: []Node{
			{ID: 1, State: "running", Props: NodeProps{MediaClass: "Audio/Source", NodeDescription: "Desk Mic"}},
			{ID: 2, State: "running", Props: NodeProps{MediaClass: "Audio/Sink", NodeName: "alsa_output.usb-0b0e_Jabra_Link_380-00.analog-stereo"}},
			{ID: 3, State: "running", Props: NodeProps{MediaClass: "Stream/Input/Audio", AppName: "CustomSIP", MediaRole: "Communication"}},
			{ID: 4, State: "running", Props: NodeProps{MediaClass: "Stream/Output/Audio", AppName: "CustomSIPOut", MediaRole: "Communication"}},
		},
		Links: []Link{
			{OutputNodeID: 1, InputNodeID: 3, State: "active"},
			{OutputNodeID: 4, InputNodeID: 2, State: "active"},
		},
	}
	if !DetectCall(commRolePlayback).InCall {
		t.Fatal("Communication role playback did not correlate")
	}

	// Metadata-sparse WEBRTC VoiceEngine matches Brave, NOT Firefox.
	sparseWebRTC := &Snapshot{
		Nodes: []Node{
			{ID: 1, State: "running", Props: NodeProps{MediaClass: "Audio/Source", NodeDescription: "Desk Mic"}},
			{ID: 2, State: "running", Props: NodeProps{MediaClass: "Audio/Sink", NodeName: "alsa_output.usb-0b0e_Jabra_Link_380-00.analog-stereo"}},
			{ID: 3, State: "running", Props: NodeProps{MediaClass: "Stream/Input/Audio", AppName: "WEBRTC VoiceEngine"}},
			{ID: 4, State: "running", Props: NodeProps{MediaClass: "Stream/Output/Audio", AppName: "Firefox"}},
		},
		Links: []Link{
			{OutputNodeID: 1, InputNodeID: 3, State: "active"},
			{OutputNodeID: 4, InputNodeID: 2, State: "active"},
		},
	}
	if DetectCall(sparseWebRTC).InCall {
		t.Fatal("WEBRTC VoiceEngine falsely correlated with Firefox")
	}
	sparseWebRTC.Nodes[3].Props.AppName = "Brave"
	if !DetectCall(sparseWebRTC).InCall {
		t.Fatal("WEBRTC VoiceEngine failed to correlate with Brave")
	}

	// Expanded Linux VoIP apps and Flatpak application.id matching.
	for _, app := range []string{
		"ts6", "ts5client", "zoom.real", "discord-canary", "discord-ptb",
		"equibop", "dorion", "dino", "gajim", "fractal", "cinny",
		"zulip", "beeper", "rambox", "ferdium", "viber", "mattermost", "ciscowebex",
	} {
		snap := &Snapshot{
			Nodes: []Node{
				{ID: 1, State: "running", Props: NodeProps{MediaClass: "Audio/Source", NodeDescription: "Jabra Link 380"}},
				{ID: 2, State: "running", Props: NodeProps{MediaClass: "Stream/Input/Audio", AppName: app}},
			},
			Links: []Link{{OutputNodeID: 1, InputNodeID: 2, State: "active"}},
		}
		if !DetectCall(snap).InCall {
			t.Fatalf("expanded app %q not detected", app)
		}
	}

	for _, appID := range []string{"com.discordapp.Discord", "us.zoom.Zoom", "im.dino.Dino", "org.zulip.Zulip"} {
		snap := &Snapshot{
			Nodes: []Node{
				{ID: 1, State: "running", Props: NodeProps{MediaClass: "Audio/Source", NodeDescription: "Jabra Link 380"}},
				{ID: 2, State: "running", Props: NodeProps{MediaClass: "Stream/Input/Audio", AppID: appID}},
			},
			Links: []Link{{OutputNodeID: 1, InputNodeID: 2, State: "active"}},
		}
		got := DetectCall(snap)
		if !got.InCall || got.AppName != appID {
			t.Fatalf("Flatpak AppID %q = %+v, want InCall=true AppName=%q", appID, got, appID)
		}
	}
}

func TestDetectCallHardenedProvenanceCorrelationAndRoles(t *testing.T) {
	// Finding #4a: Virtual source fed ONLY by a sink monitor loopback must NOT trigger Case B.
	sinkMonitorLoopback := &Snapshot{
		Nodes: []Node{
			{ID: 1, State: "running", Props: NodeProps{MediaClass: "Audio/Sink", NodeName: "alsa_output.usb-0b0e_Jabra_Link_380-00.analog-stereo", DeviceID: 5, DeviceAPI: "alsa"}},
			{ID: 2, State: "running", Props: NodeProps{MediaClass: "Stream/Input/Audio", NodeName: "loopback-capture", LinkGroup: "loop-1"}},
			{ID: 3, State: "running", Props: NodeProps{MediaClass: "Audio/Source/Virtual", NodeName: "loopback-virtual-mic", LinkGroup: "loop-1"}},
			{ID: 4, State: "running", Props: NodeProps{MediaClass: "Stream/Input/Audio", AppName: "Brave"}},
			{ID: 5, State: "running", Props: NodeProps{MediaClass: "Stream/Output/Audio", AppName: "Brave"}},
		},
		MonitorPorts:    map[int]bool{101: true},
		HasPortMetadata: true,
		Links: []Link{
			{ID: 10, OutputNodeID: 5, InputNodeID: 1, State: "active"},
			{ID: 11, OutputNodeID: 1, OutputPortID: 101, InputNodeID: 2, State: "active"},
			{ID: 12, OutputNodeID: 3, InputNodeID: 4, State: "active"},
		},
	}
	if DetectCall(sinkMonitorLoopback).InCall {
		t.Fatal("sink monitor loopback virtual source bypassed monitor guard in Case B")
	}

	// Finding #4b: Virtual source fed by a SUSPENDED upstream filter must NOT be seeded independently.
	suspendedUpstreamVirtual := &Snapshot{
		Nodes: []Node{
			{ID: 1, State: "running", Props: NodeProps{MediaClass: "Audio/Source", NodeName: "alsa_input.usb-desk-mic", DeviceID: 7, DeviceAPI: "alsa"}},
			{ID: 2, State: "running", Props: NodeProps{MediaClass: "Audio/Sink", NodeName: "alsa_output.usb-0b0e_Jabra_Link_380-00.analog-stereo", DeviceID: 5, DeviceAPI: "alsa"}},
			{ID: 3, State: "suspended", Props: NodeProps{MediaClass: "Audio/Filter", NodeName: "ee_sie_rnnoise"}},
			{ID: 4, State: "running", Props: NodeProps{MediaClass: "Audio/Source/Virtual", NodeName: "easyeffects_source"}},
			{ID: 5, State: "running", Props: NodeProps{MediaClass: "Stream/Input/Audio", AppName: "Discord"}},
			{ID: 6, State: "running", Props: NodeProps{MediaClass: "Stream/Output/Audio", AppName: "Discord"}},
		},
		Links: []Link{
			{ID: 10, OutputNodeID: 1, InputNodeID: 3, State: "active"},
			{ID: 11, OutputNodeID: 3, InputNodeID: 4, State: "active"},
			{ID: 12, OutputNodeID: 4, InputNodeID: 5, State: "active"},
			{ID: 13, OutputNodeID: 6, InputNodeID: 2, State: "active"},
		},
	}
	if DetectCall(suspendedUpstreamVirtual).InCall {
		t.Fatal("virtual source with suspended upstream filter bypassed running-state guard")
	}

	// Finding #4c: Standalone virtual mic (no upstream link or link-group) still works in Case B.
	standaloneVirtualMic := &Snapshot{
		Nodes: []Node{
			{ID: 1, State: "running", Props: NodeProps{MediaClass: "Audio/Source/Virtual", NodeName: "droidcam_mic"}},
			{ID: 2, State: "running", Props: NodeProps{MediaClass: "Audio/Sink", NodeName: "alsa_output.usb-0b0e_Jabra_Link_380-00.analog-stereo"}},
			{ID: 3, State: "running", Props: NodeProps{MediaClass: "Stream/Input/Audio", AppName: "Discord"}},
			{ID: 4, State: "running", Props: NodeProps{MediaClass: "Stream/Output/Audio", AppName: "Discord"}},
		},
		Links: []Link{
			{OutputNodeID: 1, InputNodeID: 3, State: "active"},
			{OutputNodeID: 4, InputNodeID: 2, State: "active"},
		},
	}
	if !DetectCall(standaloneVirtualMic).InCall {
		t.Fatal("standalone virtual microphone did not match Case B")
	}

	// Finding #5a: Non-call explicit media.role values on playback stream must NOT trigger Case B.
	for _, role := range []string{"Video", "Movie", "Game", "Notification", "Event", "Test"} {
		snap := &Snapshot{
			Nodes: []Node{
				{ID: 1, State: "running", Props: NodeProps{MediaClass: "Audio/Source", NodeDescription: "Desk Mic"}},
				{ID: 2, State: "running", Props: NodeProps{MediaClass: "Audio/Sink", NodeName: "alsa_output.usb-0b0e_Jabra_Link_380-00.analog-stereo"}},
				{ID: 3, State: "running", Props: NodeProps{MediaClass: "Stream/Input/Audio", AppName: "Brave"}},
				{ID: 4, State: "running", Props: NodeProps{MediaClass: "Stream/Output/Audio", AppName: "Brave", MediaRole: role}},
			},
			Links: []Link{
				{OutputNodeID: 1, InputNodeID: 3, State: "active"},
				{OutputNodeID: 4, InputNodeID: 2, State: "active"},
			},
		}
		if DetectCall(snap).InCall {
			t.Fatalf("non-call playback media.role=%q triggered Case B", role)
		}
	}

	// Finding #5b: Flatpak Discord with NodeName=Chromium must NOT match unrelated Chromium playback.
	flatpakDiscordVsChromium := &Snapshot{
		Nodes: []Node{
			{ID: 1, State: "running", Props: NodeProps{MediaClass: "Audio/Source", NodeDescription: "Desk Mic"}},
			{ID: 2, State: "running", Props: NodeProps{MediaClass: "Audio/Sink", NodeName: "alsa_output.usb-0b0e_Jabra_Link_380-00.analog-stereo"}},
			{ID: 3, State: "running", Props: NodeProps{MediaClass: "Stream/Input/Audio", AppID: "com.discordapp.Discord", NodeName: "Chromium"}},
			{ID: 4, State: "running", Props: NodeProps{MediaClass: "Stream/Output/Audio", AppName: "Chromium"}},
		},
		Links: []Link{
			{OutputNodeID: 1, InputNodeID: 3, State: "active"},
			{OutputNodeID: 4, InputNodeID: 2, State: "active"},
		},
	}
	if DetectCall(flatpakDiscordVsChromium).InCall {
		t.Fatal("Flatpak Discord with NodeName=Chromium falsely matched unrelated Chromium playback")
	}

	// Finding #5c: Generic "Electron" must NOT correlate with standalone browser Brave,
	// while it still correlates with Electron app Discord; Chromium mic + Brave YouTube blocked.
	electronVsBrave := &Snapshot{
		Nodes: []Node{
			{ID: 1, State: "running", Props: NodeProps{MediaClass: "Audio/Source", NodeDescription: "Desk Mic"}},
			{ID: 2, State: "running", Props: NodeProps{MediaClass: "Audio/Sink", NodeName: "alsa_output.usb-0b0e_Jabra_Link_380-00.analog-stereo"}},
			{ID: 3, State: "running", Props: NodeProps{MediaClass: "Stream/Input/Audio", AppName: "Electron"}},
			{ID: 4, State: "running", Props: NodeProps{MediaClass: "Stream/Output/Audio", AppName: "Brave"}},
		},
		Links: []Link{
			{OutputNodeID: 1, InputNodeID: 3, State: "active"},
			{OutputNodeID: 4, InputNodeID: 2, State: "active"},
		},
	}
	if DetectCall(electronVsBrave).InCall {
		t.Fatal("generic Electron capture falsely correlated with standalone browser Brave")
	}
	electronVsBrave.Nodes[3].Props.AppName = "Discord"
	if !DetectCall(electronVsBrave).InCall {
		t.Fatal("generic Electron capture failed to correlate with Discord")
	}

	// Finding #15: Case B selects highest-ranked correlation (same PID Zoom > lower-ID Discord).
	ranked := &Snapshot{
		Nodes: []Node{
			{ID: 1, State: "running", Props: NodeProps{MediaClass: "Audio/Source", NodeDescription: "Desk Mic"}},
			{ID: 2, State: "running", Props: NodeProps{MediaClass: "Audio/Sink", NodeName: "alsa_output.usb-0b0e_Jabra_Link_380-00.analog-stereo"}},
			{ID: 3, State: "running", Props: NodeProps{MediaClass: "Stream/Input/Audio", AppName: "Discord"}},
			{ID: 4, State: "running", Props: NodeProps{MediaClass: "Stream/Input/Audio", AppName: "Zoom", ProcessID: "5000"}},
			{ID: 5, State: "running", Props: NodeProps{MediaClass: "Stream/Output/Audio", AppName: "Zoom", ProcessID: "5000", MediaRole: "Communication"}},
		},
		Links: []Link{
			{OutputNodeID: 1, InputNodeID: 3, State: "active"},
			{OutputNodeID: 1, InputNodeID: 4, State: "active"},
			{OutputNodeID: 5, InputNodeID: 2, State: "active"},
		},
	}
	if got := DetectCall(ranked); !got.InCall || got.AppName != "Zoom" {
		t.Fatalf("ranked Case B = %+v, want Zoom", got)
	}

	// Finding #16: Sentinel IDs (0, -1, SPA_ID_INVALID) and conflicting Flatpak AppIDs with matching container PID must NOT correlate.
	for _, badID := range []FlexString{"0", "-1", "4294967295"} {
		sentinel := &Snapshot{
			Nodes: []Node{
				{ID: 1, State: "running", Props: NodeProps{MediaClass: "Audio/Source", NodeDescription: "Desk Mic"}},
				{ID: 2, State: "running", Props: NodeProps{MediaClass: "Audio/Sink", NodeName: "alsa_output.usb-0b0e_Jabra_Link_380-00.analog-stereo"}},
				{ID: 3, State: "running", Props: NodeProps{MediaClass: "Stream/Input/Audio", AppName: "Discord", ProcessID: badID, ClientID: badID}},
				{ID: 4, State: "running", Props: NodeProps{MediaClass: "Stream/Output/Audio", AppName: "Firefox", ProcessID: badID, ClientID: badID}},
			},
			Links: []Link{
				{OutputNodeID: 1, InputNodeID: 3, State: "active"},
				{OutputNodeID: 4, InputNodeID: 2, State: "active"},
			},
		}
		if DetectCall(sentinel).InCall {
			t.Fatalf("sentinel ID %q falsely correlated unrelated streams", badID)
		}
	}

	flatpakPIDCollision := &Snapshot{
		Nodes: []Node{
			{ID: 1, State: "running", Props: NodeProps{MediaClass: "Audio/Source", NodeDescription: "Desk Mic"}},
			{ID: 2, State: "running", Props: NodeProps{MediaClass: "Audio/Sink", NodeName: "alsa_output.usb-0b0e_Jabra_Link_380-00.analog-stereo"}},
			{ID: 3, State: "running", Props: NodeProps{MediaClass: "Stream/Input/Audio", AppName: "Discord", AppID: "com.discordapp.Discord", ProcessID: "2"}},
			{ID: 4, State: "running", Props: NodeProps{MediaClass: "Stream/Output/Audio", AppName: "Firefox", AppID: "org.mozilla.firefox", ProcessID: "2"}},
		},
		Links: []Link{
			{OutputNodeID: 1, InputNodeID: 3, State: "active"},
			{OutputNodeID: 4, InputNodeID: 2, State: "active"},
		},
	}
	if DetectCall(flatpakPIDCollision).InCall {
		t.Fatal("Flatpak PID namespace collision falsely correlated conflicting AppIDs")
	}

	// Finding #8: Two unrelated Flatpak Electron apps with unrecognized differing AppIDs,
	// ProcessBinary=electron, and container PID 2 must NOT correlate via PID, generic engine, or Communication role.
	unrecognizedFlatpakElectron := &Snapshot{
		Nodes: []Node{
			{ID: 1, State: "running", Props: NodeProps{MediaClass: "Audio/Source", NodeDescription: "Desk Mic"}},
			{ID: 2, State: "running", Props: NodeProps{MediaClass: "Audio/Sink", NodeName: "alsa_output.usb-0b0e_Jabra_Link_380-00.analog-stereo"}},
			{ID: 3, State: "running", Props: NodeProps{MediaClass: "Stream/Input/Audio", AppID: "org.example.AppA", ProcessBinary: "/app/bin/electron", ProcessID: "2", MediaRole: "Communication"}},
			{ID: 4, State: "running", Props: NodeProps{MediaClass: "Stream/Output/Audio", AppID: "org.example.AppB", ProcessBinary: "/app/bin/electron", ProcessID: "2", MediaRole: "Communication"}},
		},
		Links: []Link{
			{OutputNodeID: 1, InputNodeID: 3, State: "active"},
			{OutputNodeID: 4, InputNodeID: 2, State: "active"},
		},
	}
	if DetectCall(unrecognizedFlatpakElectron).InCall {
		t.Fatal("conflicting unrecognized Flatpak AppIDs correlated via electron engine / Communication role")
	}

	// Finding #7: Explicit Audio/Source/Virtual carrying hardware-like metadata (DeviceID/alsa_)
	// must STILL obey provenance guards and not bypass sink monitor filtering.
	virtualWithHwMeta := &Snapshot{
		Nodes: []Node{
			{ID: 1, State: "running", Props: NodeProps{MediaClass: "Audio/Sink", NodeName: "alsa_output.usb-0b0e_Jabra_Link_380-00.analog-stereo", DeviceID: 5, DeviceAPI: "alsa"}},
			{ID: 2, State: "running", Props: NodeProps{MediaClass: "Stream/Input/Audio", NodeName: "loopback-cap", LinkGroup: "loop-hw"}},
			{ID: 3, State: "running", Props: NodeProps{MediaClass: "Audio/Source/Virtual", NodeName: "alsa_virtual_loop", DeviceID: 5, LinkGroup: "loop-hw"}},
			{ID: 4, State: "running", Props: NodeProps{MediaClass: "Stream/Input/Audio", AppName: "Brave"}},
			{ID: 5, State: "running", Props: NodeProps{MediaClass: "Stream/Output/Audio", AppName: "Brave"}},
		},
		MonitorPorts:    map[int]bool{101: true},
		HasPortMetadata: true,
		Links: []Link{
			{ID: 10, OutputNodeID: 5, InputNodeID: 1, State: "active"},
			{ID: 11, OutputNodeID: 1, OutputPortID: 101, InputNodeID: 2, State: "active"},
			{ID: 12, OutputNodeID: 3, InputNodeID: 4, State: "active"},
		},
	}
	if DetectCall(virtualWithHwMeta).InCall {
		t.Fatal("Audio/Source/Virtual with hardware metadata bypassed provenance guard")
	}

	// Pass 3 Finding #4: Legitimate capture & playback paths through explicit
	// Audio/Source/Virtual and Audio/Sink/Virtual carrying DeviceID must STILL
	// be reachable via node.link-group.
	legitVirtualWithHwMeta := &Snapshot{
		Nodes: []Node{
			{ID: 1, State: "running", Props: NodeProps{MediaClass: "Audio/Source", NodeName: "alsa_input.usb-Blue_Yeti-00.mono-fallback", DeviceID: 3}},
			{ID: 2, State: "running", Props: NodeProps{MediaClass: "Stream/Input/Audio", NodeName: "rnnoise_capture", LinkGroup: "rnnoise-hw"}},
			{ID: 3, State: "running", Props: NodeProps{MediaClass: "Audio/Source/Virtual", NodeName: "alsa_virtual_rnnoise", DeviceID: 5, LinkGroup: "rnnoise-hw"}},
			{ID: 4, State: "running", Props: NodeProps{MediaClass: "Stream/Input/Audio", AppName: "Brave", ClientID: "42"}},
			{ID: 5, State: "running", Props: NodeProps{MediaClass: "Stream/Output/Audio", AppName: "Brave", ClientID: "42"}},
			{ID: 6, State: "running", Props: NodeProps{MediaClass: "Audio/Sink/Virtual", NodeName: "alsa_virtual_eq", DeviceID: 7, LinkGroup: "eq-out"}},
			{ID: 7, State: "running", Props: NodeProps{MediaClass: "Stream/Output/Audio", NodeName: "eq_playback", LinkGroup: "eq-out"}},
			{ID: 8, State: "running", Props: NodeProps{MediaClass: "Audio/Sink", NodeName: "alsa_output.usb-0b0e_Jabra_Link_380-00.analog-stereo", DeviceID: 9}},
		},
		Links: []Link{
			{ID: 10, OutputNodeID: 1, InputNodeID: 2, State: "active"},
			{ID: 11, OutputNodeID: 3, InputNodeID: 4, State: "active"},
			{ID: 12, OutputNodeID: 5, InputNodeID: 6, State: "active"},
			{ID: 13, OutputNodeID: 7, InputNodeID: 8, State: "active"},
		},
	}
	if state := DetectCall(legitVirtualWithHwMeta); !state.InCall || state.AppName != "Brave" {
		t.Fatalf("legitimate capture/playback path via explicit virtual nodes with DeviceID lost: %+v", state)
	}

	// Finding #13 & #14: Reject link-group hop into hardware source and reject unknown OutputPortID on Audio/Duplex when port metadata exists.
	hwLinkGroup := &Snapshot{
		Nodes: []Node{
			{ID: 1, State: "running", Props: NodeProps{MediaClass: "Audio/Source", NodeName: "alsa_input.usb-0b0e_Jabra_Link_380-00.mono-fallback", DeviceID: 5, DeviceAPI: "alsa"}},
			{ID: 2, State: "running", Props: NodeProps{MediaClass: "Stream/Input/Audio", NodeName: "capture.odd", LinkGroup: "shared-hw"}},
			{ID: 3, State: "running", Props: NodeProps{MediaClass: "Audio/Source", NodeName: "alsa_input.usb-other", DeviceID: 9, DeviceAPI: "alsa", LinkGroup: "shared-hw"}},
			{ID: 4, State: "running", Props: NodeProps{MediaClass: "Stream/Input/Audio", AppName: "Discord"}},
		},
		Links: []Link{
			{OutputNodeID: 1, InputNodeID: 2, State: "active"},
			{OutputNodeID: 3, InputNodeID: 4, State: "active"},
		},
	}
	if DetectCall(hwLinkGroup).InCall {
		t.Fatal("capture link-group hop crossed into unrelated hardware source")
	}

	duplexUnknownPort := &Snapshot{
		Nodes: []Node{
			{ID: 1, State: "running", Props: NodeProps{MediaClass: "Audio/Source", NodeName: "alsa_input.usb-0b0e_Jabra_Link_380-00.mono-fallback", DeviceID: 5, DeviceAPI: "alsa"}},
			{ID: 2, State: "running", Props: NodeProps{MediaClass: "Audio/Duplex", NodeName: "virtual_duplex"}},
			{ID: 3, State: "running", Props: NodeProps{MediaClass: "Stream/Input/Audio", AppName: "Discord"}},
		},
		HasPortMetadata: true,
		Links: []Link{
			{OutputNodeID: 1, OutputPortID: 10, InputNodeID: 2, State: "active"},
			{OutputNodeID: 2, OutputPortID: 0, InputNodeID: 3, State: "active"},
		},
	}
	if DetectCall(duplexUnknownPort).InCall {
		t.Fatal("unknown OutputPortID out of Audio/Duplex passed when port metadata was present")
	}
}
