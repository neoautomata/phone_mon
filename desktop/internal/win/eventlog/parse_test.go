package eventlog

import (
	"testing"

	"phone_mon/desktop/internal/win/classify"
)

func TestParse4616XML(t *testing.T) {
	raw := `<Event xmlns="http://schemas.microsoft.com/win/2004/08/events/event">
  <System><EventID>4616</EventID><EventRecordID>42019</EventRecordID></System>
  <EventData>
    <Data Name="SubjectUserSid">S-1-5-21-1001</Data>
    <Data Name="ProcessName">C:\Windows\System32\timedate.cpl</Data>
    <Data Name="PreviousTime">2026-12-22T12:00:00.0000000Z</Data>
    <Data Name="NewTime">2026-12-22T12:15:00.0000000Z</Data>
  </EventData>
</Event>`

	ev, recordID, ok := Parse4616XML(raw)
	if !ok {
		t.Fatalf("Parse4616XML returned ok=false")
	}
	if recordID != 42019 {
		t.Fatalf("recordID = %d, want 42019", recordID)
	}
	if ev.SubjectUserSID != "S-1-5-21-1001" {
		t.Fatalf("SubjectUserSID = %q, want S-1-5-21-1001", ev.SubjectUserSID)
	}
	alert, flagged := classify.EvaluateEvent4616(ev, map[string]bool{"S-1-5-21-1001": true}, 5*60*1000)
	if !flagged || alert != "win_event_4616_clock_change:900s" {
		t.Fatalf("EvaluateEvent4616 = (%q, %v), want (win_event_4616_clock_change:900s, true)", alert, flagged)
	}

	if _, _, ok := Parse4616XML("<Event><EventData></EventData></Event>"); ok {
		t.Fatalf("expected missing timestamps to return ok=false")
	}
}
