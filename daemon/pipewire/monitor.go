// pipewire/monitor — PipeWire audio graph monitor for Jabridge.
//
// Polls `pw-dump` to snapshot the audio graph and detect when
// communication streams are linked to Jabra microphone nodes.
// Pure Go — no libpipewire, no cgo.

package pipewire

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// Node is a PipeWire graph node (device or stream).
type Node struct {
	ID    int
	Type  string // "PipeWire:Interface:Node"
	State string // "suspended", "idle", "running"
	Props NodeProps
}

// FlexString unmarshals PipeWire JSON properties that may be encoded as
// strings, numbers, booleans, or null.
type FlexString string

func (f *FlexString) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		*f = ""
		return nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(data, &s); err != nil {
			return err
		}
		*f = FlexString(s)
		return nil
	}
	var b bool
	if err := json.Unmarshal(data, &b); err == nil {
		if b {
			*f = "true"
		} else {
			*f = "false"
		}
		return nil
	}
	var num json.Number
	if err := json.Unmarshal(data, &num); err != nil {
		return err
	}
	*f = FlexString(num.String())
	return nil
}

// FlexBool unmarshals PipeWire JSON boolean properties that may be encoded as
// booleans, numeric 0/1, "true"/"false" strings, or null (for example port.monitor).
type FlexBool bool

func (f *FlexBool) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		*f = false
		return nil
	}
	var b bool
	if err := json.Unmarshal(data, &b); err == nil {
		*f = FlexBool(b)
		return nil
	}
	var num json.Number
	if err := json.Unmarshal(data, &num); err == nil {
		switch num.String() {
		case "1":
			*f = true
			return nil
		case "0":
			*f = false
			return nil
		default:
			return fmt.Errorf("invalid PipeWire numeric boolean %q", num.String())
		}
	}
	var s string
	if err := json.Unmarshal(data, &s); err != nil {
		return err
	}
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "true", "1", "yes":
		*f = true
	case "", "false", "0", "no":
		*f = false
	default:
		return fmt.Errorf("invalid PipeWire boolean %q", s)
	}
	return nil
}

type NodeProps struct {
	Channels          json.Number `json:"audio.channels"`
	Rate              json.Number `json:"audio.rate"`
	ProfileName       string      `json:"device.profile.name"`
	MediaClass        string      `json:"media.class"`
	MediaName         FlexString  `json:"media.name"`
	AppName           string      `json:"application.name"`
	AppID             string      `json:"application.id"`
	ProcessBinary     string      `json:"application.process.binary"`
	ProcessID         FlexString  `json:"application.process.id"`
	ClientID          FlexString  `json:"client.id"`
	MediaRole         string      `json:"media.role"`
	NodeName          string      `json:"node.name"`
	NodeDescription   string      `json:"node.description"`
	NodeNick          string      `json:"node.nick"`
	LinkGroup         FlexString  `json:"node.link-group"`
	CardName          string      `json:"alsa.card_name"`
	DeviceID          int         `json:"device.id"`
	ObjectSerial      json.Number `json:"object.serial"`
	DeviceAPI         string      `json:"device.api"`
	DeviceBus         string      `json:"device.bus"`
	VendorID          string      `json:"device.vendor.id"`
	ProductID         string      `json:"device.product.id"`
	DeviceDescription string      `json:"device.description"`
}

type portProps struct {
	Monitor  FlexBool   `json:"port.monitor"`
	PortName FlexString `json:"port.name"`
}

// Link is a PipeWire graph link connecting two nodes.
type Link struct {
	ID           int
	OutputNodeID int
	OutputPortID int
	InputNodeID  int
	InputPortID  int
	State        string
}

// Snapshot is a point-in-time view of the PipeWire graph.
type Snapshot struct {
	Devices         map[int]AudioDevice
	Nodes           []Node
	Links           []Link
	MonitorPorts    map[int]bool
	HasPortMetadata bool
	Time            time.Time
	Cookie          json.Number
	DefaultSink     string // private PipeWire name, never exposed over sound IPC
	DefaultSource   string
}

// pwDumpObject is the raw JSON structure from pw-dump.
type pwDumpObject struct {
	ID       int                        `json:"id"`
	Type     string                     `json:"type"`
	Props    map[string]json.RawMessage `json:"props"`
	Metadata []struct {
		Subject int             `json:"subject"`
		Key     string          `json:"key"`
		Value   json.RawMessage `json:"value"`
	} `json:"metadata"`
	Info struct {
		Params struct {
			Profile     []AudioProfile `json:"Profile"`
			EnumProfile []AudioProfile `json:"EnumProfile"`
		} `json:"params"`
		Cookie       json.Number     `json:"cookie"`
		State        string          `json:"state"`
		OutputNodeID int             `json:"output-node-id"`
		OutputPortID int             `json:"output-port-id"`
		InputNodeID  int             `json:"input-node-id"`
		InputPortID  int             `json:"input-port-id"`
		Props        json.RawMessage `json:"props"`
	} `json:"info"`
}

// TakeSnapshot runs pw-dump and parses the output into a Snapshot.
func TakeSnapshot() (*Snapshot, error) {
	return TakeSnapshotContext(context.Background())
}

func TakeSnapshotContext(parent context.Context) (*Snapshot, error) {
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	capturedAt := time.Now()
	cmd := exec.CommandContext(ctx, "pw-dump")
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("PipeWire unavailable; check PipeWire and pw-dump")
	}
	snap, err := ParseSnapshot(out)
	if err != nil {
		return nil, err
	}
	snap.Time = capturedAt
	return snap, nil
}

// ParseSnapshot parses raw pw-dump JSON into a Snapshot.
// Exported for testing with fixture data.
func ParseSnapshot(data []byte) (*Snapshot, error) {
	var objects []pwDumpObject
	if err := json.Unmarshal(data, &objects); err != nil {
		return nil, fmt.Errorf("parse pw-dump: %w", err)
	}

	snap := &Snapshot{Time: time.Now(), Devices: map[int]AudioDevice{}}
	devices := map[int]NodeProps{}
	for _, obj := range objects {
		if obj.Type == "PipeWire:Interface:Device" {
			var props NodeProps
			if err := json.Unmarshal(obj.Info.Props, &props); err == nil {
				devices[obj.ID] = props
				device := AudioDevice{ID: obj.ID, Props: props, Profiles: obj.Info.Params.EnumProfile}
				if len(obj.Info.Params.Profile) == 1 {
					device.Profile = obj.Info.Params.Profile[0]
					device.Known = true
				}
				snap.Devices[obj.ID] = device
			}
		}
		if obj.Type == "PipeWire:Interface:Core" {
			snap.Cookie = obj.Info.Cookie
		}
		if obj.Type == "PipeWire:Interface:Metadata" {
			var name string
			_ = json.Unmarshal(obj.Props["metadata.name"], &name)
			if name != "default" {
				continue
			}
			for _, entry := range obj.Metadata {
				if entry.Subject != 0 {
					continue
				}
				var value struct {
					Name string `json:"name"`
				}
				raw := entry.Value
				var encoded string
				if json.Unmarshal(raw, &encoded) == nil {
					raw = []byte(encoded)
				}
				if json.Unmarshal(raw, &value) != nil {
					continue
				}
				switch entry.Key {
				case "default.audio.sink":
					snap.DefaultSink = value.Name
				case "default.audio.source":
					snap.DefaultSource = value.Name
				}
			}
		}
	}
	for _, obj := range objects {
		switch {
		case strings.Contains(obj.Type, "Node"):
			var props NodeProps
			if obj.Info.Props != nil {
				if err := json.Unmarshal(obj.Info.Props, &props); err != nil {
					fallback, jabraLike := parseFallbackNodeProps(obj.Info.Props, devices)
					if jabraLike {
						return nil, fmt.Errorf("parse PipeWire node %d properties: %w", obj.ID, err)
					}
					props = fallback
				}
			}
			if parent, ok := devices[props.DeviceID]; ok {
				if props.DeviceAPI == "" {
					props.DeviceAPI = parent.DeviceAPI
				}
				if props.DeviceBus == "" {
					props.DeviceBus = parent.DeviceBus
				}
				if props.VendorID == "" {
					props.VendorID = parent.VendorID
				}
				if props.ProductID == "" {
					props.ProductID = parent.ProductID
				}
				props.DeviceDescription = parent.DeviceDescription
			}
			snap.Nodes = append(snap.Nodes, Node{
				ID:    obj.ID,
				Type:  obj.Type,
				State: obj.Info.State,
				Props: props,
			})
		case obj.Type == "PipeWire:Interface:Port":
			snap.HasPortMetadata = true
			if obj.Info.Props != nil && isMonitorPortProps(obj.Info.Props) {
				if snap.MonitorPorts == nil {
					snap.MonitorPorts = make(map[int]bool)
				}
				snap.MonitorPorts[obj.ID] = true
			}
		case strings.Contains(obj.Type, "Link"):
			snap.Links = append(snap.Links, Link{
				ID:           obj.ID,
				OutputNodeID: obj.Info.OutputNodeID,
				OutputPortID: obj.Info.OutputPortID,
				InputNodeID:  obj.Info.InputNodeID,
				InputPortID:  obj.Info.InputPortID,
				State:        obj.Info.State,
			})
		}
	}
	return snap, nil
}

func parseFallbackNodeProps(raw json.RawMessage, devices map[int]NodeProps) (NodeProps, bool) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		// Unparseable JSON object; fail closed only if raw text looks like Jabra.
		lower := strings.ToLower(string(raw))
		return NodeProps{}, strings.Contains(lower, "0b0e") || strings.Contains(lower, "jabra")
	}
	var props NodeProps
	unmarshalField := func(key string, dst any) {
		if value, ok := fields[key]; ok {
			_ = json.Unmarshal(value, dst)
		}
	}
	unmarshalField("media.class", &props.MediaClass)
	unmarshalField("media.name", &props.MediaName)
	unmarshalField("media.role", &props.MediaRole)
	unmarshalField("application.name", &props.AppName)
	unmarshalField("application.id", &props.AppID)
	unmarshalField("application.process.binary", &props.ProcessBinary)
	unmarshalField("application.process.id", &props.ProcessID)
	unmarshalField("client.id", &props.ClientID)
	unmarshalField("node.name", &props.NodeName)
	unmarshalField("node.description", &props.NodeDescription)
	unmarshalField("node.nick", &props.NodeNick)
	unmarshalField("node.link-group", &props.LinkGroup)
	unmarshalField("alsa.card_name", &props.CardName)
	unmarshalField("device.id", &props.DeviceID)
	unmarshalField("device.api", &props.DeviceAPI)
	unmarshalField("device.bus", &props.DeviceBus)
	unmarshalField("device.vendor.id", &props.VendorID)
	unmarshalField("device.product.id", &props.ProductID)
	unmarshalField("device.description", &props.DeviceDescription)
	unmarshalField("object.serial", &props.ObjectSerial)
	unmarshalField("audio.channels", &props.Channels)
	unmarshalField("audio.rate", &props.Rate)

	if props.MediaClass != "" && !strings.HasPrefix(props.MediaClass, "Audio/") {
		return props, false
	}
	probe := Node{Props: props}
	if parent, ok := devices[props.DeviceID]; ok {
		if probe.Props.VendorID == "" {
			probe.Props.VendorID = parent.VendorID
		}
		probe.Props.DeviceDescription = parent.DeviceDescription
	}
	if isJabraNode(probe) {
		return props, true
	}
	// If a Jabra hardware identity field itself was malformed (e.g. non-string
	// device.vendor.id or node.name), fail closed without scanning stream fields.
	for _, key := range []string{
		"node.name", "node.description", "node.nick",
		"alsa.card_name", "device.vendor.id", "device.description",
	} {
		if rawVal, ok := fields[key]; ok {
			lower := strings.ToLower(string(rawVal))
			if strings.Contains(lower, "0b0e") || strings.Contains(lower, "jabra") {
				return props, true
			}
		}
	}
	return props, false
}

func isMonitorPortProps(raw json.RawMessage) bool {
	var props portProps
	if err := json.Unmarshal(raw, &props); err == nil {
		return bool(props.Monitor) || strings.HasPrefix(strings.ToLower(strings.TrimSpace(string(props.PortName))), "monitor_")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return false
	}
	var mon FlexBool
	if value, ok := fields["port.monitor"]; ok && json.Unmarshal(value, &mon) == nil && bool(mon) {
		return true
	}
	var name FlexString
	if value, ok := fields["port.name"]; ok && json.Unmarshal(value, &name) == nil {
		return strings.HasPrefix(strings.ToLower(strings.TrimSpace(string(name))), "monitor_")
	}
	return false
}

// JabraSourceNodes returns all Jabra microphone/source nodes.
// Identified by Jabra USB VID (0b0e) in the ALSA node name.
func (s *Snapshot) JabraSourceNodes() []Node {
	var out []Node
	for _, n := range s.Nodes {
		if isJabraNode(n) &&
			(n.Props.MediaClass == "Audio/Source" || strings.Contains(n.Props.NodeName, "input")) {
			out = append(out, n)
		}
	}
	return out
}

// JabraSinkNodes returns all Jabra speaker/sink nodes.
func (s *Snapshot) JabraSinkNodes() []Node {
	var out []Node
	for _, n := range s.Nodes {
		if isJabraNode(n) &&
			(n.Props.MediaClass == "Audio/Sink" || strings.Contains(n.Props.NodeName, "output")) {
			out = append(out, n)
		}
	}
	return out
}

func isJabraNode(node Node) bool {
	if soundVendorVerified(node) {
		return true
	}
	text := strings.ToLower(strings.Join([]string{
		node.Props.NodeName,
		node.Props.NodeDescription,
		node.Props.NodeNick,
		node.Props.CardName,
		node.Props.DeviceDescription,
	}, " "))
	return strings.Contains(text, "0b0e") || strings.Contains(text, "jabra")
}

// StreamNodes returns all active application stream nodes.
func (s *Snapshot) StreamNodes() []Node {
	var out []Node
	for _, n := range s.Nodes {
		if strings.HasPrefix(n.Props.MediaClass, "Stream/") {
			out = append(out, n)
		}
	}
	return out
}

// LinkedTo returns true if nodeID has any link to targetID.
func (s *Snapshot) LinkedTo(nodeID, targetID int) bool {
	for _, l := range s.Links {
		if (l.OutputNodeID == nodeID && l.InputNodeID == targetID) ||
			(l.OutputNodeID == targetID && l.InputNodeID == nodeID) {
			return true
		}
	}
	return false
}
