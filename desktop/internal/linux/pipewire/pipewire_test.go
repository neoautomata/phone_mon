package pipewire

import (
	"strings"
	"testing"
)

func TestReadStreamMultiLineJSONAndTeardown(t *testing.T) {
	// Two sequential pretty-printed JSON arrays as emitted by `pw-dump -m`.
	// First array adds a Bluetooth sink, a running Firefox stream, and a link.
	// Second array tears down the stream (info: null).
	sample := `
[
  {
    "id": 40,
    "type": "PipeWire:Interface:Node",
    "info": {
      "state": "running",
      "props": {
        "media.class": "Audio/Sink",
        "device.api": "bluez5",
        "device.form-factor": "headset",
        "node.name": "bluez_output.AA_BB_CC.1"
      }
    }
  },
  {
    "id": 55,
    "type": "PipeWire:Interface:Node",
    "info": {
      "state": "running",
      "props": {
        "media.class": "Stream/Output/Audio",
        "application.name": "Firefox",
        "application.process.binary": "firefox",
        "application.process.id": 4242,
        "media.name": "YouTube"
      }
    }
  },
  {
    "id": 70,
    "type": "PipeWire:Interface:Link",
    "info": {
      "output-node-id": 55,
      "input-node-id": 40
    }
  }
]
[
  {
    "id": 55,
    "type": "PipeWire:Interface:Node",
    "info": null
  }
]
`
	var snapshots [][]ActiveStream
	err := ReadStream(strings.NewReader(sample), func(s []ActiveStream) {
		snapshots = append(snapshots, s)
	})
	if err != nil {
		t.Fatalf("ReadStream: %v", err)
	}
	if len(snapshots) != 2 {
		t.Fatalf("got %d snapshots, want 2", len(snapshots))
	}
	if len(snapshots[0]) != 1 {
		t.Fatalf("snapshot 0 = %+v, want 1 active stream", snapshots[0])
	}
	got := snapshots[0][0]
	if got.PID != 4242 || got.Binary != "firefox" || got.AudioOutput != "earphones_bt" {
		t.Fatalf("unexpected stream: %+v", got)
	}
	if len(snapshots[1]) != 0 {
		t.Fatalf("snapshot 1 after teardown = %+v, want empty", snapshots[1])
	}
}

func TestClassifySinkRoutes(t *testing.T) {
	devWired := RawObject{
		ID:   10,
		Type: "PipeWire:Interface:Device",
		Info: &RawInfo{
			Params: map[string][]any{
				"Route": {
					map[string]any{"direction": "Output", "name": "analog-output-headphones"},
				},
			},
		},
	}
	sink := RawObject{
		ID:   11,
		Type: "PipeWire:Interface:Node",
		Info: &RawInfo{
			Props: map[string]any{
				"media.class": "Audio/Sink",
				"device.api":  "alsa",
				"device.id":   float64(10),
			},
		},
	}
	if got := ClassifySink(sink, map[int]RawObject{10: devWired}); got != "earphones_wired" {
		t.Fatalf("ClassifySink = %q, want earphones_wired", got)
	}
}
