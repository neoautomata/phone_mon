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
	if _, _, ok := Parse4616XML("<Event><Broken"); ok {
		t.Fatalf("expected malformed XML to return ok=false")
	}

	rawWholeSec := `<Event xmlns="http://schemas.microsoft.com/win/2004/08/events/event">
  <System><EventID>4616</EventID><EventRecordID>42020</EventRecordID></System>
  <EventData>
    <Data Name="SubjectUserSid">S-1-5-21-1001</Data>
    <Data Name="ProcessName">C:\Windows\System32\timedate.cpl</Data>
    <Data Name="PreviousTime">2026-12-22T12:00:00Z</Data>
    <Data Name="NewTime">2026-12-22T12:10:00Z</Data>
  </EventData>
</Event>`
	ev2, recordID2, ok2 := Parse4616XML(rawWholeSec)
	if !ok2 {
		t.Fatalf("Parse4616XML with whole-second Z timestamp returned ok=false")
	}
	if recordID2 != 42020 {
		t.Fatalf("recordID2 = %d, want 42020", recordID2)
	}
	if ev2.NewTimeMs-ev2.PreviousTimeMs != 10*60*1000 {
		t.Fatalf("delta = %d ms, want %d ms", ev2.NewTimeMs-ev2.PreviousTimeMs, 10*60*1000)
	}
}

func TestParseRecordID(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want uint64
	}{
		{
			name: "valid",
			raw:  `<Event><System><EventRecordID>987654</EventRecordID></System></Event>`,
			want: 987654,
		},
		{
			name: "missing",
			raw:  `<Event><System></System></Event>`,
			want: 0,
		},
		{
			name: "malformed",
			raw:  `<Event><System><EventRecordID>123`,
			want: 0,
		},
	}
	for _, tc := range cases {
		if got := parseRecordID(tc.raw); got != tc.want {
			t.Errorf("%s: parseRecordID() = %d, want %d", tc.name, got, tc.want)
		}
	}
}
