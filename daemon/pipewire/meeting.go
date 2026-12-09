// pipewire/meeting — call/meeting detection for Jabridge.
//
// Detects active voice/video calls by checking PipeWire streams:
// a communication-role stream or a known app's capture stream
// linked to a Jabra microphone node means a call is in progress.

package pipewire

import (
	"fmt"
	"os"
	"path"
	"strings"
	"sync"
	"time"
)

// Known communication apps. When any of these has an active capture
// stream linked to a Jabra mic (or to a desk mic alongside active call
// playback to a Jabra sink), we consider it a call.
var commApps = map[string]bool{
	"firefox":               true,
	"firefox-esr":           true,
	"chromium":              true,
	"chrome":                true,
	"google-chrome":         true,
	"google-chrome-stable":  true,
	"google chrome":         true,
	"google chrome input":   true,
	"chromium-browser":      true,
	"chromium input":        true,
	"webrtc voiceengine":    true,
	"webrtc":                true,
	"brave":                 true,
	"brave-browser":         true,
	"brave-browser-stable":  true,
	"brave browser":         true,
	"vivaldi":               true,
	"vivaldi-bin":           true,
	"microsoft edge":        true,
	"microsoft-edge":        true,
	"microsoft-edge-stable": true,
	"edge":                  true,
	"librewolf":             true,
	"librewolf-bin":         true,
	"zen":                   true,
	"zen-bin":               true,
	"zen-browser":           true,
	"zen browser":           true,
	"floorp":                true,
	"microsoft teams":       true,
	"teams":                 true,
	"teams-for-linux":       true,
	"zoom":                  true,
	"zoom voiceengine":      true,
	"discord":               true,
	"vesktop":               true,
	"vencord":               true,
	"armcord":               true,
	"webcord":               true,
	"telegram":              true,
	"telegram-desktop":      true,
	"telegram desktop":      true,
	"skype":                 true,
	"webex":                 true,
	"slack":                 true,
	"signal-desktop":        true,
	"signal":                true,
	"element":               true,
	"mumble":                true,
	"teamspeak":             true,
	"ts3client":             true,
	"ts3client_linux_amd64": true,
	"jitsi":                 true,
	"linphone":              true,
	"chime":                 true,
	"whatsapp":              true,
	"electron":              true,
}

// CallState represents whether a call is currently active.
type CallState struct {
	InCall  bool
	AppName string // which app is in the call
	Since   time.Time
}

// CallCallback is called when call state changes.
type CallCallback func(state CallState)

// Monitor polls PipeWire and detects call state changes.
type Monitor struct {
	mu       sync.Mutex
	state    CallState
	callback CallCallback
	stop     chan struct{}
	stopOnce sync.Once
	interval time.Duration
}

// NewMonitor creates a PipeWire monitor that polls at the given interval.
func NewMonitor(interval time.Duration, cb CallCallback) *Monitor {
	if interval <= 0 {
		interval = 500 * time.Millisecond
	}
	return &Monitor{
		callback: cb,
		stop:     make(chan struct{}),
		interval: interval,
	}
}

// Start begins the polling loop. Blocks until Stop is called.
func (m *Monitor) Start() {
	ticker := time.NewTicker(m.interval)
	defer ticker.Stop()

	for {
		select {
		case <-m.stop:
			return
		case <-ticker.C:
			m.poll()
		}
	}
}

// Stop ends the polling loop.
func (m *Monitor) Stop() {
	m.stopOnce.Do(func() {
		close(m.stop)
	})
}

// State returns the current call state.
func (m *Monitor) State() CallState {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state
}

func (m *Monitor) poll() {
	snap, err := TakeSnapshot()
	if err != nil {
		return // pw-dump failed — skip this poll
	}

	newState := DetectCall(snap)

	m.mu.Lock()
	changed := newState.InCall != m.state.InCall || (newState.InCall && newState.AppName != m.state.AppName)
	m.state = newState
	m.mu.Unlock()

	if changed && m.callback != nil {
		m.callback(newState)
		if newState.InCall {
			fmt.Fprintf(os.Stderr, "[pipewire] call started: %s\n", newState.AppName)
		} else {
			fmt.Fprintln(os.Stderr, "[pipewire] call ended")
		}
	}
}

// DetectCall checks a snapshot for active communication streams.
// It detects both:
//   - Case A: a communication/known-app Stream/Input/Audio linked to a running Jabra Audio/Source.
//   - Case B: a communication/known-app Stream/Input/Audio linked to any running Audio/Source
//     (e.g. a desk microphone) while a running Jabra Audio/Sink has an active link from a
//     communication/known-app Stream/Output/Audio.
func DetectCall(snap *Snapshot) CallState {
	if snap == nil {
		return CallState{}
	}

	jabraSourceIDs := make(map[int]bool)
	for _, n := range snap.JabraSourceNodes() {
		if n.Props.MediaClass == "Audio/Source" && strings.EqualFold(n.State, "running") {
			jabraSourceIDs[n.ID] = true
		}
	}

	streams := snap.StreamNodes()

	// Case A: Jabra microphone actively captured by a communication/known-app stream.
	if len(jabraSourceIDs) > 0 {
		for _, stream := range streams {
			if !isCommunicationStream(stream) {
				continue
			}
			for _, link := range snap.Links {
				if strings.EqualFold(link.State, "active") && link.InputNodeID == stream.ID && jabraSourceIDs[link.OutputNodeID] {
					return CallState{
						InCall:  true,
						AppName: callDisplayApp(stream),
						Since:   time.Now(),
					}
				}
			}
		}
	}

	// Case B: desk microphone capture + call audio playing on Jabra headphones/sink.
	jabraSinkIDs := make(map[int]bool)
	for _, n := range snap.JabraSinkNodes() {
		if n.Props.MediaClass == "Audio/Sink" && strings.EqualFold(n.State, "running") {
			jabraSinkIDs[n.ID] = true
		}
	}
	if len(jabraSinkIDs) == 0 {
		return CallState{}
	}

	runningSourceIDs := make(map[int]bool)
	for _, n := range snap.Nodes {
		if (n.Props.MediaClass == "Audio/Source" || n.Props.MediaClass == "Audio/Source/Virtual") && strings.EqualFold(n.State, "running") {
			runningSourceIDs[n.ID] = true
		}
	}
	if len(runningSourceIDs) == 0 {
		return CallState{}
	}

	var activeCallInput *Node
	for i := range streams {
		stream := streams[i]
		if !isCommunicationStream(stream) {
			continue
		}
		for _, link := range snap.Links {
			if strings.EqualFold(link.State, "active") && link.InputNodeID == stream.ID && runningSourceIDs[link.OutputNodeID] {
				matched := stream
				activeCallInput = &matched
				break
			}
		}
		if activeCallInput != nil {
			break
		}
	}
	if activeCallInput == nil {
		return CallState{}
	}

	for _, stream := range streams {
		if !isCommunicationOutputStream(stream) {
			continue
		}
		for _, link := range snap.Links {
			if strings.EqualFold(link.State, "active") && link.OutputNodeID == stream.ID && jabraSinkIDs[link.InputNodeID] {
				return CallState{
					InCall:  true,
					AppName: callDisplayApp(*activeCallInput),
					Since:   time.Now(),
				}
			}
		}
	}

	return CallState{}
}

// isCommunicationStream returns true if the capture stream looks like a voice/video call.
func isCommunicationStream(n Node) bool {
	if n.Props.MediaClass != "Stream/Input/Audio" || !strings.EqualFold(n.State, "running") {
		return false
	}
	return isCommunicationApp(n)
}

// isCommunicationOutputStream returns true if the playback stream looks like a voice/video call.
func isCommunicationOutputStream(n Node) bool {
	if n.Props.MediaClass != "Stream/Output/Audio" || !strings.EqualFold(n.State, "running") {
		return false
	}
	return isCommunicationApp(n)
}

func isCommunicationApp(n Node) bool {
	// media.role=Communication is the strongest signal.
	if strings.EqualFold(n.Props.MediaRole, "communication") {
		return true
	}
	if strings.EqualFold(n.Props.MediaRole, "music") {
		return false
	}
	for _, candidate := range []string{
		n.Props.AppName,
		binaryBaseName(n.Props.ProcessBinary),
		n.Props.NodeName,
	} {
		if matchesCommApp(candidate) {
			return true
		}
	}
	return false
}

func binaryBaseName(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	base := path.Base(strings.ReplaceAll(trimmed, "\\", "/"))
	if base == "." || base == "/" {
		return ""
	}
	return base
}

func matchesCommApp(raw string) bool {
	name := strings.ToLower(strings.TrimSpace(raw))
	if name == "" {
		return false
	}
	return commApps[name]
}

func callDisplayApp(n Node) string {
	if s := strings.TrimSpace(n.Props.AppName); s != "" {
		return s
	}
	if s := binaryBaseName(n.Props.ProcessBinary); s != "" {
		return s
	}
	return strings.TrimSpace(n.Props.NodeName)
}
