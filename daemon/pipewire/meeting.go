// pipewire/meeting — call/meeting detection for Jabridge.
//
// Detects active voice/video calls by checking PipeWire streams:
// a communication-role stream or a known app's capture stream
// linked to a Jabra microphone node means a call is in progress.

package pipewire

import (
	"fmt"
	"math"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Known communication apps mapped to canonical application families.
// Exact lowercased lookup keeps matching clean with zero substring false positives.
var commAppFamily = map[string]string{
	// Browsers
	"firefox":                       "firefox",
	"firefox-esr":                   "firefox",
	"firefox-bin":                   "firefox",
	"org.mozilla.firefox":           "firefox",
	"chromium":                      "chromium",
	"chromium-browser":              "chromium",
	"chromium input":                "chromium",
	"org.chromium.chromium":         "chromium",
	"chrome":                        "chrome",
	"google-chrome":                 "chrome",
	"google-chrome-stable":          "chrome",
	"google chrome":                 "chrome",
	"google chrome input":           "chrome",
	"com.google.chrome":             "chrome",
	"brave":                         "brave",
	"brave-browser":                 "brave",
	"brave-browser-stable":          "brave",
	"brave browser":                 "brave",
	"com.brave.browser":             "brave",
	"vivaldi":                       "vivaldi",
	"vivaldi-bin":                   "vivaldi",
	"com.vivaldi.vivaldi":           "vivaldi",
	"microsoft edge":                "edge",
	"microsoft-edge":                "edge",
	"microsoft-edge-stable":         "edge",
	"edge":                          "edge",
	"com.microsoft.edge":            "edge",
	"librewolf":                     "librewolf",
	"librewolf-bin":                 "librewolf",
	"io.gitlab.librewolf-community": "librewolf",
	"zen":                           "zen",
	"zen-bin":                       "zen",
	"zen-browser":                   "zen",
	"zen browser":                   "zen",
	"app.zen_browser.zen":           "zen",
	"floorp":                        "floorp",
	"one.ablaze.floorp":             "floorp",

	// Generic Chromium / Electron call engines
	"webrtc voiceengine": "webrtc",
	"webrtc":             "webrtc",
	"electron":           "electron",

	// Conferencing and team chat
	"microsoft teams": "teams",
	"teams":           "teams",
	"teams-for-linux": "teams",
	"com.github.ismaelmartinez.teams_for_linux": "teams",
	"zoom":                                  "zoom",
	"zoom voiceengine":                      "zoom",
	"zoom.real":                             "zoom",
	"zoom workplace":                        "zoom",
	"us.zoom.zoom":                          "zoom",
	"discord":                               "discord",
	"discord-canary":                        "discord",
	"discord canary":                        "discord",
	"discordcanary":                         "discord",
	"discord-ptb":                           "discord",
	"discord ptb":                           "discord",
	"discordptb":                            "discord",
	"com.discordapp.discord":                "discord",
	"com.discordapp.discordcanary":          "discord",
	"com.discordapp.discordptb":             "discord",
	"vesktop":                               "vesktop",
	"vencord":                               "vesktop",
	"dev.vencord.vesktop":                   "vesktop",
	"equibop":                               "equibop",
	"io.github.equicord.equibop":            "equibop",
	"armcord":                               "armcord",
	"xyz.armcord.armcord":                   "armcord",
	"webcord":                               "webcord",
	"io.github.spacingbat3.webcord":         "webcord",
	"dorion":                                "dorion",
	"telegram":                              "telegram",
	"telegram-desktop":                      "telegram",
	"telegram desktop":                      "telegram",
	"org.telegram.desktop":                  "telegram",
	"skype":                                 "skype",
	"skypeforlinux":                         "skype",
	"webex":                                 "webex",
	"ciscowebex":                            "webex",
	"cisco webex":                           "webex",
	"webexmta":                              "webex",
	"cisco collab host":                     "webex",
	"slack":                                 "slack",
	"com.slack.slack":                       "slack",
	"signal-desktop":                        "signal",
	"signal":                                "signal",
	"org.signal.signal":                     "signal",
	"element":                               "element",
	"element-desktop":                       "element",
	"element desktop":                       "element",
	"im.riot.riot":                          "element",
	"fractal":                               "fractal",
	"org.gnome.fractal":                     "fractal",
	"cinny":                                 "cinny",
	"in.cinny.cinny":                        "cinny",
	"dino":                                  "dino",
	"dino-im":                               "dino",
	"im.dino.dino":                          "dino",
	"gajim":                                 "gajim",
	"org.gajim.gajim":                       "gajim",
	"mumble":                                "mumble",
	"info.mumble.mumble":                    "mumble",
	"teamspeak":                             "teamspeak",
	"teamspeak 3":                           "teamspeak",
	"teamspeak 5":                           "teamspeak",
	"teamspeak 6":                           "teamspeak",
	"ts3client":                             "teamspeak",
	"ts3client_linux_amd64":                 "teamspeak",
	"ts5client":                             "teamspeak",
	"ts6":                                   "teamspeak",
	"ts6client":                             "teamspeak",
	"teamspeak-client":                      "teamspeak",
	"com.teamspeak.teamspeak":               "teamspeak",
	"jitsi":                                 "jitsi",
	"jitsi meet":                            "jitsi",
	"jitsi-meet-electron":                   "jitsi",
	"linphone":                              "linphone",
	"com.belledonnecommunications.linphone": "linphone",
	"chime":                                 "chime",
	"whatsapp":                              "whatsapp",
	"whatsapp-for-linux":                    "whatsapp",
	"viber":                                 "viber",
	"com.viber.viber":                       "viber",
	"zulip":                                 "zulip",
	"org.zulip.zulip":                       "zulip",
	"mattermost":                            "mattermost",
	"mattermost-desktop":                    "mattermost",
	"com.mattermost.desktop":                "mattermost",
	"beeper":                                "beeper",
	"beepertexts":                           "beeper",
	"com.beeper.beeper":                     "beeper",
	"rambox":                                "rambox",
	"com.rambox.rambox":                     "rambox",
	"ferdium":                               "ferdium",
	"org.ferdium.ferdium":                   "ferdium",
}

// Families whose apps use Chromium / Electron WebRTC engines and can emit a
// metadata-sparse "WEBRTC VoiceEngine" counterpart stream.
var webrtcEngineFamilies = map[string]bool{
	"chrome":     true,
	"chromium":   true,
	"brave":      true,
	"vivaldi":    true,
	"edge":       true,
	"teams":      true,
	"discord":    true,
	"vesktop":    true,
	"equibop":    true,
	"armcord":    true,
	"webcord":    true,
	"slack":      true,
	"signal":     true,
	"element":    true,
	"cinny":      true,
	"jitsi":      true,
	"whatsapp":   true,
	"zulip":      true,
	"mattermost": true,
	"beeper":     true,
	"rambox":     true,
	"ferdium":    true,
}

// Electron application families (strictly excluding standalone browsers so a
// generic "electron" stream never correlates with Chrome/Brave/Edge YouTube).
var electronAppFamilies = map[string]bool{
	"teams":      true,
	"discord":    true,
	"vesktop":    true,
	"equibop":    true,
	"armcord":    true,
	"webcord":    true,
	"slack":      true,
	"signal":     true,
	"element":    true,
	"cinny":      true,
	"jitsi":      true,
	"whatsapp":   true,
	"zulip":      true,
	"mattermost": true,
	"beeper":     true,
	"rambox":     true,
	"ferdium":    true,
}

var nonCallOutputRoles = map[string]bool{
	"music":         true,
	"video":         true,
	"movie":         true,
	"game":          true,
	"notification":  true,
	"event":         true,
	"test":          true,
	"production":    true,
	"accessibility": true,
	"a11y":          true,
}

const maxGraphDepth = 12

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
//   - Case A: a communication/known-app Stream/Input/Audio reachable from a running
//     Jabra Audio/Source (directly or through running audio filters / virtual sources).
//   - Case B: a communication/known-app Stream/Input/Audio reachable from a running
//     non-Jabra Audio/Source or Audio/Source/Virtual (e.g. desk mic) correlated with a
//     communication/known-app Stream/Output/Audio reachable from a running Jabra Audio/Sink.
func DetectCall(snap *Snapshot) CallState {
	if snap == nil {
		return CallState{}
	}

	graph := newAudioGraph(snap)

	jabraSourceIDs := make([]int, 0)
	jabraSourceSet := make(map[int]bool)
	for _, n := range snap.JabraSourceNodes() {
		if n.Props.MediaClass == "Audio/Source" && isNodeRunning(n) && !jabraSourceSet[n.ID] {
			jabraSourceSet[n.ID] = true
			jabraSourceIDs = append(jabraSourceIDs, n.ID)
		}
	}

	// Case A: Jabra microphone actively captured (directly or via filters/virtual sources)
	// by a communication/known-app stream.
	if len(jabraSourceIDs) > 0 {
		if matches := graph.findReachableCaptureStreams(jabraSourceIDs); len(matches) > 0 {
			return CallState{
				InCall:  true,
				AppName: callDisplayApp(matches[0]),
				Since:   time.Now(),
			}
		}
	}

	// Case B: desk/virtual microphone capture + correlated call audio playing on Jabra sink.
	jabraSinkIDs := make([]int, 0)
	jabraSinkSet := make(map[int]bool)
	for _, n := range snap.JabraSinkNodes() {
		if n.Props.MediaClass == "Audio/Sink" && isNodeRunning(n) && !jabraSinkSet[n.ID] {
			jabraSinkSet[n.ID] = true
			jabraSinkIDs = append(jabraSinkIDs, n.ID)
		}
	}
	if len(jabraSinkIDs) == 0 {
		return CallState{}
	}

	nonJabraSourceIDs := make([]int, 0)
	nonJabraSourceSet := make(map[int]bool)
	for _, n := range snap.Nodes {
		if jabraSourceSet[n.ID] || nonJabraSourceSet[n.ID] {
			continue
		}
		if (n.Props.MediaClass == "Audio/Source" || n.Props.MediaClass == "Audio/Source/Virtual") &&
			isNodeRunning(n) && graph.canSeedCaptureSource(n) {
			nonJabraSourceSet[n.ID] = true
			nonJabraSourceIDs = append(nonJabraSourceIDs, n.ID)
		}
	}
	if len(nonJabraSourceIDs) == 0 {
		return CallState{}
	}

	captureStreams := graph.findReachableCaptureStreams(nonJabraSourceIDs)
	if len(captureStreams) == 0 {
		return CallState{}
	}
	playbackStreams := graph.findReachablePlaybackStreams(jabraSinkIDs)
	if len(playbackStreams) == 0 {
		return CallState{}
	}

	bestScore := 0
	var bestIn Node
	var bestOut Node
	for _, inStream := range captureStreams {
		for _, outStream := range playbackStreams {
			score := correlationScore(inStream, outStream)
			if score == 0 {
				continue
			}
			if score > bestScore ||
				(score == bestScore && (inStream.ID < bestIn.ID || (inStream.ID == bestIn.ID && outStream.ID < bestOut.ID))) {
				bestScore = score
				bestIn = inStream
				bestOut = outStream
			}
		}
	}
	if bestScore > 0 {
		return CallState{
			InCall:  true,
			AppName: callDisplayApp(bestIn),
			Since:   time.Now(),
		}
	}

	return CallState{}
}

type audioGraph struct {
	nodesByID          map[int]Node
	outLinks           map[int][]Link
	inLinks            map[int][]Link
	hasAnyIncomingLink map[int]bool
	linkGroupNodes     map[string][]Node
	monitorPorts       map[int]bool
	hasPortInfo        bool
}

func newAudioGraph(snap *Snapshot) *audioGraph {
	g := &audioGraph{
		nodesByID:          make(map[int]Node, len(snap.Nodes)),
		outLinks:           make(map[int][]Link),
		inLinks:            make(map[int][]Link),
		hasAnyIncomingLink: make(map[int]bool),
		linkGroupNodes:     make(map[string][]Node),
		monitorPorts:       snap.MonitorPorts,
		hasPortInfo:        snap.HasPortMetadata || len(snap.MonitorPorts) > 0,
	}
	for _, n := range snap.Nodes {
		g.nodesByID[n.ID] = n
		if group := strings.TrimSpace(string(n.Props.LinkGroup)); group != "" {
			g.linkGroupNodes[group] = append(g.linkGroupNodes[group], n)
		}
	}
	for group := range g.linkGroupNodes {
		sort.Slice(g.linkGroupNodes[group], func(i, j int) bool {
			return g.linkGroupNodes[group][i].ID < g.linkGroupNodes[group][j].ID
		})
	}
	for _, link := range snap.Links {
		g.hasAnyIncomingLink[link.InputNodeID] = true
		if !strings.EqualFold(link.State, "active") {
			continue
		}
		g.outLinks[link.OutputNodeID] = append(g.outLinks[link.OutputNodeID], link)
		g.inLinks[link.InputNodeID] = append(g.inLinks[link.InputNodeID], link)
	}
	for nodeID := range g.outLinks {
		sort.Slice(g.outLinks[nodeID], func(i, j int) bool {
			if g.outLinks[nodeID][i].InputNodeID != g.outLinks[nodeID][j].InputNodeID {
				return g.outLinks[nodeID][i].InputNodeID < g.outLinks[nodeID][j].InputNodeID
			}
			return g.outLinks[nodeID][i].ID < g.outLinks[nodeID][j].ID
		})
	}
	for nodeID := range g.inLinks {
		sort.Slice(g.inLinks[nodeID], func(i, j int) bool {
			if g.inLinks[nodeID][i].OutputNodeID != g.inLinks[nodeID][j].OutputNodeID {
				return g.inLinks[nodeID][i].OutputNodeID < g.inLinks[nodeID][j].OutputNodeID
			}
			return g.inLinks[nodeID][i].ID < g.inLinks[nodeID][j].ID
		})
	}
	return g
}

// canSeedCaptureSource prevents virtual/non-hardware sources that are fed by
// upstream links or a filter/loopback node.link-group from bypassing monitor
// port and running-state guards. Real hardware mics and truly standalone
// virtual sources (with no upstream graph provenance) remain valid roots.
func (g *audioGraph) canSeedCaptureSource(n Node) bool {
	if n.Props.MediaClass != "Audio/Source/Virtual" && isHardwareAudioNode(n) {
		return true
	}
	if g.hasAnyIncomingLink[n.ID] {
		return false
	}
	if group := strings.TrimSpace(string(n.Props.LinkGroup)); group != "" {
		for _, peer := range g.linkGroupNodes[group] {
			if peer.ID != n.ID && peer.Props.MediaClass == "Stream/Input/Audio" {
				return false
			}
		}
	}
	return true
}

type graphStep struct {
	nodeID int
	depth  int
}

// findReachableCaptureStreams performs a bounded, cycle-safe forward BFS from
// running source nodes through active non-monitor links and implicit filter-chain
// node.link-group capture->virtual-source hops to running communication capture streams.
func (g *audioGraph) findReachableCaptureStreams(startIDs []int) []Node {
	sortedStarts := append([]int(nil), startIDs...)
	sort.Ints(sortedStarts)

	visited := make(map[int]bool, len(sortedStarts))
	queue := make([]graphStep, 0, len(sortedStarts))
	for _, id := range sortedStarts {
		if visited[id] {
			continue
		}
		visited[id] = true
		queue = append(queue, graphStep{nodeID: id, depth: 0})
	}

	var matched []Node
	for len(queue) > 0 {
		curr := queue[0]
		queue = queue[1:]
		if curr.depth >= maxGraphDepth {
			continue
		}

		currNode := g.nodesByID[curr.nodeID]
		for _, link := range g.outLinks[curr.nodeID] {
			if link.OutputPortID != 0 && g.monitorPorts[link.OutputPortID] {
				continue
			}
			// When port metadata is present, reject unknown OutputPortID on
			// monitor-capable Audio/Duplex intermediates.
			if g.hasPortInfo && link.OutputPortID == 0 && currNode.Props.MediaClass == "Audio/Duplex" {
				continue
			}
			next, ok := g.nodesByID[link.InputNodeID]
			if !ok || !isNodeRunning(next) || visited[next.ID] {
				continue
			}
			if isCommunicationStream(next) {
				visited[next.ID] = true
				matched = append(matched, next)
				continue
			}
			if isCaptureIntermediate(next) {
				visited[next.ID] = true
				queue = append(queue, graphStep{nodeID: next.ID, depth: curr.depth + 1})
			}
		}

		// PipeWire filter-chain, loopback, and echo-cancel pair their capture
		// Stream/Input/Audio node with a virtual Audio/Source via node.link-group
		// without an explicit Link object. Restrict hops strictly to virtual
		// source/duplex peers so hardware sources and echo-cancel playback stay isolated.
		if currNode.Props.MediaClass != "Stream/Input/Audio" {
			continue
		}
		group := strings.TrimSpace(string(currNode.Props.LinkGroup))
		if group == "" {
			continue
		}
		for _, peer := range g.linkGroupNodes[group] {
			if peer.ID == currNode.ID || visited[peer.ID] || !isNodeRunning(peer) {
				continue
			}
			if isVirtualSource(peer) || isVirtualDuplex(peer) {
				visited[peer.ID] = true
				queue = append(queue, graphStep{nodeID: peer.ID, depth: curr.depth + 1})
			}
		}
	}
	return matched
}

// findReachablePlaybackStreams performs a bounded, cycle-safe backward BFS from
// running Jabra sink nodes through active links and implicit filter-chain
// node.link-group playback->virtual-sink hops to running communication playback streams.
func (g *audioGraph) findReachablePlaybackStreams(startIDs []int) []Node {
	sortedStarts := append([]int(nil), startIDs...)
	sort.Ints(sortedStarts)

	visited := make(map[int]bool, len(sortedStarts))
	queue := make([]graphStep, 0, len(sortedStarts))
	for _, id := range sortedStarts {
		if visited[id] {
			continue
		}
		visited[id] = true
		queue = append(queue, graphStep{nodeID: id, depth: 0})
	}

	var matched []Node
	for len(queue) > 0 {
		curr := queue[0]
		queue = queue[1:]
		if curr.depth >= maxGraphDepth {
			continue
		}

		for _, link := range g.inLinks[curr.nodeID] {
			prev, ok := g.nodesByID[link.OutputNodeID]
			if !ok || !isNodeRunning(prev) || visited[prev.ID] {
				continue
			}
			if link.OutputPortID != 0 && g.monitorPorts[link.OutputPortID] && !isVirtualSink(prev) {
				continue
			}
			if g.hasPortInfo && link.OutputPortID == 0 && prev.Props.MediaClass == "Audio/Duplex" {
				continue
			}
			if isCommunicationOutputStream(prev) {
				visited[prev.ID] = true
				matched = append(matched, prev)
				continue
			}
			if isPlaybackIntermediate(prev) {
				visited[prev.ID] = true
				queue = append(queue, graphStep{nodeID: prev.ID, depth: curr.depth + 1})
			}
		}

		// Reverse implicit hop for output filter-chains and echo-cancel:
		// Stream/Output/Audio playback leg -> virtual Audio/Sink/Duplex in same node.link-group.
		currNode, ok := g.nodesByID[curr.nodeID]
		if !ok || currNode.Props.MediaClass != "Stream/Output/Audio" {
			continue
		}
		group := strings.TrimSpace(string(currNode.Props.LinkGroup))
		if group == "" {
			continue
		}
		for _, peer := range g.linkGroupNodes[group] {
			if peer.ID == currNode.ID || visited[peer.ID] || !isNodeRunning(peer) {
				continue
			}
			if isVirtualSink(peer) || isVirtualDuplex(peer) {
				visited[peer.ID] = true
				queue = append(queue, graphStep{nodeID: peer.ID, depth: curr.depth + 1})
			}
		}
	}
	return matched
}

func isNodeRunning(n Node) bool {
	return strings.EqualFold(n.State, "running")
}

func isHardwareAudioNode(n Node) bool {
	if n.Props.DeviceID > 0 {
		return true
	}
	api := strings.ToLower(strings.TrimSpace(n.Props.DeviceAPI))
	if api == "alsa" || api == "bluez5" {
		return true
	}
	name := strings.ToLower(strings.TrimSpace(n.Props.NodeName))
	return strings.HasPrefix(name, "alsa_") || strings.HasPrefix(name, "bluez_")
}

func isVirtualSink(n Node) bool {
	if isJabraNode(n) {
		return false
	}
	if n.Props.MediaClass == "Audio/Sink/Virtual" {
		return true
	}
	return n.Props.MediaClass == "Audio/Sink" && !isHardwareAudioNode(n)
}

func isVirtualSource(n Node) bool {
	if isJabraNode(n) {
		return false
	}
	if n.Props.MediaClass == "Audio/Source/Virtual" {
		return true
	}
	return n.Props.MediaClass == "Audio/Source" && !isHardwareAudioNode(n)
}

func isVirtualDuplex(n Node) bool {
	return n.Props.MediaClass == "Audio/Duplex" && !isHardwareAudioNode(n) && !isJabraNode(n)
}

func isCaptureIntermediate(n Node) bool {
	switch n.Props.MediaClass {
	case "Audio/Source", "Audio/Source/Virtual", "Audio/Filter", "Stream/Input/Audio":
		return true
	case "Audio/Duplex":
		return isVirtualDuplex(n)
	case "":
		return strings.EqualFold(n.Props.MediaRole, "dsp")
	default:
		return strings.HasPrefix(n.Props.MediaClass, "Audio/Filter/") ||
			strings.HasPrefix(n.Props.MediaClass, "Filter/")
	}
}

func isPlaybackIntermediate(n Node) bool {
	switch n.Props.MediaClass {
	case "Audio/Sink", "Audio/Sink/Virtual":
		return isVirtualSink(n)
	case "Audio/Duplex":
		return isVirtualDuplex(n)
	case "Audio/Filter", "Stream/Output/Audio":
		return true
	case "":
		return strings.EqualFold(n.Props.MediaRole, "dsp")
	default:
		return strings.HasPrefix(n.Props.MediaClass, "Audio/Filter/") ||
			strings.HasPrefix(n.Props.MediaClass, "Filter/")
	}
}

type streamIdentity struct {
	specific string
	generic  string // "webrtc" or "electron" when specific == ""
}

// resolveStreamIdentity picks one authoritative app identity in strict precedence:
// AppID > specific ProcessBinary > specific AppName > specific NodeName > generic engine.
// This prevents Flatpak apps with a generic Chromium/Electron NodeName from
// inheriting an unrelated browser family.
func resolveStreamIdentity(n Node) streamIdentity {
	candidates := []string{
		n.Props.AppID,
		binaryBaseName(n.Props.ProcessBinary),
		n.Props.AppName,
		n.Props.NodeName,
	}
	generic := ""
	for _, raw := range candidates {
		fam, ok := lookupCommAppFamily(raw)
		if !ok {
			continue
		}
		if fam == "webrtc" || fam == "electron" {
			if generic == "" {
				generic = fam
			}
			continue
		}
		return streamIdentity{specific: fam}
	}
	return streamIdentity{generic: generic}
}

func validPipeWireID(raw FlexString) (uint64, bool) {
	s := strings.TrimSpace(string(raw))
	if s == "" {
		return 0, false
	}
	val, err := strconv.ParseUint(s, 10, 64)
	if err != nil || val == 0 || val >= math.MaxUint32 {
		return 0, false
	}
	return val, true
}

func conflictingExplicitAppIDs(a, b Node) bool {
	idA := strings.TrimSpace(a.Props.AppID)
	idB := strings.TrimSpace(b.Props.AppID)
	return idA != "" && idB != "" && !strings.EqualFold(idA, idB)
}

func engineMatchesSpecificFamily(engine, specific string) bool {
	switch engine {
	case "webrtc":
		return webrtcEngineFamilies[specific]
	case "electron":
		return electronAppFamilies[specific]
	default:
		return false
	}
}

// correlationScore ranks Case B (capture, playback) candidate pairs:
//
//	4: valid host ClientID match, or valid ProcessID match without conflicting AppIDs
//	3: matching authoritative specific app family
//	2: compatible generic engine fallback (webrtc -> Chromium/Electron; electron -> Electron apps only)
//	1: Communication role match without conflicting specific app families
//	0: uncorrelated
func correlationScore(inStream, outStream Node) int {
	if cidIn, okIn := validPipeWireID(inStream.Props.ClientID); okIn {
		if cidOut, okOut := validPipeWireID(outStream.Props.ClientID); okOut && cidIn == cidOut {
			return 4
		}
	}
	if conflictingExplicitAppIDs(inStream, outStream) {
		return 0
	}
	if pidIn, okIn := validPipeWireID(inStream.Props.ProcessID); okIn {
		if pidOut, okOut := validPipeWireID(outStream.Props.ProcessID); okOut && pidIn == pidOut {
			return 4
		}
	}

	inID := resolveStreamIdentity(inStream)
	outID := resolveStreamIdentity(outStream)

	if inID.specific != "" && outID.specific != "" {
		if inID.specific == outID.specific {
			return 3
		}
		// Conflicting explicit specific families (e.g. Discord capture + Chrome playback).
		return 0
	}

	if inID.specific == "" && outID.specific != "" && engineMatchesSpecificFamily(inID.generic, outID.specific) {
		return 2
	}
	if outID.specific == "" && inID.specific != "" && engineMatchesSpecificFamily(outID.generic, inID.specific) {
		return 2
	}
	if inID.specific == "" && outID.specific == "" && inID.generic != "" && inID.generic == outID.generic {
		return 2
	}

	if strings.EqualFold(outStream.Props.MediaRole, "communication") {
		return 1
	}

	return 0
}

// isCommunicationStream returns true if the capture stream looks like a voice/video call.
func isCommunicationStream(n Node) bool {
	if n.Props.MediaClass != "Stream/Input/Audio" || !isNodeRunning(n) {
		return false
	}
	return isCommunicationApp(n)
}

// isCommunicationOutputStream returns true if the playback stream looks like a voice/video call.
func isCommunicationOutputStream(n Node) bool {
	if n.Props.MediaClass != "Stream/Output/Audio" || !isNodeRunning(n) {
		return false
	}
	if strings.EqualFold(n.Props.MediaRole, "communication") {
		return true
	}
	if nonCallOutputRoles[strings.ToLower(strings.TrimSpace(n.Props.MediaRole))] {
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
		n.Props.AppID,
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

func lookupCommAppFamily(raw string) (string, bool) {
	name := strings.ToLower(strings.TrimSpace(raw))
	if name == "" {
		return "", false
	}
	fam, ok := commAppFamily[name]
	return fam, ok
}

func matchesCommApp(raw string) bool {
	_, ok := lookupCommAppFamily(raw)
	return ok
}

func callDisplayApp(n Node) string {
	if s := strings.TrimSpace(n.Props.AppName); s != "" {
		return s
	}
	if s := binaryBaseName(n.Props.ProcessBinary); s != "" {
		return s
	}
	if s := strings.TrimSpace(n.Props.NodeName); s != "" {
		return s
	}
	return strings.TrimSpace(n.Props.AppID)
}
