// Package eventlog parses and queries Windows Security Event ID 4616 (system time changed).
package eventlog

import (
	"encoding/xml"
	"strings"
	"time"

	"phone_mon/desktop/internal/win/classify"
)

type xmlEvent struct {
	System struct {
		EventRecordID uint64 `xml:"EventRecordID"`
	} `xml:"System"`
	EventData struct {
		Data []struct {
			Name  string `xml:"Name,attr"`
			Value string `xml:",chardata"`
		} `xml:"Data"`
	} `xml:"EventData"`
}

// Parse4616XML extracts a classify.Event4616 record and its EventRecordID from Windows Event XML.
func Parse4616XML(rawXML string) (classify.Event4616, uint64, bool) {
	var parsed xmlEvent
	if err := xml.Unmarshal([]byte(rawXML), &parsed); err != nil {
		return classify.Event4616{}, 0, false
	}
	var ev classify.Event4616
	var prevStr, newStr string
	for _, d := range parsed.EventData.Data {
		switch d.Name {
		case "SubjectUserSid":
			ev.SubjectUserSID = strings.TrimSpace(d.Value)
		case "ProcessName":
			ev.ProcessName = strings.TrimSpace(d.Value)
		case "PreviousTime":
			prevStr = strings.TrimSpace(d.Value)
		case "NewTime":
			newStr = strings.TrimSpace(d.Value)
		}
	}
	prevTime, ok1 := parseWinTime(prevStr)
	newTime, ok2 := parseWinTime(newStr)
	if !ok1 || !ok2 {
		return classify.Event4616{}, 0, false
	}
	ev.PreviousTimeMs = prevTime.UnixMilli()
	ev.NewTimeMs = newTime.UnixMilli()
	return ev, parsed.System.EventRecordID, true
}

func parseRecordID(rawXML string) uint64 {
	var parsed xmlEvent
	if err := xml.Unmarshal([]byte(rawXML), &parsed); err != nil {
		return 0
	}
	return parsed.System.EventRecordID
}

func parseWinTime(s string) (time.Time, bool) {
	if s == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t, true
	}
	if t, err := time.Parse("2006-01-02T15:04:05Z", s); err == nil {
		return t, true
	}
	return time.Time{}, false
}
