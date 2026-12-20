// Package pipewire parses streaming `pw-dump -m` JSON arrays into active audio streams
// and classifies PipeWire audio sinks into PhoneMon audio_output labels.
package pipewire

import (
	"encoding/json"
	"io"
	"strconv"
	"strings"
)

// ActiveStream describes one running PipeWire playback stream and its output device class.
type ActiveStream struct {
	NodeID      int
	PID         int
	AppName     string
	Binary      string
	MediaName   string
	AudioOutput string // "earphones_bt", "earphones_wired", "speaker", or "other"
}

// RawObject represents one PipeWire graph object emitted by `pw-dump -m`.
// Info may be nil when an object is destroyed during stream or profile teardown.
type RawObject struct {
	ID   int      `json:"id"`
	Type string   `json:"type"`
	Info *RawInfo `json:"info"`
}

// RawInfo holds the PipeWire info block for nodes, links, and devices.
type RawInfo struct {
	State      string           `json:"state,omitempty"`
	Props      map[string]any   `json:"props,omitempty"`
	OutputNode int              `json:"output-node-id,omitempty"`
	InputNode  int              `json:"input-node-id,omitempty"`
	Params     map[string][]any `json:"params,omitempty"`
}

// Graph maintains the current PipeWire object state across incremental `pw-dump -m` snapshots.
type Graph struct {
	objects map[int]RawObject
}

// NewGraph creates an empty PipeWire state graph.
func NewGraph() *Graph {
	return &Graph{objects: make(map[int]RawObject)}
}

// ApplyBatch merges one JSON array emitted by `pw-dump -m` into the graph.
// Objects with nil Info are removed (object teardown).
func (g *Graph) ApplyBatch(batch []RawObject) {
	for _, obj := range batch {
		if obj.Info == nil {
			delete(g.objects, obj.ID)
			continue
		}
		g.objects[obj.ID] = obj
	}
}

// ReadStream reads sequential pretty-printed JSON arrays from `pw-dump -m` using json.NewDecoder
// (not line-based scanning) and invokes onUpdate after each batch.
func ReadStream(r io.Reader, onUpdate func([]ActiveStream)) error {
	dec := json.NewDecoder(r)
	g := NewGraph()
	for {
		var batch []RawObject
		if err := dec.Decode(&batch); err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
		g.ApplyBatch(batch)
		if onUpdate != nil {
			onUpdate(g.ActiveStreams())
		}
	}
}

// ActiveStreams extracts all currently running Audio playback streams and resolves their
// linked Audio/Sink into PhoneMon's audio_output enum.
func (g *Graph) ActiveStreams() []ActiveStream {
	// Map output-node-id -> input-node-id for active links.
	links := make(map[int]int)
	sinks := make(map[int]RawObject)
	devices := make(map[int]RawObject)

	for _, obj := range g.objects {
		if obj.Info == nil {
			continue
		}
		switch obj.Type {
		case "PipeWire:Interface:Link":
			if obj.Info.OutputNode > 0 && obj.Info.InputNode > 0 {
				links[obj.Info.OutputNode] = obj.Info.InputNode
			}
		case "PipeWire:Interface:Node":
			if propStr(obj.Info.Props, "media.class") == "Audio/Sink" {
				sinks[obj.ID] = obj
			}
		case "PipeWire:Interface:Device":
			devices[obj.ID] = obj
		}
	}

	var out []ActiveStream
	for _, obj := range g.objects {
		if obj.Info == nil || obj.Type != "PipeWire:Interface:Node" {
			continue
		}
		if propStr(obj.Info.Props, "media.class") != "Stream/Output/Audio" {
			continue
		}
		if !strings.EqualFold(obj.Info.State, "running") {
			continue
		}
		output := "other"
		if sinkID, ok := links[obj.ID]; ok {
			if sink, hasSink := sinks[sinkID]; hasSink {
				output = ClassifySink(sink, devices)
			}
		}
		out = append(out, ActiveStream{
			NodeID:      obj.ID,
			PID:         propInt(obj.Info.Props, "application.process.id"),
			AppName:     propStr(obj.Info.Props, "application.name"),
			Binary:      propStr(obj.Info.Props, "application.process.binary"),
			MediaName:   propStr(obj.Info.Props, "media.name"),
			AudioOutput: output,
		})
	}
	return out
}

// ClassifySink maps a PipeWire Audio/Sink node and its parent Device routes to
// "earphones_bt", "earphones_wired", "speaker", or "other".
func ClassifySink(sink RawObject, devices map[int]RawObject) string {
	if sink.Info == nil {
		return "other"
	}
	props := sink.Info.Props
	api := strings.ToLower(propStr(props, "device.api"))
	nodeName := strings.ToLower(propStr(props, "node.name"))
	formFactor := strings.ToLower(propStr(props, "device.form-factor"))
	icon := strings.ToLower(propStr(props, "device.icon-name"))
	desc := strings.ToLower(propStr(props, "node.description") + " " + propStr(props, "device.description"))

	// Bluetooth sinks.
	if api == "bluez5" || strings.HasPrefix(nodeName, "bluez_output.") {
		if strings.Contains(formFactor, "speaker") || strings.Contains(icon, "speaker") {
			return "speaker"
		}
		return "earphones_bt"
	}

	// Inspect parent Device active Route params (ALSA UCM / ACP headphone vs speaker port).
	if devID := propInt(props, "device.id"); devID > 0 {
		if dev, ok := devices[devID]; ok && dev.Info != nil {
			if routeClass := classifyDeviceRoute(dev.Info.Params); routeClass != "" {
				return routeClass
			}
		}
	}

	// Fallback heuristics for USB headsets, headphones, HDMI, and speakers.
	combined := formFactor + " " + icon + " " + desc + " " + nodeName
	switch {
	case strings.Contains(combined, "headphone") || strings.Contains(combined, "headset") || strings.Contains(combined, "earphone"):
		return "earphones_wired"
	case strings.Contains(combined, "speaker") || strings.Contains(combined, "hdmi") || strings.Contains(combined, "displayport"):
		return "speaker"
	default:
		return "other"
	}
}

func classifyDeviceRoute(params map[string][]any) string {
	routes, ok := params["Route"]
	if !ok {
		return ""
	}
	for _, item := range routes {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		dir := strings.ToLower(propStr(m, "direction"))
		if dir != "" && dir != "output" {
			continue
		}
		name := strings.ToLower(propStr(m, "name") + " " + propStr(m, "description"))
		if strings.Contains(name, "headphone") || strings.Contains(name, "headset") {
			return "earphones_wired"
		}
		if strings.Contains(name, "speaker") || strings.Contains(name, "hdmi") || strings.Contains(name, "lineout") {
			return "speaker"
		}
	}
	return ""
}

func propStr(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	switch t := v.(type) {
	case string:
		return t
	case float64:
		return strconv.FormatInt(int64(t), 10)
	default:
		return ""
	}
}

func propInt(m map[string]any, key string) int {
	if m == nil {
		return 0
	}
	v, ok := m[key]
	if !ok || v == nil {
		return 0
	}
	switch t := v.(type) {
	case float64:
		return int(t)
	case string:
		if n, err := strconv.Atoi(t); err == nil {
			return n
		}
		return 0
	default:
		return 0
	}
}
